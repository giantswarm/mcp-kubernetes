package federation

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

type countingClientProvider struct {
	calls atomic.Int32
}

func (p *countingClientProvider) GetClientsForUser(_ context.Context, _ *UserInfo) (kubernetes.Interface, dynamic.Interface, *rest.Config, error) {
	p.calls.Add(1)
	return fake.NewClientset(), createTestFakeDynamicClient(runtime.NewScheme()), &rest.Config{}, nil
}

func TestManagerCachesClientsPerImpersonationIdentity(t *testing.T) {
	provider := &countingClientProvider{}
	manager, err := NewManager(provider)
	require.NoError(t, err)
	t.Cleanup(func() { _ = manager.Close() })

	get := func(user *UserInfo) {
		_, err := manager.GetClient(t.Context(), "", user)
		require.NoError(t, err)
	}

	get(&UserInfo{Email: "alice@example.com", Groups: []string{"devs", "admins"}})
	get(&UserInfo{Email: "alice@example.com", Groups: []string{"admins", "devs"}})
	require.EqualValues(t, 1, provider.calls.Load(), "same identity reuses the client")

	get(&UserInfo{Email: "alice@example.com", Groups: []string{"devs"}})
	require.EqualValues(t, 2, provider.calls.Load(), "changed groups get a new client")

	get(&UserInfo{Email: "alice@example.com", Groups: []string{"devs"}, Extra: map[string][]string{"sub": {"other"}}})
	require.EqualValues(t, 3, provider.calls.Load(), "changed extra gets a new client")
}

func TestUserInfoCacheKey(t *testing.T) {
	alice := &UserInfo{Email: "alice@example.com", Groups: []string{"a", "b"}, Extra: map[string][]string{"sub": {"1"}}}
	require.Equal(t, alice.CacheKey(), (&UserInfo{Email: "alice@example.com", Groups: []string{"b", "a"}, Extra: map[string][]string{"sub": {"1"}}}).CacheKey())
	require.NotEqual(t, alice.CacheKey(), (&UserInfo{Email: "alice@example.com", Groups: []string{"a"}, Extra: map[string][]string{"sub": {"1"}}}).CacheKey())
	require.NotEqual(t, alice.CacheKey(), (&UserInfo{Email: "bob@example.com", Groups: []string{"a", "b"}, Extra: map[string][]string{"sub": {"1"}}}).CacheKey())
}
