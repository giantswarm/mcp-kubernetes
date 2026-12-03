# Observability Guide for mcp-kubernetes

This document provides a comprehensive guide to the observability features of `mcp-kubernetes`, including metrics, tracing, and example queries for monitoring production deployments.

## Overview

`mcp-kubernetes` uses OpenTelemetry for comprehensive instrumentation, providing:

- **Metrics**: Prometheus-compatible metrics for HTTP requests, Kubernetes operations, and sessions
- **Distributed Tracing**: OpenTelemetry traces for request flows and Kubernetes API calls
- **Prometheus Integration**: `/metrics` endpoint for Prometheus scraping
- **Health Checks**: `/healthz` (liveness) and `/readyz` (readiness) endpoints for Kubernetes probes
- **ServiceMonitor**: Optional Prometheus Operator ServiceMonitor CRD

## Configuration

Instrumentation is configured via environment variables:

```bash
# Enable/disable instrumentation (default: true)
INSTRUMENTATION_ENABLED=true

# Metrics exporter type (default: prometheus)
# Options: prometheus, otlp, stdout
METRICS_EXPORTER=prometheus

# Tracing exporter type (default: none)
# Options: otlp, stdout, none
TRACING_EXPORTER=otlp

# OTLP endpoint for traces/metrics (required for otlp exporters)
# Format: hostname:port (without protocol prefix)
OTEL_EXPORTER_OTLP_ENDPOINT=localhost:4318

# OTLP transport: http/protobuf (default) or grpc, for traces and OTLP metrics
OTEL_EXPORTER_OTLP_PROTOCOL=http/protobuf

# Extra export headers, e.g. the tenant of a multi-tenant collector
OTEL_EXPORTER_OTLP_HEADERS=X-Scope-OrgID=giantswarm

# Use insecure (HTTP) transport for OTLP (default: false, uses HTTPS)
# WARNING: Only enable for local development/testing
OTEL_EXPORTER_OTLP_INSECURE=false

# Sampling rate (0.0 to 1.0, default: 0.1)
OTEL_TRACES_SAMPLER_ARG=0.1

# Service name (default: mcp-kubernetes)
OTEL_SERVICE_NAME=mcp-kubernetes

# Enable detailed labels (namespace, resource_type) in K8s metrics
# WARNING: Can cause high cardinality in large clusters (>1000 namespaces)
METRICS_DETAILED_LABELS=false

# Kubernetes metadata (automatically set by Helm chart)
K8S_NAMESPACE=default
K8S_POD_NAME=mcp-kubernetes-abc123
```

## Available Metrics

### HTTP Server Metrics

#### `http_requests_total`
Counter of HTTP requests.

**Labels:**
- `method`: HTTP method (GET, POST, etc.)
- `path`: The route the request matched (`/mcp`, `/healthz`, `/oauth/token`, …), never the raw request path; a request no route matched is `unmatched`. The label set is bounded by the registered routes, so a scanner's random or invalid-UTF-8 paths neither create series nor break the scrape.
- `status`: HTTP status code

**Example:**
```promql
# Total requests to /mcp endpoint
http_requests_total{path="/mcp"}

# Error rate (5xx responses)
rate(http_requests_total{status=~"5.."}[5m])
```

#### `http_request_duration_seconds`
Histogram of HTTP request durations.

**Labels:**
- `method`: HTTP method
- `path`: The matched route, as for `http_requests_total`
- `status`: HTTP status code

**Buckets:** 0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0 seconds

**Example:**
```promql
# 95th percentile request duration
histogram_quantile(0.95,
  rate(http_request_duration_seconds_bucket[5m])
)

# Average request duration by path
rate(http_request_duration_seconds_sum{path="/mcp"}[5m])
/ rate(http_request_duration_seconds_count{path="/mcp"}[5m])
```

### Kubernetes Operation Metrics

#### `mcp_kubernetes_operations_total`
Counter of Kubernetes operations for both management and workload clusters.

**Labels:**
- `cluster_scope`: `management` or `workload`
- `discovery_mode`: `single` or `capi`
- `target_cluster_type`: Classified type of the target cluster (management, production, staging, development, cicd, operations, other) — see [Why `target_cluster_type`](#why-target_cluster_type)
- `operation`: Operation type (get, list, create, apply, delete, patch)
- `status`: Operation result (success, error)
- `error_class`: Why a failed operation failed, on `status="error"` only (see [Error classes](#error-classes))
- `resource_type`: Kubernetes resource type (pods, deployments, etc.) **when detailed labels are enabled**
- `namespace`: Kubernetes namespace **when detailed labels are enabled**

**Example:**
```promql
# Management cluster operations
sum(rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  discovery_mode="single"
}[5m]))

# Error rate for deployments (management cluster, detailed labels enabled)
rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  discovery_mode="single",
  resource_type="deployments",
  status="error"
}[5m])
```

##### Error classes

With downstream OAuth every operation runs as the caller, so a failure is
either the caller's (RBAC, input, timing) or the platform's. `error_class`
says which, from the API status reason or the transport error, never from the
error text: the set is fixed, so the label adds at most ten series per
operation and stays independent of callers, namespaces and clusters.

| Class | Whose | Cause |
|---|---|---|
| `forbidden` | caller | 403: RBAC denied the caller |
| `unauthorized` | caller | 401: the caller's credentials were rejected |
| `not_found` | caller | 404, 410, or a resource type the cluster does not serve |
| `conflict` | caller | 409: already exists or a stale resourceVersion |
| `invalid` | caller | 400, 405, 406, 413, 415, 422: the request itself is wrong |
| `canceled` | caller | the caller went away before the answer arrived |
| `timeout` | platform | 504, a server timeout, or a deadline exceeded on the way |
| `unavailable` | platform | 503, 429, or the API server could not be reached |
| `server_error` | platform | any other 5xx |
| `other` | platform | everything else |

`MCPKubernetesK8sOperationFailures` and `MCPKubernetesClusterOperationFailures`
count only the platform's classes over all operations, so a denied caller does
not move their ratio:

```promql
# Failures by class (management cluster)
sum by (operation, error_class) (rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  status="error"
}[5m]))

# Platform failure ratio, as the alert computes it
sum(rate(mcp_kubernetes_operations_total{
  status="error",
  error_class!~"forbidden|unauthorized|not_found|conflict|invalid|canceled"
}[15m]))
/
sum(rate(mcp_kubernetes_operations_total[15m]))
```

#### `mcp_kubernetes_operation_duration_seconds`
Histogram of Kubernetes operation durations.

**Labels:**
- `cluster_scope`: `management` or `workload`
- `discovery_mode`: `single` or `capi`
- `target_cluster_type`: Classified type of the target cluster (management, production, staging, development, cicd, operations, other) — see [Why `target_cluster_type`](#why-target_cluster_type)
- `operation`: Operation type
- `status`: Operation result (success, error)
- `error_class`: Why a failed operation failed, on `status="error"` only (see [Error classes](#error-classes))
- `resource_type`: Kubernetes resource type **when detailed labels are enabled**
- `namespace`: Kubernetes namespace **when detailed labels are enabled**

**Buckets:** 0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0 seconds

**Example:**
```promql
# 99th percentile operation duration (workload clusters)
histogram_quantile(0.99,
  sum by (le) (rate(mcp_kubernetes_operation_duration_seconds_bucket{
    cluster_scope="workload",
    discovery_mode="capi"
  }[5m]))
)

# Slow operations (>1s)
histogram_quantile(0.5,
  sum by (le) (rate(mcp_kubernetes_operation_duration_seconds_bucket{
    cluster_scope="management",
    discovery_mode="single"
  }[5m]))
) > 1
```

### Pod Operation Metrics

#### `kubernetes_pod_operations_total`
Counter of pod-specific operations (logs, exec, port-forward).

**Labels:**
- `operation`: Operation type (logs, exec, watch)
- `namespace`: Kubernetes namespace
- `status`: Operation result (success, error)

**Example:**
```promql
# Total log operations
kubernetes_pod_operations_total{operation="logs"}

# Failed exec operations
rate(kubernetes_pod_operations_total{
  operation="exec",
  status="error"
}[5m])
```

#### `kubernetes_pod_operation_duration_seconds`
Histogram of pod operation durations.

**Labels:**
- `operation`: Operation type
- `namespace`: Kubernetes namespace
- `status`: Operation result

**Buckets:** 0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0 seconds

### OAuth Authentication Metrics

#### `oauth_downstream_auth_total`
Counter of OAuth downstream authentication attempts.

**Labels:**
- `result`: Authentication result. `success`: a per-user client was built from the caller's token. `denied`: strict mode (always on with downstream OAuth) refused the request because no ID token reached the tool layer, or the per-user or impersonation client could not be built; the caller got an authentication error. `failure`: the non-strict fallback path could not build the per-user client, or the federation client provider failed to construct a client. `fallback`: non-strict mode served the request with the service account.

**Example:**
```promql
# Total successful OAuth authentications
oauth_downstream_auth_total{result="success"}

# OAuth fallback rate
rate(oauth_downstream_auth_total{result="fallback"}[5m])
/ rate(oauth_downstream_auth_total[5m])
```

### Session Metrics

#### `active_port_forward_sessions`
Gauge of active port-forward sessions.

**Example:**
```promql
# Current active sessions
active_port_forward_sessions

# Average active sessions over time
avg_over_time(active_port_forward_sessions[1h])
```

### CAPI/Federation Metrics

These metrics are specific to multi-cluster federation mode and use cardinality controls to prevent metric explosion.

#### Why `target_cluster_type`

`ClassifyClusterName` reduces the name of the cluster an operation targets to one of `management`, `production`, `staging`, `development`, `cicd`, `operations` or `other`. That class is exported as `target_cluster_type` on the metrics, `target_cluster_type` in the audit log and `mcp.target_cluster_type` on spans.

It is not called `cluster_type` because observability platforms attach a label of that name to everything they scrape to say **where the exporter runs**: on Giant Swarm installations every remote-written series carries `cluster_type="management_cluster"` or `"workload_cluster"` next to `cluster_id` and `installation`. Prometheus remote-write external labels never overwrite a label the series already has, so a series-level `cluster_type` shadows the platform's, and a fleet-wide query such as `mcp_kubernetes_operations_total{cluster_type="management_cluster"}` returns nothing for mcp-kubernetes. The `target_` prefix keeps the two apart: `cluster_type` is the cluster mcp-kubernetes runs in, `target_cluster_type` is the class of cluster it talked to.

Before this rename the label was `cluster_type` on `mcp_kubernetes_operations_total`, `mcp_kubernetes_operation_duration_seconds` and `mcp_kubernetes_wc_auth_total`, and `cluster` on `mcp_kubernetes_impersonation_total` and `mcp_kubernetes_federation_client_creations_total`. Dashboards, recording rules and saved queries that used either need the new name; the old labels are not emitted alongside, since a compatibility alias would keep the collision.

#### `mcp_kubernetes_operations_total` (workload scope)
Counter of operations performed on remote clusters.

**Labels:**
- `cluster_scope`: `workload`
- `discovery_mode`: `capi`
- `target_cluster_type`: Classified type of the target cluster (production, staging, development, cicd, operations, other)
- `operation`: Operation type (get, list, create, delete, etc.)
- `status`: Operation result (success, error)

**Note:** Cluster names are automatically classified into types to prevent high cardinality.

**Example:**
```promql
# Total operations on production clusters
mcp_kubernetes_operations_total{
  cluster_scope="workload",
  discovery_mode="capi",
  target_cluster_type="production"
}

# Error rate on remote clusters
rate(mcp_kubernetes_operations_total{
  cluster_scope="workload",
  discovery_mode="capi",
  status="error"
}[5m])
/ rate(mcp_kubernetes_operations_total{
  cluster_scope="workload",
  discovery_mode="capi"
}[5m])
```

#### `mcp_kubernetes_operation_duration_seconds` (workload scope)
Histogram of remote cluster operation durations.

**Labels:**
- `cluster_scope`: `workload`
- `discovery_mode`: `capi`
- `target_cluster_type`: Classified type of the target cluster
- `operation`: Operation type

**Buckets:** 0.001, 0.01, 0.1, 0.5, 1.0, 2.5, 5.0, 10.0 seconds

**Example:**
```promql
# P95 duration for production cluster operations
histogram_quantile(0.95,
  rate(mcp_kubernetes_operation_duration_seconds_bucket{
    cluster_scope="workload",
    discovery_mode="capi",
    target_cluster_type="production"
  }[5m])
)
```

#### `mcp_kubernetes_impersonation_total`
Counter of impersonation requests.

**Labels:**
- `user_domain`: Email domain of the user (e.g., "giantswarm.io")
- `target_cluster_type`: Classified type of the target cluster
- `result`: Result (success, error, denied)

**Note:** User emails are reduced to domains to prevent high cardinality and protect PII.

**Example:**
```promql
# Total impersonation by domain
sum by (user_domain) (mcp_kubernetes_impersonation_total)

# Impersonation denial rate
rate(mcp_kubernetes_impersonation_total{result="denied"}[5m])
/ rate(mcp_kubernetes_impersonation_total[5m])
```

#### `mcp_kubernetes_federation_client_creations_total`
Counter of federation client creation attempts.

**Labels:**
- `target_cluster_type`: Classified type of the target cluster
- `result`: Result (success, error, cached)

**Example:**
```promql
# Cache hit ratio
mcp_kubernetes_federation_client_creations_total{result="cached"}
/ sum(mcp_kubernetes_federation_client_creations_total)
```

#### `mcp_kubernetes_privileged_access_total`
Counter of privileged access attempts (ServiceAccount-based secret access and CAPI discovery).

**Labels:**
- `user_domain`: Email domain of the user (e.g., "giantswarm.io") for cardinality control
- `operation`: The type of privileged operation (`secret_access` or `capi_discovery`)
- `result`: Result (`success`, `error`, `rate_limited`, `fallback`)

**Use Cases:**
- Monitor ServiceAccount-based privileged access patterns
- Detect rate limiting or abuse attempts
- Track fallback to user credentials (should be 0 in strict mode)
- Compare secret access vs CAPI discovery usage

**Example:**
```promql
# Rate of all privileged access attempts
rate(mcp_kubernetes_privileged_access_total[5m])

# Rate of CAPI discovery vs secret access
rate(mcp_kubernetes_privileged_access_total{operation="capi_discovery"}[5m])
rate(mcp_kubernetes_privileged_access_total{operation="secret_access"}[5m])

# Rate-limited requests (potential abuse)
rate(mcp_kubernetes_privileged_access_total{result="rate_limited"}[5m])

# Fallback to user credentials (should be 0 in strict mode)
rate(mcp_kubernetes_privileged_access_total{result="fallback"}[5m])
```

#### `mcp_kubernetes_wc_auth_total`
Counter of workload cluster authentication attempts. Distinguishes between authentication modes.

**Labels:**
- `auth_mode`: Authentication mode (`impersonation` or `sso-passthrough`)
- `target_cluster_type`: Classified type of the target cluster (production, staging, development, cicd, operations, other)
- `result`: Result (`success`, `error`, `token_missing`, `token_expired`)

**Use Cases:**
- Monitor adoption of SSO passthrough mode
- Track authentication failures by mode
- Detect clusters with auth issues
- Compare success rates between auth modes

**Example:**
```promql
# Total auth by mode
sum by (auth_mode) (mcp_kubernetes_wc_auth_total)

# SSO passthrough success rate
sum(rate(mcp_kubernetes_wc_auth_total{auth_mode="sso-passthrough", result="success"}[5m]))
/ sum(rate(mcp_kubernetes_wc_auth_total{auth_mode="sso-passthrough"}[5m]))

# Token-related failures in SSO passthrough mode
rate(mcp_kubernetes_wc_auth_total{auth_mode="sso-passthrough", result=~"token.*"}[5m])
```

The `mcp_kubernetes_client_cache_*` metrics report two caches. The workload
cluster client cache (CAPI mode) records series without a `cache` label. The
management cluster client cache of `--downstream-oauth`, one client per OAuth
bearer token, records series with `cache="bearer"`. Both caches take their TTL
and size from `CLIENT_CACHE_TTL` and `CLIENT_CACHE_MAX_ENTRIES`.

#### `mcp_kubernetes_client_cache_hits_total`
Counter of client cache hits.

**Labels:**
- `cluster`: Cluster name (may have high cardinality; workload cluster cache only)
- `cache`: `bearer` for the bearer token client cache

#### `mcp_kubernetes_client_cache_misses_total`
Counter of client cache misses.

**Labels:**
- `cluster`: Cluster name (may have high cardinality; workload cluster cache only)
- `cache`: `bearer` for the bearer token client cache

#### `mcp_kubernetes_client_cache_evictions_total`
Counter of client cache evictions.

**Labels:**
- `reason`: Eviction reason (expired, lru, manual)
- `cache`: `bearer` for the bearer token client cache

**Example:**
```promql
# Cache eviction rate by reason
sum by (reason) (rate(mcp_kubernetes_client_cache_evictions_total[5m]))
```

#### `mcp_kubernetes_client_cache_entries`
Gauge of current entries in the client cache.

**Labels:**
- `cache`: `bearer` for the bearer token client cache

**Example:**
```promql
# Current cache size
mcp_kubernetes_client_cache_entries

# Cache capacity utilization (if max entries is 1000)
mcp_kubernetes_client_cache_entries / 1000
```

## Example Prometheus Queries

### Service Health

```promql
# Request success rate (non-5xx responses)
sum(rate(http_requests_total{status!~"5.."}[5m]))
/ sum(rate(http_requests_total[5m]))

# Kubernetes API error rate (management cluster)
sum(rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  discovery_mode="single",
  status="error"
}[5m]))
/ sum(rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  discovery_mode="single"
}[5m]))
```

### Performance Monitoring

```promql
# P95 HTTP request duration
histogram_quantile(0.95,
  sum by (le) (rate(http_request_duration_seconds_bucket[5m]))
)

# P95 Kubernetes operation duration (management cluster)
histogram_quantile(0.95,
  sum by (le, operation) (
    rate(mcp_kubernetes_operation_duration_seconds_bucket{
      cluster_scope="management",
      discovery_mode="single"
    }[5m])
  )
)
```

### Resource Usage

```promql
# Requests per second
rate(http_requests_total[1m])

# Kubernetes operations per second by type (management cluster)
sum by (operation) (rate(mcp_kubernetes_operations_total{
  cluster_scope="management",
  discovery_mode="single"
}[1m]))
```

## Prometheus Scraping Configuration

Add the following to your Prometheus configuration:

```yaml
scrape_configs:
  - job_name: 'mcp-kubernetes'
    static_configs:
      - targets: ['mcp-kubernetes:8080']
    metrics_path: '/metrics'
    scrape_interval: 15s
```

## Kubernetes ServiceMonitor

For Prometheus Operator, use a ServiceMonitor:

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata:
  name: mcp-kubernetes
  namespace: default
spec:
  selector:
    matchLabels:
      app: mcp-kubernetes
  endpoints:
    - port: http
      path: /metrics
      interval: 15s
```

## Example Alerts

Aggregate `by` the labels your Alertmanager routes, groups and inhibits on. Giant
Swarm's groups notifications by `cluster_id` and `installation`, prints them as
`Cluster: <installation> / <cluster_id>` and matches every `cancel_if_*`
inhibition on `equal: [cluster_id]`; a plain `sum()` drops those labels and the
notification cannot say which cluster it is about. The chart's own rules
(`helm/mcp-kubernetes/templates/prometheusrule.yaml`) keep
`cluster_id, installation, pipeline, provider, namespace` on every expression.

### High Error Rate

```yaml
groups:
  - name: mcp-kubernetes
    rules:
      - alert: HighErrorRate
        expr: |
          (
            sum by (cluster_id, installation, namespace) (rate(http_requests_total{status=~"5.."}[5m]))
            / sum by (cluster_id, installation, namespace) (rate(http_requests_total[5m]))
          ) > 0.05
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "High error rate in mcp-kubernetes"
          description: "Error rate is {{ $value | humanizePercentage }}"
```

### Slow Operations

```yaml
      - alert: SlowKubernetesOperations
        expr: |
          histogram_quantile(0.95,
            sum by (le, cluster_id, installation, namespace, operation) (
              rate(mcp_kubernetes_operation_duration_seconds_bucket{
                cluster_scope="management",
                discovery_mode="single"
              }[5m])
            )
          ) > 2
        for: 10m
        labels:
          severity: warning
        annotations:
          summary: "Slow Kubernetes operations detected"
          description: "P95 duration for {{ $labels.operation }} is {{ $value }}s"
```

### OAuth Authentication Issues

```yaml
      # Strict mode records "denied", not "failure", when it cannot act as the
      # caller; count both so the alert can fire on a production deployment.
      - alert: OAuthAuthenticationFailures
        expr: |
          rate(oauth_downstream_auth_total{result=~"failure|denied"}[5m]) > 0.1
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "OAuth authentication failures detected"
          description: "Failure rate: {{ $value | humanize }} per second"
```

### Federation/CAPI Alerts

```yaml
      - alert: HighClusterOperationErrorRate
        expr: |
          (
            sum by (cluster_id, installation, namespace) (rate(mcp_kubernetes_operations_total{
              cluster_scope="workload",
              discovery_mode="capi",
              status="error"
            }[5m]))
            / sum by (cluster_id, installation, namespace) (rate(mcp_kubernetes_operations_total{
              cluster_scope="workload",
              discovery_mode="capi"
            }[5m]))
          ) > 0.1
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "High error rate in remote cluster operations"
          description: "Error rate is {{ $value | humanizePercentage }}"

      - alert: ImpersonationDenials
        expr: |
          rate(mcp_kubernetes_impersonation_total{result="denied"}[5m]) > 0.1
        for: 5m
        labels:
          severity: warning
        annotations:
          summary: "Impersonation requests being denied"
          description: "Denial rate: {{ $value | humanize }} per second"

      - alert: HighClientCacheEvictions
        expr: |
          rate(mcp_kubernetes_client_cache_evictions_total{reason="lru"}[5m]) > 1
        for: 10m
        labels:
          severity: info
        annotations:
          summary: "High LRU cache evictions - consider increasing cache size"
          description: "Eviction rate: {{ $value | humanize }} per second"

      - alert: SlowRemoteClusterOperations
        expr: |
          histogram_quantile(0.95,
            sum by (le, cluster_id, installation, namespace, target_cluster_type) (
              rate(mcp_kubernetes_operation_duration_seconds_bucket{
                cluster_scope="workload",
                discovery_mode="capi"
              }[5m])
            )
          ) > 5
        for: 10m
        labels:
          severity: warning
        annotations:
          summary: "Slow remote cluster operations"
          description: "P95 duration for {{ $labels.target_cluster_type }} clusters is {{ $value }}s"
```

## Grafana Dashboards

`mcp-kubernetes` includes three pre-built Grafana dashboards that can be provisioned via Helm. These dashboards provide comprehensive observability for different personas.

### Enabling Dashboards

Dashboards are provisioned as ConfigMaps that can be discovered by [Grafana's sidecar](https://github.com/grafana/helm-charts/tree/main/charts/grafana#sidecar-for-dashboards):

```yaml
# values.yaml
grafanaDashboards:
  enabled: true
  namespace: monitoring  # Optional: defaults to release namespace
  labels:
    grafana_dashboard: "1"  # Required for sidecar discovery
  folder: "mcp-kubernetes"
  dashboards:
    administrator:
      enabled: true
    security:
      enabled: true
    clusterOperator:
      enabled: true
```

### Available Dashboards

#### 1. Platform Administrator Dashboard

**UID:** `mcp-k8s-administrator`

Monitor service health, performance, and Kubernetes operations. Ideal for platform teams responsible for running mcp-kubernetes.

**Rows:**
- **Service Health Overview** - Request rate, error rate, P95 latency, active sessions
- **Request Performance** - Latency percentiles, request rate by status
- **Kubernetes Operations Health** - Operations by type, error rates, durations
- **OAuth/Authentication Health** - Success rate, SSO token injection, client registrations
- **Pod Operations** - Logs, exec operations
- **Kubernetes Resources** - Pod CPU/memory (requires kube-state-metrics)

**Data Source Requirements:** Prometheus (required)

#### 2. Security Operations Dashboard

**UID:** `mcp-k8s-security`

Incident investigation, audit trails, and anomaly detection. Designed for security teams and compliance auditing.

**Rows:**
- **Security Overview (24h)** - Total operations, failures, rate limit violations, impersonation denials
- **Impersonation Monitoring** - By user domain, denied requests, by target cluster type
- **Privileged Access Tracking** - Secret access by domain, rate-limited attempts
- **OAuth Security Events** - Rate limits, redirect URI rejections, code/token reuse, PKCE failures
- **Client Registration Security** - New registrations by type, client count, CIMD operations
- **Authentication Events** - Auth mode distribution, token issues, errors by cluster
- **Audit Logs** - Real-time log viewer (requires Loki)

**Data Source Requirements:** Prometheus (required), Loki (required for audit logs)

#### 3. Cluster Operator Dashboard

**UID:** `mcp-k8s-cluster-operator`

Multi-cluster federation visibility and workload cluster operations. For teams managing fleet-scale Kubernetes deployments with CAPI mode.

**Rows:**
- **Federation Overview** - Cluster operations rate, cached clients, cache hit ratio
- **Workload Cluster Operations** - By target cluster type, error rates, durations
- **Client Cache Performance** - Cache entries, hit/miss ratio, evictions by reason
- **Workload Cluster Authentication** - Auth mode usage, SSO success rate, results by cluster
- **Federation Client Lifecycle** - Cached vs new clients, creation by target cluster type

**Data Source Requirements:** Prometheus (required)

### Dashboard Variables

All dashboards support these template variables:

| Variable | Description | Default |
|----------|-------------|---------|
| `$datasource` | Prometheus data source | Auto-detected |
| `$loki_datasource` | Loki data source (Security dashboard only) | Auto-detected |
| `$namespace` | Filter by Kubernetes namespace | All namespaces |

### Key Panels Reference

1. **Request Rate**: `rate(http_requests_total[1m])`
2. **Error Rate**: `rate(http_requests_total{status=~"5.."}[1m])`
3. **Request Duration (P50, P95, P99)**:
   ```promql
   histogram_quantile(0.50, rate(http_request_duration_seconds_bucket[5m]))
   histogram_quantile(0.95, rate(http_request_duration_seconds_bucket[5m]))
   histogram_quantile(0.99, rate(http_request_duration_seconds_bucket[5m]))
   ```
4. **Active Sessions**: `active_port_forward_sessions`
5. **Kubernetes Operations by Type**:
   ```promql
   sum by (operation) (rate(mcp_kubernetes_operations_total{
     cluster_scope="management",
     discovery_mode="single"
   }[1m]))
   ```
6. **Cache Hit Ratio**:
   ```promql
   100 * sum(rate(mcp_kubernetes_client_cache_hits_total[$__rate_interval]))
   / (sum(rate(mcp_kubernetes_client_cache_hits_total[$__rate_interval]))
      + sum(rate(mcp_kubernetes_client_cache_misses_total[$__rate_interval])))
   ```
7. **Impersonation Denials**:
   ```promql
   sum by (user_domain) (rate(mcp_kubernetes_impersonation_total{result="denied"}[$__rate_interval]))
   ```

## Tracing

When `TRACING_EXPORTER=otlp` is set, distributed traces are exported to an OTLP collector, over OTLP/HTTP or, with `OTEL_EXPORTER_OTLP_PROTOCOL=grpc`, over gRPC. The exporter sends `OTEL_EXPORTER_OTLP_HEADERS` with every export. The Helm chart renders both from `mcpKubernetes.instrumentation.otlpProtocol` and `otlpHeaders`:

```yaml
mcpKubernetes:
  instrumentation:
    tracingExporter: otlp
    otlpEndpoint: otlp-gateway.kube-system.svc:4317
    otlpProtocol: grpc
    otlpHeaders: X-Scope-OrgID=giantswarm
    otlpInsecure: true
```

### Spans

Every request except `/healthz`, `/readyz` and `/metrics` is a trace, joined to the caller's `traceparent` (muster's `mcp.tools/call` span, for a call through muster):

- `<METHOD> <route>` (e.g. `POST /mcp`): the HTTP server span, with the OpenTelemetry HTTP attributes (`http.request.method`, `http.route`, `http.response.status_code`).
- `mcp.<method>` (e.g. `mcp.tools/call`, `mcp.tools/list`): a server span per JSON-RPC request under the HTTP span, with `mcp.method`, `mcp.session.id` and `mcp.protocol.version`; `mcp.tools/call` also carries `mcp.tool.name` and `gen_ai.tool.name`.
- `tool.<name>` (e.g. `tool.capi_list_clusters`): the tool handler, under `mcp.tools/call`.

Sampling is parent-based: a sampled `traceparent` is always followed, a request without one is sampled at `OTEL_TRACES_SAMPLER_ARG` (`mcpKubernetes.instrumentation.traceSamplingRate`, 0.1).

### Trace ID Propagation

Trace IDs are propagated to Kubernetes audit logs via impersonation headers. This bridges the "audit gap" when the MCP server acts as a proxy:

```
Impersonate-Extra-trace-id: abc123def456...
```

Kubernetes audit logs will show:
```json
{
  "user": {
    "username": "jane@giantswarm.io",
    "extra": {
      "agent": ["mcp-kubernetes"],
      "trace-id": ["abc123def456..."]
    }
  }
}
```

This allows correlation between:
1. MCP server traces in your observability backend (Jaeger, Tempo, etc.)
2. Kubernetes audit logs on workload clusters

### Example Trace Queries

**Jaeger:**
```
service:mcp-kubernetes operation:tool.get
service:mcp-kubernetes mcp.target_cluster_type=production
service:mcp-kubernetes mcp.user.domain=giantswarm.io
```

**Grafana Tempo:**
```
{ span.mcp.target_cluster_type = "production" && span.mcp.tool = "delete" }
```

## Health Endpoints

`mcp-kubernetes` exposes standard Kubernetes health check endpoints:

### Liveness Probe (`/healthz`)

Returns `200 OK` if the server process is running. Use for Kubernetes liveness probes.

```yaml
livenessProbe:
  httpGet:
    path: /healthz
    port: 8080
  initialDelaySeconds: 5
  periodSeconds: 10
```

### Readiness Probe (`/readyz`)

Returns `200 OK` if the server is ready to receive traffic. Checks:
- Server is not shutting down
- Required components are initialized

```yaml
readinessProbe:
  httpGet:
    path: /readyz
    port: 8080
  initialDelaySeconds: 5
  periodSeconds: 10
```

### Detailed Health (`/healthz/detailed`)

Returns comprehensive health information including CAPI/federation status:

```json
{
  "status": "ok",
  "mode": "capi",
  "version": "1.0.0",
  "uptime": "4h32m",
  "management_cluster": {
    "connected": true,
    "capi_crd_available": true
  },
  "federation": {
    "enabled": true,
    "cached_clients": 42
  },
  "instrumentation": {
    "enabled": true
  }
}
```

**Mode values:**
- `capi`: Federation mode with CAPI cluster management
- `in-cluster`: Running inside a Kubernetes cluster with service account
- `local`: Running locally with kubeconfig

## Kubernetes API discovery

Resource type resolution reads API discovery documents (the groups and
resources an API server serves) from a cache shared per API server: the
documents are the same for every authenticated caller, and RBAC still decides
every read of a resource. The cache keeps the documents, never a client, so a
request is always sent with the credentials of the caller making it. The caller
that finds the cache empty or expired reads the documents with its own
credentials, and callers arriving meanwhile share that read. Any other caller is
authenticated once by the API server (`GET /api`) before it is served from the
cache, so credentials the server rejects get the rejection they would get
without the cache. A group version that the shared read could not load (an
aggregated API that is down) is read again, live, by each caller that asks for
it.

Documents expire after `--discovery-cache-ttl` (default `5m`), and a type not
found in them is looked up once more in documents read again. A version
removed from a CRD stays in the documents until they expire, so requests for it
fail with a 404 for up to the TTL. Set
`--discovery-cache-enabled=false` to read them on every resolution. In
`sso-passthrough` mode, `WC_DISABLE_CACHING=true` also turns off the
workload-cluster discovery cache; the management cluster's stays.

## Profiling

With `--pprof-enabled` (Helm value `mcpKubernetes.metrics.pprof.enabled`) the
metrics server also serves the `net/http/pprof` profiles under
`/debug/pprof/`. It is off by default: profiles expose stack traces and the
command line. The metrics server's write timeout rises to 2 minutes while
pprof is on, so CPU profiles and traces can run for up to 119 seconds.

```bash
kubectl --context <context> --namespace <namespace> port-forward deploy/mcp-kubernetes 9090:9090
go tool pprof http://localhost:9090/debug/pprof/profile?seconds=30
go tool pprof http://localhost:9090/debug/pprof/heap
```

## Cardinality Management

### Detailed Labels

By default, Kubernetes operation metrics only include low-cardinality labels (`operation`, `status`) to prevent cardinality explosion in large clusters.

To enable detailed labels (`namespace`, `resource_type`):

```bash
METRICS_DETAILED_LABELS=true
```

**Warning**: In clusters with >1000 namespaces, detailed labels can cause:
- Prometheus memory issues
- Slow queries
- Storage bloat

For large clusters, use traces instead of detailed metrics for per-namespace debugging.

### Recommended Prometheus Settings for Large Clusters

```yaml
# prometheus.yml
global:
  # Limit samples per scrape
  sample_limit: 10000

scrape_configs:
  - job_name: 'mcp-kubernetes'
    scrape_interval: 30s  # Increase interval
    metric_relabel_configs:
      # Drop high-cardinality labels if needed
      - source_labels: [namespace]
        regex: '.*'
        action: labeldrop
```

## Structured Audit Logging

`mcp-kubernetes` provides structured JSON logging for tool invocations to support security auditing and compliance.

### Log Format

Every tool invocation produces a structured log entry:

```json
{
  "level": "info",
  "msg": "tool_executed",
  "tool": "delete",
  "user_domain": "giantswarm.io",
  "group_count": 3,
  "target_cluster_type": "production",
  "namespace": "production",
  "resource_type": "pods",
  "duration": "0.523s",
  "success": true,
  "trace_id": "abc123def456..."
}
```

### Audit Log Fields

**Standard fields (cardinality-controlled):**
- `tool`: MCP tool name
- `user_domain`: User's email domain (not full email)
- `group_count`: Number of groups
- `target_cluster_type`: Classified type of the target cluster (same values as the metric label)
- `duration`: Execution duration
- `success`: Boolean success indicator
- `trace_id`: OpenTelemetry trace ID for correlation

**Optional fields:**
- `namespace`: Kubernetes namespace (when applicable)
- `resource_type`: Resource type (when applicable)
- `error`: Error message (when failed)

### Full Audit Logs

For compliance/audit purposes, a separate log stream can include full details:

```json
{
  "level": "info",
  "msg": "tool_audit",
  "tool": "delete",
  "user": "jane@giantswarm.io",
  "groups": ["github:org:giantswarm", "platform-team"],
  "cluster": "prod-wc-01",
  "namespace": "production",
  "resource_type": "pods",
  "resource_name": "nginx-abc123",
  "duration": "0.523s",
  "success": true,
  "trace_id": "abc123def456...",
  "span_id": "789xyz..."
}
```

**Warning:** Full audit logs contain PII (user emails) and sensitive infrastructure details. Ensure:
- Audit logs are stored securely
- Access controls are in place
- Retention policies comply with data protection regulations

### Loki/Grafana Log Queries

```logql
# All tool executions by a specific domain
{app="mcp-kubernetes"} |= "tool_executed" | json | user_domain="giantswarm.io"

# Failed operations on production clusters
{app="mcp-kubernetes"} |= "tool_failed" | json | target_cluster_type="production"

# Delete operations (security audit)
{app="mcp-kubernetes"} | json | tool="delete"

# Correlate logs with trace ID
{app="mcp-kubernetes"} | json | trace_id="abc123def456"
```

## Best Practices

1. **Sampling**: Set `OTEL_TRACES_SAMPLER_ARG` to an appropriate value (e.g., 0.1 for 10% sampling)
2. **Cardinality**: Keep `METRICS_DETAILED_LABELS=false` in large clusters
3. **Retention**: Configure appropriate retention policies for metrics and traces
4. **Alerting**: Set up alerts for critical metrics (error rates, latency)
5. **Dashboards**: Create Grafana dashboards for key metrics
6. **Monitoring**: Monitor the instrumentation overhead itself
7. **Health Checks**: Use `/healthz` and `/readyz` for Kubernetes probes
8. **Audit Logs**: Separate audit logs from operational logs for compliance
9. **Trace Correlation**: Use trace IDs to correlate MCP server logs with Kubernetes audit logs

## Troubleshooting

### Metrics Not Appearing

1. Check that `INSTRUMENTATION_ENABLED=true`
2. Verify Prometheus is scraping the `/metrics` endpoint
3. Check logs for instrumentation initialization errors
4. Ensure the metrics exporter is correctly configured

### High Cardinality

If you see high cardinality warnings:

1. Review label values (avoid using unique IDs as labels)
2. Consider using recording rules to pre-aggregate metrics
3. Adjust Prometheus storage settings

### Performance Impact

If instrumentation impacts performance:

1. Reduce trace sampling rate (`OTEL_TRACES_SAMPLER_ARG`)
2. Use `prometheus` exporter instead of `otlp` for lower overhead
3. Consider disabling tracing (`TRACING_EXPORTER=none`)
