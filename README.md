# mcp-kubernetes

A Model Context Protocol (MCP) server that provides tools for interacting with Kubernetes clusters.

## Features

- **Resource Management**: Get, list, describe, create, apply, delete, and patch Kubernetes resources
- **Pod Operations**: Get logs, execute commands, and set up port forwarding
- **Context Management**: List, get, and switch between Kubernetes contexts
- **Cluster Information**: Get API resources and cluster health status
- **Multiple Authentication Modes**: Support for kubeconfig, in-cluster, OAuth 2.1, and federated multi-cluster authentication
- **Multi-Cluster Support**: Federation with Cluster API (CAPI) for managing workload clusters from a management cluster
- **Multiple Transport Types**: Support for stdio and streamable HTTP
- **Safety Features**: Non-destructive mode, dry-run capability, and operation restrictions
- **OAuth 2.1 Support**: Secure token-based authentication with Dex OIDC (default) and Google OAuth providers
- **Production-Grade Observability**: OpenTelemetry instrumentation with Prometheus metrics and distributed tracing

## Installation

```bash
go install github.com/giantswarm/mcp-kubernetes@latest
```

## Usage

### Basic Usage

```bash
# Start the MCP server with default settings (stdio transport, kubeconfig authentication)
mcp-kubernetes serve

# Start with debug logging
mcp-kubernetes serve --debug

# Start with in-cluster authentication (when running as a pod in Kubernetes)
mcp-kubernetes serve --in-cluster
```

### Authentication Modes

The server supports multiple authentication modes:

#### Kubeconfig Authentication (Default)
Uses standard kubeconfig file authentication. The server will look for kubeconfig in the default locations (`~/.kube/config`) or use the `KUBECONFIG` environment variable.

```bash
# Use default kubeconfig
mcp-kubernetes serve

# Use specific kubeconfig (via environment variable)
KUBECONFIG=/path/to/kubeconfig mcp-kubernetes serve
```

#### In-Cluster Authentication
Uses service account token when running inside a Kubernetes pod. This mode automatically uses the mounted service account credentials.

```bash
# Enable in-cluster authentication
mcp-kubernetes serve --in-cluster
```

**Requirements for in-cluster mode:**
- Must be running inside a Kubernetes pod
- Service account token must be mounted at `/var/run/secrets/kubernetes.io/serviceaccount/token`
- CA certificate must be available at `/var/run/secrets/kubernetes.io/serviceaccount/ca.crt`
- Namespace must be available at `/var/run/secrets/kubernetes.io/serviceaccount/namespace`

#### OAuth 2.1 Authentication
Uses OAuth 2.1 with Dex OIDC (default) or Google OAuth provider for secure, token-based authentication (available for HTTP transports only).

The OAuth server reads its settings from the `OAUTH_*` environment variables of
mcp-oauth's [`oauthconfig`](https://github.com/giantswarm/mcp-oauth/blob/main/oauthconfig/doc.go).
Every secret also takes a `_FILE` variant naming a file that holds it.

```bash
# Start with Dex OAuth authentication (default provider)
export OAUTH_ISSUER=https://mcp.example.com
export OAUTH_DEX_ISSUER_URL=https://dex.example.com
export OAUTH_DEX_CLIENT_ID=mcp-kubernetes
export OAUTH_DEX_CLIENT_SECRET=YOUR_DEX_SECRET
export OAUTH_DEX_CONNECTOR_ID=github
export OAUTH_INITIAL_ACCESS_TOKEN=YOUR_SECURE_TOKEN
mcp-kubernetes serve --transport=streamable-http --enable-oauth

# Or use Google OAuth provider
export OAUTH_ISSUER=https://mcp.example.com
export OAUTH_PROVIDER=google
export OAUTH_GOOGLE_CLIENT_ID=YOUR_CLIENT_ID
export OAUTH_GOOGLE_CLIENT_SECRET=YOUR_CLIENT_SECRET
export OAUTH_INITIAL_ACCESS_TOKEN=YOUR_SECURE_TOKEN
mcp-kubernetes serve --transport=streamable-http --enable-oauth
```

mcp-kubernetes defaults `OAUTH_PROVIDER` to `dex` and
`OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS` to `true`.

The OAuth flags (`--oauth-base-url`, `--dex-*`, `--google-*`, `--valkey-*`,
`--initial-access-token`, ...) and their environment variables (`DEX_ISSUER_URL`,
`VALKEY_URL`, `ENABLE_CIMD`, ...) are deprecated aliases of the `OAUTH_*`
variables and log a warning. They are removed in a later release, once every
installation sets the `OAUTH_*` variables. An `OAUTH_*`
variable that is set wins over its deprecated alias. These flags keep working
because `oauthconfig` has no variable for them: `--allow-private-ip-redirect-uris`
(deprecated), `--allow-link-local-redirect-uris`, `--disable-dns-validation`,
`--disable-dns-validation-strict`, `--disable-authorization-time-validation`,
`--disable-strict-scheme-matching`, `--cimd-allow-private-ips` (deprecated) and
`--sso-allow-private-ips`.

**ID-JAG redemption** (the MCP Enterprise-Managed Authorization extension): with
`OAUTH_ACCESS_TOKEN_FORMAT=jwt`, a `private_key_jwt` client in
`OAUTH_PRE_REGISTERED_CLIENTS` whose `grant_types` include
`urn:ietf:params:oauth:grant-type:jwt-bearer`, and Dex in `OAUTH_TRUSTED_ISSUERS`
with `"idPAuthorizationServer": true`, the client exchanges an ID-JAG Dex issued
for this server for an access token of this server. See mcp-oauth's
[docs/id-jag.md](https://github.com/giantswarm/mcp-oauth/blob/main/docs/id-jag.md).

**See [docs/oauth.md](docs/oauth.md) for detailed OAuth setup and configuration.**

#### Federation (Multi-Cluster with CAPI)
Enables access to multiple workload clusters through a management cluster using Cluster API (CAPI). The server discovers workload clusters dynamically and uses user impersonation for RBAC enforcement on each cluster.

```bash
# Enable federation mode with OAuth (OAUTH_* variables as above)
mcp-kubernetes serve \
  --transport=streamable-http \
  --in-cluster \
  --enable-oauth \
  --downstream-oauth \
  --enable-capi
```

**Security model:**
- **Management Cluster RBAC**: Users must have permission to list CAPI Cluster resources and read kubeconfig secrets
- **Workload Cluster RBAC**: Operations use impersonation headers, delegating authorization to each cluster's RBAC policies
- **User Isolation**: Federated client reuse is scoped to the target cluster, user identity, and request credentials

**Impersonation headers added to workload cluster requests:**
- `Impersonate-User`: User's email from OAuth
- `Impersonate-Group`: User's groups from OAuth
- `Impersonate-Extra-agent`: `mcp-kubernetes` (for audit trail)

**SSO Token Passthrough Mode (Alternative):**

For organizations where workload cluster API servers are configured with OIDC authentication, an alternative authentication mode forwards the user's SSO token directly to workload clusters instead of using impersonation:

```yaml
# Helm values for SSO passthrough mode
capiMode:
  enabled: true
  workloadClusterAuth:
    mode: "sso-passthrough"  # Instead of default "impersonation"
    caSecretSuffix: "-ca"    # CA-only secrets (no admin credentials needed)
```

| Aspect | Impersonation (default) | SSO Passthrough |
|--------|------------------------|-----------------|
| ServiceAccount privileges | High (kubeconfig secrets) | **Low (CA secrets only)** |
| Kubeconfig secret access | Required | **Not required** |
| WC API server requirements | None | OIDC configuration required |
| Audit trail | Shows impersonated user | Shows direct OIDC user |
| Fallback behavior | N/A | **None (by design)** |

**Important:** There is no automatic fallback between modes. If SSO passthrough fails (e.g., WC API server rejects the token), the operation fails. This is intentional - mixing modes would require maintaining access to admin credentials, defeating the security benefit.

**See [docs/sso-passthrough-wc.md](docs/sso-passthrough-wc.md) for detailed configuration and requirements.**

### Observability

The server includes comprehensive OpenTelemetry instrumentation for production monitoring:

- **Metrics**: Prometheus-compatible metrics for HTTP requests, Kubernetes operations, and sessions
- **Distributed Tracing**: OpenTelemetry traces for request flows and K8s API calls
- **Metrics Endpoint**: `/metrics` endpoint for Prometheus scraping

```bash
# Enable instrumentation (enabled by default)
INSTRUMENTATION_ENABLED=true

# Configure metrics exporter (prometheus, otlp, stdout)
METRICS_EXPORTER=prometheus

# Configure tracing exporter (otlp, stdout, none)
TRACING_EXPORTER=otlp
OTEL_EXPORTER_OTLP_ENDPOINT=http://localhost:4318

# Set trace sampling rate (0.0 to 1.0)
OTEL_TRACES_SAMPLER_ARG=0.1
```

**Available Metrics:**
- `http_requests_total` - HTTP request counter
- `http_request_duration_seconds` - HTTP request duration histogram
- `mcp_kubernetes_operations_total` - Kubernetes operation counter (management + workload scopes)
- `mcp_kubernetes_operation_duration_seconds` - K8s operation duration histogram
- `kubernetes_pod_operations_total` - Pod operation counter
- `oauth_downstream_auth_total` - OAuth authentication counter
- `active_port_forward_sessions` - Active port-forward sessions gauge

**See [docs/observability.md](docs/observability.md) for detailed metrics documentation, Prometheus queries, and alerting examples.**

### Transport Types

#### Standard I/O (Default)
For local development and direct integration with MCP clients:
```bash
mcp-kubernetes serve --transport stdio
```

#### Streamable HTTP (Recommended for Production)
For network-accessible deployments. The HTTP transports refuse to start without
authentication: OAuth 2.1 (see [docs/oauth.md](docs/oauth.md)) or a static
bearer token of at least 32 characters, which every request to `/mcp` must send
as `Authorization: Bearer <token>`:
```bash
export MCP_KUBERNETES_AUTH_TOKEN="$(openssl rand -hex 32)"
mcp-kubernetes serve --transport streamable-http --http-addr :8080
```
The `sse` transport authenticates with the bearer token only.

### Configuration Options

```bash
# Safety and operation modes
--non-destructive     # Enable non-destructive mode (default: true)
--dry-run            # Enable dry run mode (default: false)

# Performance tuning
--qps-limit 20.0     # QPS limit for Kubernetes API calls
--burst-limit 30     # Burst limit for Kubernetes API calls
--discovery-cache-enabled      # Share API discovery documents per API server (default: true)
--discovery-cache-ttl 5m       # Age at which cached discovery documents are read again

# Authentication
--in-cluster                   # Use in-cluster authentication instead of kubeconfig
--enable-oauth                 # Enable OAuth 2.1 authentication (for HTTP transports); settings in OAUTH_* variables

# Debugging
--debug              # Enable debug logging
--pprof-enabled      # Serve /debug/pprof/ on the metrics server (default: false)

# Transport-specific options
--transport string            # Transport type: stdio or streamable-http
--http-addr :8080            # HTTP server address (for streamable-http)
--http-endpoint /mcp         # HTTP endpoint path (default: /mcp)
--max-request-size 5242880   # Largest request body in bytes, larger gets 413 (default: 5 MiB, env MAX_REQUEST_SIZE)
--disable-streaming          # Disable streaming for streamable-http transport
```

The HTTP transports answer requests without an `Origin` header and a browser's
requests from the server's own origin; any other origin gets 403 Forbidden.
Two environment variables, each a comma-separated list, widen that
(`mcp.allowedOrigins` and `mcp.allowedHosts` in the Helm chart):

| Variable | Meaning |
| --- | --- |
| `MCP_ALLOWED_ORIGINS` | Browser origins, `scheme://host[:port]`, that may call the MCP endpoint from another origin. With OAuth enabled, the origins of `ALLOWED_ORIGINS` are accepted too. |
| `MCP_ALLOWED_HOSTS` | `Host` header values the server is reached by. Unset: only a request on a loopback listener has its `Host` checked. Set: every request's `Host` must be one of them or a loopback host. |

## Running in Kubernetes

The recommended way to deploy mcp-kubernetes in a Kubernetes cluster is using the Helm chart, which handles RBAC, Ingress, TLS, and OAuth configuration.

### Using Helm (Recommended)

```bash
# Add the Giant Swarm app catalog
helm repo add giantswarm https://giantswarm.github.io/giantswarm-catalog/

# Install with default configuration
helm install mcp-kubernetes giantswarm/mcp-kubernetes

# Install with Ingress and TLS enabled
helm install mcp-kubernetes giantswarm/mcp-kubernetes \
  --set ingress.enabled=true \
  --set ingress.hosts[0].host=mcp.example.com \
  --set ingress.hosts[0].paths[0].path=/ \
  --set ingress.hosts[0].paths[0].pathType=Prefix \
  --set ingress.tls[0].secretName=mcp-kubernetes-tls \
  --set ingress.tls[0].hosts[0]=mcp.example.com

# Install with OAuth enabled
helm install mcp-kubernetes giantswarm/mcp-kubernetes \
  --set mcpKubernetes.oauth.enabled=true \
  --set mcpKubernetes.oauth.baseURL=https://mcp.example.com \
  --set mcpKubernetes.oauth.dex.issuerURL=https://dex.example.com \
  --set mcpKubernetes.oauth.dex.clientID=mcp-kubernetes \
  --set mcpKubernetes.oauth.existingSecret=mcp-kubernetes-oauth
```

See [helm/mcp-kubernetes/values.yaml](helm/mcp-kubernetes/values.yaml) for all configuration options, including:
- **Ingress**: TLS termination, custom annotations, multiple hosts
- **OAuth 2.1**: Dex or Google providers, client registration, downstream OAuth
- **CAPI Mode**: Multi-cluster federation via Cluster API
- **Observability**: Prometheus ServiceMonitor, OpenTelemetry tracing

### Connecting to the MCP Server

Once deployed with Ingress enabled, MCP clients connect to the `/mcp` endpoint:

```json
{
  "mcpServers": {
    "kubernetes": {
      "url": "https://mcp.example.com/mcp"
    }
  }
}
```

The endpoint path is configurable via `mcpKubernetes.httpEndpoint` in the Helm values (default: `/mcp`).

## Available Tools

Every tool's description and input schema, as a model reads them: [docs/tools.md](docs/tools.md) (generated with `make tools-doc`, kept current by a test).

The MCP server provides the following tools. The 15 tools that previously had a `kubernetes_` prefix remain invokable under their old `kubernetes_<name>` names as deprecated backward-compat aliases, but are hidden from `tools/list` so new clients only see the bare names below. The aliases will be removed in a future release; please migrate.

### Resource Management
- `get` - Get a specific resource
- `list` - List resources with pagination
- `describe` - Get detailed resource information
- `create` - Create a new resource
- `apply` - Apply resource configuration
- `delete` - Delete a resource
- `patch` - Patch a resource
- `scale` - Scale deployments, replicasets, statefulsets

### Pod Operations
- `logs` - Get logs from pod containers
- `exec` - Execute commands in pod containers

### Port Forwarding
- `port_forward` - Set up port forwarding to a pod or service
- `list_port_forward_sessions` - List active port-forward sessions
- `stop_port_forward_session` - Stop a specific port-forward session
- `stop_all_port_forward_sessions` - Stop all port-forward sessions

### Context Management
- `context_list` - List available Kubernetes contexts
- `context_get_current` - Get the current context
- `context_use` - Switch to a different context

### Cluster Information
- `api_resources` - Get available API resources
- `cluster_health` - Get cluster health information

### Access Control
- `can_i` - Check whether the current user can perform an action on a resource

### Cluster API (CAPI)
- `capi_list_clusters` - List Cluster API workload clusters
- `capi_get_cluster` - Get a Cluster API workload cluster
- `capi_resolve_cluster` - Resolve a CAPI cluster reference
- `capi_cluster_health` - Get health information for a CAPI workload cluster

## Development

### Building

```bash
make build
```

### Testing

```bash
make test
```

### Linting

```bash
make lint
```

## Security

### Authentication & Authorization

- The server runs in non-destructive mode by default
- Supports dry-run mode for safe operation testing
- Allows restriction of operations and namespaces
- Follows Kubernetes RBAC when using in-cluster authentication
- OAuth 2.1 support with PKCE enforcement for HTTP transports
- Downstream OAuth authentication for per-user RBAC enforcement

### Secret Management (CRITICAL for Production)

**⚠️ PRODUCTION REQUIREMENT:** You **MUST** use a secret management solution for production deployments.

**Recommended Solutions:**
- HashiCorp Vault
- AWS Secrets Manager
- Google Cloud Secret Manager
- Azure Key Vault
- Kubernetes External Secrets Operator

**NEVER use environment variables for secrets in production** because they:
- Are visible in process listings (`ps aux`, `docker inspect`)
- Get leaked in logs and error messages
- Have no audit trail or rotation support
- Are not encrypted at rest
- Cannot be securely deleted

**For detailed setup and examples**, see:
- [OAuth Authentication Guide](docs/oauth.md#production-secret-management)
- [Production Security Checklist](docs/oauth.md#security-checklist-for-production-comprehensive)
- [Incident Response Procedures](docs/oauth.md#incident-response-procedures)

### Security Best Practices

**Development:**
- Use environment variables **only** for local development
- Never commit secrets to Git
- Use pre-commit hooks (gitleaks, git-secrets)
- Generate secrets securely (avoid shell history)

**Production:**
- Store secrets in a secret manager (required)
- Enable encryption at rest for Kubernetes Secrets
- Rotate encryption keys every 90 days
- Enable audit logging and monitoring
- Use HTTPS with valid TLS certificates
- Follow the [comprehensive production checklist](docs/oauth.md#security-checklist-for-production-comprehensive)

## License

This project is licensed under the Apache License 2.0 - see the [LICENSE](LICENSE) file for details.
