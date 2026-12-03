package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/rest"
)

// DefaultDiscoveryCacheTTL is how long discovery documents read from an API
// server are served before they are read again.
const DefaultDiscoveryCacheTTL = 5 * time.Minute

// DiscoveryCache shares the API discovery documents of each API server
// between all callers of that server.
//
// Discovery documents are the same for every authenticated caller: the
// system:discovery ClusterRole is bound to system:authenticated. Sharing them
// reveals no more than any caller can read; RBAC still decides every read of
// a resource. The cache keeps the documents, never a client: a refresh is read
// with the credentials of the caller that finds the cache empty or expired,
// and a caller served from documents another caller read is first
// authenticated by the API server once, with its own credentials. No caller's
// request is ever sent with another caller's credentials.
//
// A nil *DiscoveryCache caches nothing: Client returns the caller's own
// discovery client.
type DiscoveryCache struct {
	ttl time.Duration

	// reads shares one refresh per API server between the callers that find
	// its documents empty or expired at the same time.
	reads singleflight.Group

	mu      sync.Mutex
	entries map[string]*discoveryCacheEntry
}

// NewDiscoveryCache returns a DiscoveryCache whose documents expire after ttl,
// or after DefaultDiscoveryCacheTTL when ttl is not positive.
func NewDiscoveryCache(ttl time.Duration) *DiscoveryCache {
	if ttl <= 0 {
		ttl = DefaultDiscoveryCacheTTL
	}
	return &DiscoveryCache{ttl: ttl, entries: make(map[string]*discoveryCacheEntry)}
}

// Client returns a discovery client for the API server of config that serves
// groups and resources from the shared cache and everything else (server
// version, OpenAPI) from delegate, which must talk to that server.
func (c *DiscoveryCache) Client(config *rest.Config, delegate discovery.DiscoveryInterface) discovery.DiscoveryInterface {
	if c == nil || config == nil || delegate == nil {
		return delegate
	}
	return &cachedDiscoveryClient{
		DiscoveryInterface: delegate,
		cache:              c,
		key:                discoveryCacheKey(config),
	}
}

// entry returns the entry of key, creating it and dropping expired entries
// of servers no longer asked about. Clients look their entry up on every
// read, so a dropped entry is never used again.
func (c *DiscoveryCache) entry(key string) *discoveryCacheEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.entries[key]; ok {
		return e
	}
	now := time.Now()
	for k, e := range c.entries {
		if s := e.snapshot.Load(); s == nil || now.Sub(s.fetched) >= c.ttl {
			delete(c.entries, k)
		}
	}
	e := &discoveryCacheEntry{}
	c.entries[key] = e
	return e
}

// discoveryCacheKey identifies an API server by its URL and the settings
// that decide which server answers there: two configs that verify the
// server's certificate differently do not share documents.
func discoveryCacheKey(config *rest.Config) string {
	h := sha256.New()
	for _, field := range []string{
		config.CAFile,
		string(config.CAData),
		config.ServerName,
		strconv.FormatBool(config.Insecure),
	} {
		h.Write([]byte(strconv.Itoa(len(field))))
		h.Write([]byte{':'})
		h.Write([]byte(field))
	}
	return config.Host + "#" + hex.EncodeToString(h.Sum(nil))
}

// discoverySnapshot is one read of an API server's discovery documents. It
// holds the documents only, never the client that read them.
type discoverySnapshot struct {
	groups    []metav1.APIGroup
	resources map[string]*metav1.APIResourceList
	// failed holds the group versions the read could not load, with their
	// errors; each caller that asks for one reads it again with its own client.
	failed  map[schema.GroupVersion]error
	fetched time.Time
}

type discoveryCacheEntry struct {
	snapshot atomic.Pointer[discoverySnapshot]
}

func (e *discoveryCacheEntry) fresh(ttl time.Duration) *discoverySnapshot {
	if s := e.snapshot.Load(); s != nil && time.Since(s.fetched) < ttl {
		return s
	}
	return nil
}

// invalidateFetchedBefore drops the snapshot when it was read before t, so
// that the next read asks the server again. A snapshot read since t is kept.
func (e *discoveryCacheEntry) invalidateFetchedBefore(t time.Time) {
	if s := e.snapshot.Load(); s != nil && !s.fetched.After(t) {
		e.snapshot.CompareAndSwap(s, nil)
	}
}

// refreshResult is what one shared refresh gives its waiters.
type refreshResult struct {
	snapshot *discoverySnapshot
	// reader is the client whose credentials read the snapshot, nil when it
	// was already fresh.
	reader *cachedDiscoveryClient
}

// snapshot returns the fresh snapshot of key, reading one with reader when
// there is none. Callers arriving during a read share it; when it fails as a
// whole, every one of them gets no snapshot and reads live, in parallel, with
// its own client. A read that loads some group versions and not others is
// kept.
func (c *DiscoveryCache) snapshot(key string, reader *cachedDiscoveryClient) refreshResult {
	e := c.entry(key)
	if s := e.fresh(c.ttl); s != nil {
		return refreshResult{snapshot: s}
	}
	v, _, _ := c.reads.Do(key, func() (any, error) {
		if s := e.fresh(c.ttl); s != nil {
			return refreshResult{snapshot: s}, nil
		}
		fetched := time.Now()
		groups, resources, err := reader.DiscoveryInterface.ServerGroupsAndResources()
		var partial *discovery.ErrGroupDiscoveryFailed
		if err != nil && !errors.As(err, &partial) {
			return refreshResult{}, nil
		}
		s := &discoverySnapshot{
			resources: make(map[string]*metav1.APIResourceList, len(resources)),
			fetched:   fetched,
		}
		for _, group := range groups {
			if group != nil {
				s.groups = append(s.groups, *group.DeepCopy())
			}
		}
		for _, list := range resources {
			if list != nil {
				s.resources[list.GroupVersion] = list.DeepCopy()
			}
		}
		if partial != nil {
			s.failed = maps.Clone(partial.Groups)
		}
		e.snapshot.Store(s)
		return refreshResult{snapshot: s, reader: reader}, nil
	})
	return v.(refreshResult)
}

// cachedDiscoveryClient serves groups and resources from the shared entry of
// its API server and everything else (server version, OpenAPI) from the
// embedded caller's client. Whatever the entry cannot answer, because the
// documents could not be read or a group version is missing from them, is
// read with the caller's client, as an uncached read would be.
//
// Answers are copies: the documents are shared between callers.
type cachedDiscoveryClient struct {
	discovery.DiscoveryInterface

	cache *DiscoveryCache
	key   string

	// authenticated is set once the API server has accepted this client's
	// credentials, by a refresh it read or by authenticate.
	authenticated atomic.Bool
}

// source returns the documents to answer from, or nil to read live. Before
// serving documents another caller read, it has the API server authenticate
// this caller once, so a caller whose credentials the server rejects gets
// that rejection, as it would without the cache.
func (d *cachedDiscoveryClient) source() (*discoverySnapshot, error) {
	result := d.cache.snapshot(d.key, d)
	if result.snapshot == nil {
		return nil, nil
	}
	if result.reader == d {
		d.authenticated.Store(true)
	}
	if err := d.authenticate(); err != nil {
		return nil, err
	}
	return result.snapshot, nil
}

// authenticate asks the API server for the core group's versions (`/api`),
// which system:discovery grants to every authenticated caller, with this
// client's credentials. Only a success is remembered.
func (d *cachedDiscoveryClient) authenticate() error {
	if d.authenticated.Load() {
		return nil
	}
	var err error
	if restClient := d.RESTClient(); restClient != nil {
		err = restClient.Get().AbsPath("/api").Do(context.Background()).Error()
	} else {
		_, err = d.DiscoveryInterface.ServerGroups()
	}
	if err != nil {
		return err
	}
	d.authenticated.Store(true)
	return nil
}

// invalidateFetchedBefore makes the next read ask the server again unless
// the documents were read since t.
func (d *cachedDiscoveryClient) invalidateFetchedBefore(t time.Time) {
	d.cache.entry(d.key).invalidateFetchedBefore(t)
}

func (d *cachedDiscoveryClient) ServerGroups() (*metav1.APIGroupList, error) {
	s, err := d.source()
	if err != nil {
		return nil, err
	}
	if s == nil {
		return d.DiscoveryInterface.ServerGroups()
	}
	list := &metav1.APIGroupList{Groups: make([]metav1.APIGroup, len(s.groups))}
	for i := range s.groups {
		s.groups[i].DeepCopyInto(&list.Groups[i])
	}
	return list, nil
}

func (d *cachedDiscoveryClient) ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error) {
	s, err := d.source()
	if err != nil {
		return nil, err
	}
	if s != nil {
		if list, ok := s.resources[groupVersion]; ok {
			return list.DeepCopy(), nil
		}
	}
	return d.DiscoveryInterface.ServerResourcesForGroupVersion(groupVersion)
}

// ServerGroupsAndResources answers in the server's group order. A group
// version the shared read could not load is read again with this caller's
// client; those still failing are reported as ErrGroupDiscoveryFailed, as
// client-go does.
func (d *cachedDiscoveryClient) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	s, err := d.source()
	if err != nil {
		return nil, nil, err
	}
	if s == nil {
		return d.DiscoveryInterface.ServerGroupsAndResources()
	}
	groups := make([]*metav1.APIGroup, len(s.groups))
	var resources []*metav1.APIResourceList
	failed := map[schema.GroupVersion]error{}
	for i := range s.groups {
		groups[i] = s.groups[i].DeepCopy()
		for _, version := range s.groups[i].Versions {
			if list, ok := s.resources[version.GroupVersion]; ok {
				resources = append(resources, list.DeepCopy())
				continue
			}
			gv := schema.GroupVersion{Group: s.groups[i].Name, Version: version.Version}
			if _, ok := s.failed[gv]; !ok {
				continue
			}
			list, err := d.DiscoveryInterface.ServerResourcesForGroupVersion(version.GroupVersion)
			if err != nil {
				failed[gv] = err
				continue
			}
			resources = append(resources, list)
		}
	}
	if len(failed) > 0 {
		return groups, resources, &discovery.ErrGroupDiscoveryFailed{Groups: failed}
	}
	return groups, resources, nil
}

// ServerPreferredResources builds the preferred lists from ServerGroups and
// ServerResourcesForGroupVersion, as client-go does for a client without
// aggregated discovery.
func (d *cachedDiscoveryClient) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return discovery.ServerPreferredResources(d)
}

func (d *cachedDiscoveryClient) ServerPreferredNamespacedResources() ([]*metav1.APIResourceList, error) {
	return discovery.ServerPreferredNamespacedResources(d)
}
