package k8s

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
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

// discoverySnapshot is one complete read of an API server's discovery
// documents.
type discoverySnapshot struct {
	client  discovery.CachedDiscoveryInterface
	fetched time.Time
}

type discoveryCacheEntry struct {
	// refresh serialises the reads of one server, so that concurrent callers
	// finding the cache empty read the documents once.
	refresh  sync.Mutex
	snapshot atomic.Pointer[discoverySnapshot]
}

// current returns the snapshot younger than ttl, reading a new one with
// delegate when there is none. It returns nil when that read fails.
func (e *discoveryCacheEntry) current(delegate discovery.DiscoveryInterface, ttl time.Duration) *discoverySnapshot {
	if s := e.snapshot.Load(); s != nil && time.Since(s.fetched) < ttl {
		return s
	}
	e.refresh.Lock()
	defer e.refresh.Unlock()
	if s := e.snapshot.Load(); s != nil && time.Since(s.fetched) < ttl {
		return s
	}
	client := memory.NewMemCacheClient(delegate)
	fetched := time.Now()
	if _, err := client.ServerGroups(); err != nil {
		return nil
	}
	s := &discoverySnapshot{client: client, fetched: fetched}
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
// its API server and everything else from the embedded caller's client.
// When the documents cannot be read into the cache it falls back to the
// caller's client, which then reports the failure as an uncached read does.
type cachedDiscoveryClient struct {
	discovery.DiscoveryInterface

	entry *discoveryCacheEntry
	ttl   time.Duration
}

func (d *cachedDiscoveryClient) source() discovery.DiscoveryInterface {
	if s := d.entry.current(d.DiscoveryInterface, d.ttl); s != nil {
		return s.client
	}
	return d.DiscoveryInterface
}

// invalidateFetchedBefore makes the next read ask the server again unless
// the documents were read since t.
func (d *cachedDiscoveryClient) invalidateFetchedBefore(t time.Time) {
	d.entry.invalidateFetchedBefore(t)
}

func (d *cachedDiscoveryClient) ServerGroups() (*metav1.APIGroupList, error) {
	return d.source().ServerGroups()
}

func (d *cachedDiscoveryClient) ServerResourcesForGroupVersion(groupVersion string) (*metav1.APIResourceList, error) {
	return d.source().ServerResourcesForGroupVersion(groupVersion)
}

func (d *cachedDiscoveryClient) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return d.source().ServerGroupsAndResources()
}

func (d *cachedDiscoveryClient) ServerPreferredResources() ([]*metav1.APIResourceList, error) {
	return d.source().ServerPreferredResources()
}

func (d *cachedDiscoveryClient) ServerPreferredNamespacedResources() ([]*metav1.APIResourceList, error) {
	return d.source().ServerPreferredNamespacedResources()
}
