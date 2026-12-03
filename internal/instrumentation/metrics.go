package instrumentation

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// Metric attribute keys - using constants for consistency and DRY
const (
	// Common attributes (reused across metrics)
	attrMethod       = "method"
	attrPath         = "path"
	attrStatus       = "status"
	attrOperation    = "operation"
	attrResourceType = "resource_type"
	attrNamespace    = "namespace"
	attrResult       = "result"
	attrCluster      = "cluster"
	attrReason       = "reason"
	attrErrorClass   = "error_class"
	attrCache        = "cache"

	// CAPI/Federation specific attributes (with cardinality controls)
	attrUserDomain = "user_domain"
	// attrTargetClusterType carries ClassifyClusterName's class of the cluster an
	// operation targets (management, production, staging, development, cicd,
	// operations, other). It is deliberately not named cluster_type: Prometheus
	// remote-write external labels never overwrite a label a series already
	// carries, and platforms such as Giant Swarm's stamp every scraped series
	// with their own cluster_type (management_cluster/workload_cluster) to say
	// where the exporter runs. A same-named series label would shadow it and
	// hide these metrics from every fleet-wide cluster_type filter.
	attrTargetClusterType = "target_cluster_type"
	attrAuthMode          = "auth_mode"

	// Kubernetes operation scope labels
	attrClusterScope  = "cluster_scope"
	attrDiscoveryMode = "discovery_mode"
)

const (
	clusterScopeManagement = "management"
	clusterScopeWorkload   = "workload"

	discoveryModeSingle = "single"
	discoveryModeCAPI   = "capi"
)

// Metrics provides methods for recording observability metrics.
type Metrics struct {
	// HTTP metrics
	httpRequestsTotal   metric.Int64Counter
	httpRequestDuration metric.Float64Histogram
	activeSessions      metric.Int64UpDownCounter

	// Kubernetes operation metrics (management + workload)
	k8sOperationsTotal      metric.Int64Counter
	k8sOperationDuration    metric.Float64Histogram
	k8sPodOperationsTotal   metric.Int64Counter
	k8sPodOperationDuration metric.Float64Histogram

	// OAuth authentication metrics
	oauthDownstreamAuthTotal    metric.Int64Counter
	oauthSSOTokenInjectionTotal metric.Int64Counter

	// Client cache metrics
	clientCacheHitsTotal      metric.Int64Counter
	clientCacheMissesTotal    metric.Int64Counter
	clientCacheEvictionsTotal metric.Int64Counter
	clientCacheSize           metric.Int64Gauge

	// CAPI/Federation metrics
	impersonationTotal        metric.Int64Counter
	federationClientCreations metric.Int64Counter

	// Privileged access metrics (covers both secret access and CAPI discovery)
	privilegedAccessTotal metric.Int64Counter

	// Workload cluster authentication metrics
	wcAuthTotal metric.Int64Counter

	// Configuration
	// detailedLabels controls whether high-cardinality labels (namespace, resource_type)
	// are included in Kubernetes operation metrics
	detailedLabels bool
}

// NewMetrics creates a new Metrics instance with all metrics initialized.
// The detailedLabels parameter controls whether high-cardinality labels are included.
func NewMetrics(meter metric.Meter, detailedLabels bool) (*Metrics, error) {
	m := &Metrics{
		detailedLabels: detailedLabels,
	}

	var err error

	// HTTP Metrics
	m.httpRequestsTotal, err = meter.Int64Counter(
		"http_requests_total",
		metric.WithDescription("Total number of HTTP requests"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create http_requests_total counter: %w", err)
	}

	m.httpRequestDuration, err = meter.Float64Histogram(
		"http_request_duration_seconds",
		metric.WithDescription("HTTP request duration in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create http_request_duration_seconds histogram: %w", err)
	}

	m.activeSessions, err = meter.Int64UpDownCounter(
		"active_port_forward_sessions",
		metric.WithDescription("Number of active port-forward sessions"),
		metric.WithUnit("{session}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create active_port_forward_sessions gauge: %w", err)
	}

	// Kubernetes Operation Metrics (management + workload)
	m.k8sOperationsTotal, err = meter.Int64Counter(
		"mcp_kubernetes_operations_total",
		metric.WithDescription("Total number of Kubernetes operations. Labels: cluster_scope, discovery_mode, target_cluster_type, operation, status"),
		metric.WithUnit("{operation}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_operations_total counter: %w", err)
	}

	m.k8sOperationDuration, err = meter.Float64Histogram(
		"mcp_kubernetes_operation_duration_seconds",
		metric.WithDescription("Kubernetes operation duration in seconds. Labels: cluster_scope, discovery_mode, target_cluster_type, operation, status"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_operation_duration_seconds histogram: %w", err)
	}

	// Pod Operation Metrics
	m.k8sPodOperationsTotal, err = meter.Int64Counter(
		"kubernetes_pod_operations_total",
		metric.WithDescription("Total number of Kubernetes pod operations"),
		metric.WithUnit("{operation}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes_pod_operations_total counter: %w", err)
	}

	m.k8sPodOperationDuration, err = meter.Float64Histogram(
		"kubernetes_pod_operation_duration_seconds",
		metric.WithDescription("Kubernetes pod operation duration in seconds"),
		metric.WithUnit("s"),
		metric.WithExplicitBucketBoundaries(0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create kubernetes_pod_operation_duration_seconds histogram: %w", err)
	}

	// OAuth Metrics
	m.oauthDownstreamAuthTotal, err = meter.Int64Counter(
		"oauth_downstream_auth_total",
		metric.WithDescription("Total number of OAuth downstream authentication attempts"),
		metric.WithUnit("{attempt}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create oauth_downstream_auth_total counter: %w", err)
	}

	m.oauthSSOTokenInjectionTotal, err = meter.Int64Counter(
		"oauth_sso_token_injection_total",
		metric.WithDescription("Total number of SSO token injections for downstream K8s API auth. Labels: result (success, no_token, no_user)"),
		metric.WithUnit("{injection}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create oauth_sso_token_injection_total counter: %w", err)
	}

	// Client Cache Metrics
	//
	// Note on cardinality: The "cluster" label on cache hit/miss metrics may have
	// high cardinality in environments with many clusters. Monitor your metrics
	// backend capacity and consider aggregating by cluster if needed.
	m.clientCacheHitsTotal, err = meter.Int64Counter(
		"mcp_kubernetes_client_cache_hits_total",
		metric.WithDescription("Total number of client cache hits. Label: cluster (may be high cardinality)"),
		metric.WithUnit("{hit}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_client_cache_hits_total counter: %w", err)
	}

	m.clientCacheMissesTotal, err = meter.Int64Counter(
		"mcp_kubernetes_client_cache_misses_total",
		metric.WithDescription("Total number of client cache misses. Label: cluster (may be high cardinality)"),
		metric.WithUnit("{miss}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_client_cache_misses_total counter: %w", err)
	}

	m.clientCacheEvictionsTotal, err = meter.Int64Counter(
		"mcp_kubernetes_client_cache_evictions_total",
		metric.WithDescription("Total number of client cache evictions. Label: reason (expired, lru, manual)"),
		metric.WithUnit("{eviction}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_client_cache_evictions_total counter: %w", err)
	}

	m.clientCacheSize, err = meter.Int64Gauge(
		"mcp_kubernetes_client_cache_entries",
		metric.WithDescription("Current number of entries in the client cache"),
		metric.WithUnit("{entry}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_client_cache_entries gauge: %w", err)
	}

	// CAPI/Federation Metrics
	//
	// Note on cardinality: These metrics use cardinality controls:
	// - target_cluster_type instead of cluster_name (production/staging/other)
	// - user_domain instead of full email (e.g., "giantswarm.io")
	m.impersonationTotal, err = meter.Int64Counter(
		"mcp_kubernetes_impersonation_total",
		metric.WithDescription("Total impersonation requests. Labels: user_domain, target_cluster_type, result"),
		metric.WithUnit("{request}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_impersonation_total counter: %w", err)
	}

	m.federationClientCreations, err = meter.Int64Counter(
		"mcp_kubernetes_federation_client_creations_total",
		metric.WithDescription("Total federation client creation attempts. Labels: target_cluster_type, result"),
		metric.WithUnit("{creation}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_federation_client_creations_total counter: %w", err)
	}

	// Privileged Access Metrics
	//
	// Note on cardinality: Uses user_domain instead of full email to control cardinality.
	// Operation values: "secret_access", "capi_discovery"
	// Result values: "success", "error", "rate_limited", "fallback"
	m.privilegedAccessTotal, err = meter.Int64Counter(
		"mcp_kubernetes_privileged_access_total",
		metric.WithDescription("Total privileged access attempts. Labels: user_domain, operation, result"),
		metric.WithUnit("{access}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_privileged_access_total counter: %w", err)
	}

	// Workload Cluster Authentication Metrics
	//
	// Note on cardinality: Uses auth_mode (impersonation, sso-passthrough) and result.
	// target_cluster_type is used instead of cluster_name for cardinality control.
	m.wcAuthTotal, err = meter.Int64Counter(
		"mcp_kubernetes_wc_auth_total",
		metric.WithDescription("Total workload cluster authentication attempts. Labels: auth_mode (impersonation, sso-passthrough), target_cluster_type, result"),
		metric.WithUnit("{auth}"),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create mcp_kubernetes_wc_auth_total counter: %w", err)
	}

	return m, nil
}

// RecordHTTPRequest records an HTTP request with method, path, status code, and duration.
func (m *Metrics) RecordHTTPRequest(ctx context.Context, method, path string, statusCode int, duration time.Duration) {
	if m.httpRequestsTotal == nil || m.httpRequestDuration == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrMethod, method),
		attribute.String(attrPath, path),
		attribute.String(attrStatus, strconv.Itoa(statusCode)),
	}

	m.httpRequestsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
	m.httpRequestDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordK8sOperation records a Kubernetes operation with operation type, resource type,
// namespace, status, and duration. A nil err records status="success"; a non-nil
// err records status="error" and its error_class (see ErrorClass).
//
// CARDINALITY NOTE: When detailedLabels is false (default), only operation and status
// labels are recorded to avoid cardinality explosion in large clusters.
// When detailedLabels is true, namespace and resource_type are also included.
// For large clusters with >1000 namespaces, keep detailedLabels disabled and use
// traces for per-namespace/resource debugging instead.
func (m *Metrics) RecordK8sOperation(ctx context.Context, clusterName, operation, resourceType, namespace string, err error, duration time.Duration) {
	if m.k8sOperationsTotal == nil || m.k8sOperationDuration == nil {
		return // Instrumentation not initialized
	}

	attrs := m.kubernetesOperationAttributes(clusterName, operation, err)

	// Only add high-cardinality labels if explicitly enabled
	if m.detailedLabels {
		attrs = append(attrs,
			attribute.String(attrResourceType, resourceType),
			attribute.String(attrNamespace, namespace),
		)
	}

	m.k8sOperationsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
	m.k8sOperationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordPodOperation records a Kubernetes pod operation with operation type, namespace,
// status, and duration.
//
// CARDINALITY NOTE: When detailedLabels is false (default), only operation and status
// labels are recorded to avoid cardinality explosion in large clusters.
// When detailedLabels is true, namespace is also included.
func (m *Metrics) RecordPodOperation(ctx context.Context, operation, namespace, status string, duration time.Duration) {
	if m.k8sPodOperationsTotal == nil || m.k8sPodOperationDuration == nil {
		return // Instrumentation not initialized
	}

	// Always include operation and status (low cardinality)
	attrs := []attribute.KeyValue{
		attribute.String(attrOperation, operation),
		attribute.String(attrStatus, status),
	}

	// Only add high-cardinality labels if explicitly enabled
	if m.detailedLabels {
		attrs = append(attrs, attribute.String(attrNamespace, namespace))
	}

	m.k8sPodOperationsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
	m.k8sPodOperationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// RecordOAuthDownstreamAuth records an OAuth downstream authentication attempt with result.
// Result should be one of: "success", "fallback", "failure"
func (m *Metrics) RecordOAuthDownstreamAuth(ctx context.Context, result string) {
	if m.oauthDownstreamAuthTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrResult, result),
	}

	m.oauthDownstreamAuthTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordSSOTokenInjection records an SSO token injection event for downstream K8s API auth.
// This metric helps operators monitor SSO adoption and detect anomalies.
//
// Result values:
//   - "success": SSO token was successfully injected into context
//   - "oauth_success": OAuth token was successfully looked up and injected
//   - "no_token": No bearer token in request (passthrough)
//   - "no_user": No authenticated user in context (passthrough)
//   - "no_store": Token store not available (passthrough)
//   - "lookup_failed": Token lookup failed (passthrough)
func (m *Metrics) RecordSSOTokenInjection(ctx context.Context, result string) {
	if m.oauthSSOTokenInjectionTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrResult, result),
	}

	m.oauthSSOTokenInjectionTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// IncrementActiveSessions increments the active port-forward sessions counter.
func (m *Metrics) IncrementActiveSessions(ctx context.Context) {
	if m.activeSessions == nil {
		return // Instrumentation not initialized
	}

	m.activeSessions.Add(ctx, 1)
}

// DecrementActiveSessions decrements the active port-forward sessions counter.
func (m *Metrics) DecrementActiveSessions(ctx context.Context) {
	if m.activeSessions == nil {
		return // Instrumentation not initialized
	}

	m.activeSessions.Add(ctx, -1)
}

// RecordCacheHit records a cache hit event with optional cluster name.
//
// Note: The cluster label may have high cardinality in environments with many
// clusters. Monitor your metrics backend capacity and consider aggregating
// by cluster if needed.
func (m *Metrics) RecordCacheHit(ctx context.Context, clusterName string) {
	if m.clientCacheHitsTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{}
	if clusterName != "" {
		attrs = append(attrs, attribute.String(attrCluster, clusterName))
	}

	m.clientCacheHitsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordCacheMiss records a cache miss event with optional cluster name.
//
// Note: The cluster label may have high cardinality in environments with many
// clusters. Monitor your metrics backend capacity and consider aggregating
// by cluster if needed.
func (m *Metrics) RecordCacheMiss(ctx context.Context, clusterName string) {
	if m.clientCacheMissesTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{}
	if clusterName != "" {
		attrs = append(attrs, attribute.String(attrCluster, clusterName))
	}

	m.clientCacheMissesTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordCacheEviction records a cache eviction event with the reason.
// Common reasons: "expired", "lru", "manual"
func (m *Metrics) RecordCacheEviction(ctx context.Context, reason string) {
	if m.clientCacheEvictionsTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrReason, reason),
	}

	m.clientCacheEvictionsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// SetCacheSize sets the current cache size gauge.
func (m *Metrics) SetCacheSize(ctx context.Context, size int) {
	if m.clientCacheSize == nil {
		return // Instrumentation not initialized
	}

	m.clientCacheSize.Record(ctx, int64(size))
}

// ClientCacheBearer is the cache label of the management cluster client cache,
// which holds one client per Kubernetes bearer token.
const ClientCacheBearer = "bearer"

// ClientCacheMetrics records the mcp_kubernetes_client_cache_* metrics of
// one named cache, labelled cache=<name> so that its entries gauge is a
// series of its own.
type ClientCacheMetrics struct {
	metrics *Metrics
	attrs   metric.MeasurementOption
}

// ClientCache returns the recorder of the client cache named name.
func (m *Metrics) ClientCache(name string) *ClientCacheMetrics {
	return &ClientCacheMetrics{
		metrics: m,
		attrs:   metric.WithAttributes(attribute.String(attrCache, name)),
	}
}

// OnCacheHit records a cache hit.
func (c *ClientCacheMetrics) OnCacheHit() {
	if c.metrics.clientCacheHitsTotal != nil {
		c.metrics.clientCacheHitsTotal.Add(context.Background(), 1, c.attrs)
	}
}

// OnCacheMiss records a cache miss.
func (c *ClientCacheMetrics) OnCacheMiss() {
	if c.metrics.clientCacheMissesTotal != nil {
		c.metrics.clientCacheMissesTotal.Add(context.Background(), 1, c.attrs)
	}
}

// OnCacheEviction records an eviction for reason.
func (c *ClientCacheMetrics) OnCacheEviction(reason string) {
	if c.metrics.clientCacheEvictionsTotal != nil {
		c.metrics.clientCacheEvictionsTotal.Add(context.Background(), 1, c.attrs,
			metric.WithAttributes(attribute.String(attrReason, reason)))
	}
}

// OnCacheSizeChange records the number of entries.
func (c *ClientCacheMetrics) OnCacheSizeChange(size int) {
	if c.metrics.clientCacheSize != nil {
		c.metrics.clientCacheSize.Record(context.Background(), int64(size), c.attrs)
	}
}

// RecordClusterOperation records a workload cluster operation using the unified
// mcp_kubernetes_* metrics with cluster_scope=workload and discovery_mode=capi.
//
// Parameters:
//   - clusterName: Original cluster name (will be classified)
//   - operation: The operation type (get, list, create, delete, etc.)
//   - err: The operation's error; nil records status="success", anything else
//     status="error" with its error_class
//   - duration: Time taken for the operation
func (m *Metrics) RecordClusterOperation(ctx context.Context, clusterName, operation string, err error, duration time.Duration) {
	if m.k8sOperationsTotal == nil || m.k8sOperationDuration == nil {
		return // Instrumentation not initialized
	}

	attrs := m.kubernetesOperationAttributes(clusterName, operation, err)

	m.k8sOperationsTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
	m.k8sOperationDuration.Record(ctx, duration.Seconds(), metric.WithAttributes(attrs...))
}

// kubernetesOperationAttributes returns the always-on labels of an operation.
// A failed operation also carries error_class; a successful one has none.
func (m *Metrics) kubernetesOperationAttributes(clusterName, operation string, err error) []attribute.KeyValue {
	clusterScope := clusterScopeManagement
	discoveryMode := discoveryModeSingle
	clusterType := clusterScopeManagement
	if clusterName != "" {
		clusterScope = clusterScopeWorkload
		discoveryMode = discoveryModeCAPI
		clusterType = ClassifyClusterName(clusterName)
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrClusterScope, clusterScope),
		attribute.String(attrDiscoveryMode, discoveryMode),
		attribute.String(attrTargetClusterType, clusterType),
		attribute.String(attrOperation, operation),
	}
	if err == nil {
		return append(attrs, attribute.String(attrStatus, StatusSuccess))
	}
	return append(attrs,
		attribute.String(attrStatus, StatusError),
		attribute.String(attrErrorClass, ErrorClass(err)),
	)
}

// RecordImpersonation records an impersonation request with cardinality controls.
// The userEmail is reduced to domain only to prevent cardinality explosion.
//
// Parameters:
//   - userEmail: User's email (will be reduced to domain)
//   - clusterName: Target cluster (will be classified)
//   - result: Result of impersonation ("success", "error", "denied")
func (m *Metrics) RecordImpersonation(ctx context.Context, userEmail, clusterName, result string) {
	if m.impersonationTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrUserDomain, ExtractUserDomain(userEmail)),
		attribute.String(attrTargetClusterType, ClassifyClusterName(clusterName)),
		attribute.String(attrResult, result),
	}

	m.impersonationTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordFederationClientCreation records a federation client creation attempt.
//
// Parameters:
//   - clusterName: Target cluster (will be classified)
//   - result: Result of creation ("success", "error", "cached")
func (m *Metrics) RecordFederationClientCreation(ctx context.Context, clusterName, result string) {
	if m.federationClientCreations == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrTargetClusterType, ClassifyClusterName(clusterName)),
		attribute.String(attrResult, result),
	}

	m.federationClientCreations.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordPrivilegedAccess records a privileged access attempt.
// This metric tracks ServiceAccount-based privileged access for security monitoring.
//
// # Security Monitoring
//
// Use this metric to:
//   - Monitor privileged access patterns by operation type
//   - Detect rate limiting events
//   - Track fallback to user credentials (potential security weakness)
//   - Identify errors in privileged access setup
//   - Distinguish between secret access and CAPI discovery volume
//
// Parameters:
//   - userDomain: User's email domain (e.g., "giantswarm.io") for cardinality control
//   - operation: The type of privileged operation ("secret_access" or "capi_discovery")
//   - result: One of "success", "error", "rate_limited", "fallback"
func (m *Metrics) RecordPrivilegedAccess(ctx context.Context, userDomain, operation, result string) {
	if m.privilegedAccessTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrUserDomain, userDomain),
		attribute.String(attrOperation, operation),
		attribute.String(attrResult, result),
	}

	m.privilegedAccessTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}

// RecordWorkloadClusterAuth records a workload cluster authentication attempt.
// This metric distinguishes between impersonation and SSO passthrough auth modes.
//
// # Monitoring Use Cases
//
// Use this metric to:
//   - Track adoption of SSO passthrough mode
//   - Monitor auth failures by mode
//   - Identify clusters with auth issues
//   - Compare success rates between auth modes
//
// Parameters:
//   - authMode: Authentication mode ("impersonation" or "sso-passthrough")
//   - clusterName: Target cluster (will be classified for cardinality control)
//   - result: One of "success", "error", "token_missing"
func (m *Metrics) RecordWorkloadClusterAuth(ctx context.Context, authMode, clusterName, result string) {
	if m.wcAuthTotal == nil {
		return // Instrumentation not initialized
	}

	attrs := []attribute.KeyValue{
		attribute.String(attrAuthMode, authMode),
		attribute.String(attrTargetClusterType, ClassifyClusterName(clusterName)),
		attribute.String(attrResult, result),
	}

	m.wcAuthTotal.Add(ctx, 1, metric.WithAttributes(attrs...))
}
