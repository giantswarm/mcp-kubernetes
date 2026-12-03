package cmd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/mcp-kubernetes/internal/instrumentation"
	"github.com/giantswarm/mcp-kubernetes/internal/k8s"
)

var _ k8s.CacheMetricsCallback = (*instrumentation.ClientCacheMetrics)(nil)

func TestServeFlags_CacheAndPprofDefaults(t *testing.T) {
	cmd := newServeCmd()
	for name, want := range map[string]string{
		"discovery-cache-enabled": "true",
		"discovery-cache-ttl":     "5m0s",
		"pprof-enabled":           "false",
	} {
		flag := cmd.Flags().Lookup(name)
		require.NotNil(t, flag, name)
		require.Equal(t, want, flag.DefValue, name)
	}
}

func TestApplyBearerClientCacheConfig(t *testing.T) {
	t.Run("unset keeps the factory defaults", func(t *testing.T) {
		config := &k8s.ClientConfig{}
		require.NoError(t, applyBearerClientCacheConfig(config, CAPIModeConfig{}))
		require.Zero(t, config.CacheTTL)
		require.Zero(t, config.CacheMaxEntries)
	})
	t.Run("CLIENT_CACHE_TTL and CLIENT_CACHE_MAX_ENTRIES apply", func(t *testing.T) {
		config := &k8s.ClientConfig{}
		require.NoError(t, applyBearerClientCacheConfig(config, CAPIModeConfig{CacheTTL: "10m", CacheMaxEntries: 1000}))
		require.Equal(t, 10*time.Minute, config.CacheTTL)
		require.Equal(t, 1000, config.CacheMaxEntries)
	})
	t.Run("an invalid TTL is refused", func(t *testing.T) {
		require.ErrorContains(t, applyBearerClientCacheConfig(&k8s.ClientConfig{}, CAPIModeConfig{CacheTTL: "ten minutes"}), "CLIENT_CACHE_TTL")
	})
}
