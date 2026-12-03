package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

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
// a resource. The documents are read with the credentials of the caller that
// finds the cache empty or expired, and only kept when that read succeeds.
// The cache keeps the documents, never a client: no caller's request is ever
// sent with another caller's credentials.
//
// A nil *DiscoveryCache caches nothing: Client returns the caller's own
// discovery client.
type DiscoveryCache struct {
	ttl time.Duration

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
		entry:              c.entry(discoveryCacheKey(config)),
		ttl:                c.ttl,
	}
}

// entry returns the entry of key, creating it and dropping expired entries
// of servers no longer asked about.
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
// holds the documents only, never the client that read them, so a later
// caller is never served through another caller's credentials.
type discoverySnapshot struct {
	groups    []metav1.APIGroup
	resources map[string]*metav1.APIResourceList
	// failed holds the group versions the read could not load, with their
	// errors; they are read again, live, by each caller that asks for them.
	failed  map[schema.GroupVersion]error
	fetched time.Time
}

type discoveryCacheEntry struct {
	// refresh serialises the reads of one server, so that concurrent callers
	// finding the cache empty read the documents once.
	refresh  sync.Mutex
	snapshot atomic.Pointer[discoverySnapshot]
}

// current returns the snapshot younger than ttl, reading a new one with
// delegate when there is none. It returns nil when that read fails as a
// whole; a read that loads some group versions and not others is kept.
func (e *discoveryCacheEntry) current(delegate discovery.DiscoveryInterface, ttl time.Duration) *discoverySnapshot {
	if s := e.snapshot.Load(); s != nil && time.Since(s.fetched) < ttl {
		return s
	}
	e.refresh.Lock()
	defer e.refresh.Unlock()
	if s := e.snapshot.Load(); s != nil && time.Since(s.fetched) < ttl {
		return s
	}
	fetched := time.Now()
	groups, resources, err := delegate.ServerGroupsAndResources()
	var partial *discovery.ErrGroupDiscoveryFailed
	if err != nil && !errors.As(err, &partial) {
		return nil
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
	return s
}

// invalidateFetchedBefore drops the snapshot when it was read before t, so
// that the next read asks the server again. A snapshot read since t is kept.
func (e *discoveryCacheEntry) invalidateFetchedBefore(t time.Time) {
	if s := e.snapshot.Load(); s != nil && !s.fetched.After(t) {
		e.snapshot.CompareAndSwap(s, nil)
	}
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

	entry *discoveryCacheEntry
	ttl   time.Duration
}

// invalidateFetchedBefore makes the next read ask the server again unless
// the documents were read since t.
func (d *cachedDiscoveryClient) invalidateFetchedBefore(t time.Time) {
	d.entry.invalidateFetchedBefore(t)
}

func (d *cachedDiscoveryClient) ServerGroups() (*metav1.APIGroupList, error) {
	s := d.entry.current(d.DiscoveryInterface, d.ttl)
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
	if s := d.entry.current(d.DiscoveryInterface, d.ttl); s != nil {
		if list, ok := s.resources[groupVersion]; ok {
			return list.DeepCopy(), nil
		}
	}
	return d.DiscoveryInterface.ServerResourcesForGroupVersion(groupVersion)
}

func (d *cachedDiscoveryClient) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	s := d.entry.current(d.DiscoveryInterface, d.ttl)
	if s == nil {
		return d.DiscoveryInterface.ServerGroupsAndResources()
	}
	groups := make([]*metav1.APIGroup, len(s.groups))
	for i := range s.groups {
		groups[i] = s.groups[i].DeepCopy()
	}
	resources := make([]*metav1.APIResourceList, 0, len(s.resources))
	for _, list := range s.resources {
		resources = append(resources, list.DeepCopy())
	}
	if len(s.failed) > 0 {
		return groups, resources, &discovery.ErrGroupDiscoveryFailed{Groups: maps.Clone(s.failed)}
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
