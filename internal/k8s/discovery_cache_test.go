package k8s

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"
)

// discoveryServer is an API server that serves only legacy discovery
// documents and counts the requests it gets.
type discoveryServer struct {
	*httptest.Server

	requests atomic.Int64

	mu        sync.Mutex
	resources map[string]*metav1.APIResourceList // group version -> resources
}

func newDiscoveryServer(t *testing.T) *discoveryServer {
	t.Helper()
	s := &discoveryServer{resources: map[string]*metav1.APIResourceList{
		"v1": {GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", SingularName: "pod", Kind: "Pod", Namespaced: true, ShortNames: []string{"po"}, Verbs: []string{"get", "list"}},
		}},
		"apps/v1": {GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", SingularName: "deployment", Kind: "Deployment", Namespaced: true, ShortNames: []string{"deploy"}, Verbs: []string{"get", "list"}},
		}},
	}}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// serveGroupVersion adds a group version, as installing a CRD does.
func (s *discoveryServer) serveGroupVersion(list *metav1.APIResourceList) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.resources[list.GroupVersion] = list
}

func (s *discoveryServer) serve(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()

	var body any
	switch path := r.URL.Path; path {
	case "/api":
		body = &metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}}
	case "/apis":
		groups := map[string][]metav1.GroupVersionForDiscovery{}
		for gv := range s.resources {
			parsed, err := schema.ParseGroupVersion(gv)
			if err != nil || parsed.Group == "" {
				continue
			}
			groups[parsed.Group] = append(groups[parsed.Group], metav1.GroupVersionForDiscovery{GroupVersion: gv, Version: parsed.Version})
		}
		list := &metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList"}}
		for name, versions := range groups {
			list.Groups = append(list.Groups, metav1.APIGroup{Name: name, Versions: versions, PreferredVersion: versions[0]})
		}
		body = list
	default:
		gv := path[len("/apis/"):]
		if len(path) > 5 && path[:5] == "/api/" {
			gv = path[len("/api/"):]
		}
		list, ok := s.resources[gv]
		if !ok {
			http.NotFound(w, r)
			return
		}
		body = list
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

func (s *discoveryServer) client(t *testing.T, cache *DiscoveryCache) discovery.DiscoveryInterface {
	t.Helper()
	config := &rest.Config{Host: s.URL}
	delegate, err := discovery.NewDiscoveryClientForConfig(config)
	require.NoError(t, err)
	return cache.Client(config, delegate)
}

func TestDiscoveryCache_ResolvingTheSameTypeTwiceReadsDiscoveryOnce(t *testing.T) {
	server := newDiscoveryServer(t)
	cache := NewDiscoveryCache(0)

	gvr, namespaced, err := resolveResourceTypeShared("deployments", "", server.client(t, cache))
	require.NoError(t, err)
	require.Equal(t, schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, gvr)
	require.True(t, namespaced)
	afterFirst := server.requests.Load()
	require.Positive(t, afterFirst)

	// A second caller of the same API server, as another user's client is.
	gvr, _, err = resolveResourceTypeShared("deploy", "", server.client(t, cache))
	require.NoError(t, err)
	require.Equal(t, "deployments", gvr.Resource)
	require.Equal(t, afterFirst, server.requests.Load(), "the second resolution must not ask the API server")
}

func TestDiscoveryCache_QualifiedTypeResolvesFromTheCache(t *testing.T) {
	server := newDiscoveryServer(t)
	client := server.client(t, NewDiscoveryCache(0))

	_, _, err := resolveResourceTypeShared("pods", "", client)
	require.NoError(t, err)
	afterFirst := server.requests.Load()

	gvr, _, err := resolveResourceTypeShared("deployments.v1.apps", "", client)
	require.NoError(t, err)
	require.Equal(t, schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, gvr)
	gvr, _, err = resolveResourceTypeShared("deployments.example.com", "", client)
	require.Error(t, err)
	require.True(t, apimeta.IsNoMatchError(err), "a group version the cache does not hold is an unknown type: %v", err)
	require.Empty(t, gvr)

	_, _, err = resolveResourceTypeShared("deployments.v1.apps", "", client)
	require.NoError(t, err)
	require.Greater(t, server.requests.Load(), afterFirst, "the unknown type re-read discovery")
}

func TestDiscoveryCache_UnknownTypeRereadsDiscoveryOnceThenFails(t *testing.T) {
	server := newDiscoveryServer(t)
	client := server.client(t, NewDiscoveryCache(0))

	_, _, err := resolveResourceTypeShared("pods", "", client)
	require.NoError(t, err)
	oneRead := server.requests.Load()

	_, _, err = resolveResourceTypeShared("widgets", "", client)
	require.EqualError(t, err, "unknown resource type: widgets")
	require.True(t, apimeta.IsNoMatchError(err))
	require.Equal(t, 2*oneRead, server.requests.Load(), "an unknown type re-reads discovery exactly once")
}

func TestDiscoveryCache_TypeServedSinceTheReadResolves(t *testing.T) {
	server := newDiscoveryServer(t)
	client := server.client(t, NewDiscoveryCache(0))

	_, _, err := resolveResourceTypeShared("pods", "", client)
	require.NoError(t, err)

	server.serveGroupVersion(&metav1.APIResourceList{GroupVersion: "example.com/v1", APIResources: []metav1.APIResource{
		{Name: "widgets", SingularName: "widget", Kind: "Widget", Verbs: []string{"get", "list"}},
	}})

	gvr, namespaced, err := resolveResourceTypeShared("widget", "", client)
	require.NoError(t, err)
	require.Equal(t, schema.GroupVersionResource{Group: "example.com", Version: "v1", Resource: "widgets"}, gvr)
	require.False(t, namespaced)
}

func TestDiscoveryCache_DisabledReadsDiscoveryOnEveryResolution(t *testing.T) {
	server := newDiscoveryServer(t)
	var cache *DiscoveryCache
	client := server.client(t, cache)
	_, isCached := client.(*cachedDiscoveryClient)
	require.False(t, isCached, "a nil cache returns the caller's own client")

	_, _, err := resolveResourceTypeShared("pods", "", client)
	require.NoError(t, err)
	oneRead := server.requests.Load()

	_, _, err = resolveResourceTypeShared("pods", "", client)
	require.NoError(t, err)
	require.Equal(t, 2*oneRead, server.requests.Load())

	_, _, err = resolveResourceTypeShared("widgets", "", client)
	require.EqualError(t, err, "unknown resource type: widgets")
	require.Equal(t, 3*oneRead, server.requests.Load(), "without the cache an unknown type is read once, as before")
}

func TestDiscoveryCache_SeparateServersDoNotShare(t *testing.T) {
	first := newDiscoveryServer(t)
	second := newDiscoveryServer(t)
	cache := NewDiscoveryCache(0)

	_, _, err := resolveResourceTypeShared("pods", "", first.client(t, cache))
	require.NoError(t, err)
	_, _, err = resolveResourceTypeShared("pods", "", second.client(t, cache))
	require.NoError(t, err)
	require.Positive(t, second.requests.Load())
}

func TestDiscoveryCacheKey_DiffersByServerIdentity(t *testing.T) {
	base := &rest.Config{Host: "https://api.example.com"}
	otherCA := &rest.Config{Host: "https://api.example.com", TLSClientConfig: rest.TLSClientConfig{CAData: []byte("ca")}}
	otherUser := &rest.Config{Host: "https://api.example.com", BearerToken: "token"}

	require.NotEqual(t, discoveryCacheKey(base), discoveryCacheKey(otherCA))
	require.Equal(t, discoveryCacheKey(base), discoveryCacheKey(otherUser), "credentials do not split the cache")
}

// groupReads counts the ServerGroups calls the fake received: each one
// starts a read of the server's discovery documents.
func groupReads(fake *fakediscovery.FakeDiscovery) int {
	n := 0
	for _, action := range fake.Actions() {
		if action.GetResource().Resource == "group" {
			n++
		}
	}
	return n
}

func TestDiscoveryCache_ExpiresAfterTTL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{
			{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", SingularName: "pod", Kind: "Pod", Namespaced: true}}},
		}}}
		cache := NewDiscoveryCache(time.Minute)
		client := cache.Client(&rest.Config{Host: "https://api.example.com"}, fake)

		_, _, err := resolveResourceTypeShared("pods", "", client)
		require.NoError(t, err)
		require.Equal(t, 1, groupReads(fake))

		time.Sleep(59 * time.Second)
		_, _, err = resolveResourceTypeShared("pods", "", client)
		require.NoError(t, err)
		require.Equal(t, 1, groupReads(fake), "documents younger than the TTL are served from the cache")

		time.Sleep(time.Second)
		_, _, err = resolveResourceTypeShared("pods", "", client)
		require.NoError(t, err)
		require.Equal(t, 2, groupReads(fake), "documents as old as the TTL are read again")
	})
}

func TestDiscoveryCache_FailedReadIsNotCached(t *testing.T) {
	fake := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{}}
	fake.AddReactor("get", "group", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewUnauthorized("token expired")
	})
	config := &rest.Config{Host: "https://api.example.com"}
	cache := NewDiscoveryCache(0)
	client := cache.Client(config, fake)

	_, err := client.ServerGroups()
	require.True(t, apierrors.IsUnauthorized(err), "the caller's own read reports the failure: %v", err)
	require.Nil(t, cache.entry(discoveryCacheKey(config)).snapshot.Load())

	_, err = client.ServerGroups()
	require.True(t, apierrors.IsUnauthorized(err))
	require.Equal(t, 4, groupReads(fake), "every call tries to fill the cache, then reads with the caller's client")
}
