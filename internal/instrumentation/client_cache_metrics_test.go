package instrumentation

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestClientCacheMetrics_LabelsTheCache(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics, err := NewMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)).Meter("test"), false)
	require.NoError(t, err)

	bearer := metrics.ClientCache(ClientCacheBearer)
	bearer.OnCacheMiss()
	bearer.OnCacheHit()
	bearer.OnCacheHit()
	bearer.OnCacheEviction("lru")
	bearer.OnCacheSizeChange(3)
	metrics.SetCacheSize(t.Context(), 7)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(t.Context(), &rm))

	sums := map[string]int64{}
	gauges := map[string]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch data := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range data.DataPoints {
					cache, _ := dp.Attributes.Value(attribute.Key(attrCache))
					reason, _ := dp.Attributes.Value(attribute.Key(attrReason))
					sums[m.Name+"/"+cache.AsString()+"/"+reason.AsString()] += dp.Value
				}
			case metricdata.Gauge[int64]:
				for _, dp := range data.DataPoints {
					cache, _ := dp.Attributes.Value(attribute.Key(attrCache))
					gauges[m.Name+"/"+cache.AsString()] = dp.Value
				}
			}
		}
	}

	require.Equal(t, int64(2), sums["mcp_kubernetes_client_cache_hits_total/bearer/"])
	require.Equal(t, int64(1), sums["mcp_kubernetes_client_cache_misses_total/bearer/"])
	require.Equal(t, int64(1), sums["mcp_kubernetes_client_cache_evictions_total/bearer/lru"])
	require.Equal(t, int64(3), gauges["mcp_kubernetes_client_cache_entries/bearer"])
	require.Equal(t, int64(7), gauges["mcp_kubernetes_client_cache_entries/"], "the workload cluster cache keeps a series of its own")
}

func TestClientCacheMetrics_UninitialisedMetricsRecordNothing(t *testing.T) {
	c := (&Metrics{}).ClientCache(ClientCacheBearer)
	c.OnCacheHit()
	c.OnCacheMiss()
	c.OnCacheEviction("expired")
	c.OnCacheSizeChange(1)
}
