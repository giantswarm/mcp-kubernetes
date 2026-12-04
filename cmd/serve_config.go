package cmd

import (
	"fmt"
	"log/slog"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/giantswarm/mcp-oauth/oauthconfig"

	"github.com/giantswarm/mcp-kubernetes/internal/server"
)

// OAuth provider constants - use server package constants for consistency
const (
	OAuthProviderDex    = server.OAuthProviderDex
	OAuthProviderGoogle = server.OAuthProviderGoogle
)

// URI scheme constants for URL validation
const (
	schemeHTTPS = "https"
	schemeHTTP  = "http"
)

// ServeConfig holds all configuration for the serve command.
type ServeConfig struct {
	// Transport settings
	Transport string
	HTTPAddr  string

	// Endpoint paths
	SSEEndpoint     string
	MessageEndpoint string
	HTTPEndpoint    string

	// MaxRequestSize is the largest request body in bytes the HTTP transports
	// accept; a larger one gets 413 Request Entity Too Large.
	MaxRequestSize int64

	// Kubernetes client settings
	NonDestructiveMode bool
	DryRun             bool
	QPSLimit           float32
	BurstLimit         int
	DebugMode          bool
	InCluster          bool

	// DiscoveryCache configures the sharing of API discovery documents per
	// API server.
	DiscoveryCache DiscoveryCacheServeConfig

	// OAuth configuration
	OAuth           OAuthServeConfig
	DownstreamOAuth bool

	// AuthToken is the static bearer token the HTTP transports require when
	// OAuth is not enabled (MCP_KUBERNETES_AUTH_TOKEN).
	AuthToken string

	// CAPI Mode configuration (multi-cluster federation)
	CAPIMode CAPIModeConfig

	// Metrics server configuration
	Metrics MetricsServeConfig
}

// MetricsServeConfig holds configuration for the metrics server.
type MetricsServeConfig struct {
	// Enabled determines whether to start the metrics server (default: true)
	Enabled bool

	// Addr is the address for the metrics server (e.g., ":9090")
	Addr string

	// Pprof serves net/http/pprof under /debug/pprof/ on the metrics server.
	Pprof bool
}

// DiscoveryCacheServeConfig configures the k8s.DiscoveryCache.
type DiscoveryCacheServeConfig struct {
	// Enabled shares discovery documents; false reads them from the API
	// server on every resource type resolution.
	Enabled bool

	// TTL is how long documents are used before they are read again.
	TTL time.Duration
}

// CAPIModeConfig holds CAPI federation mode configuration.
type CAPIModeConfig struct {
	// Enabled enables CAPI federation mode for multi-cluster operations
	Enabled bool

	// Cache configuration
	CacheTTL             string
	CacheMaxEntries      int
	CacheCleanupInterval string

	// OAuthTokenLifetime is the expected lifetime of OAuth tokens from your provider.
	// If CacheTTL exceeds this value, a warning is logged. This helps prevent
	// authentication failures from using cached clients with expired tokens.
	// Defaults to 1 hour if not specified.
	OAuthTokenLifetime string

	// Connectivity configuration
	ConnectivityTimeout        string
	ConnectivityRetryAttempts  int
	ConnectivityRetryBackoff   string
	ConnectivityRequestTimeout string
	ConnectivityQPS            float32
	ConnectivityBurst          int

	// Workload cluster authentication configuration
	WorkloadClusterAuth WorkloadClusterAuthConfig

	// Privileged access configuration (split-credential model)
	PrivilegedAccess PrivilegedAccessConfig
}

// WorkloadClusterAuthConfig configures how mcp-kubernetes authenticates to workload clusters.
type WorkloadClusterAuthConfig struct {
	// Mode determines the authentication method for workload clusters.
	// Options:
	//   - "impersonation" (default): Uses admin credentials from kubeconfig secrets
	//     with user impersonation headers.
	//   - "sso-passthrough": Forwards the user's SSO/OAuth ID token directly to
	//     workload cluster API servers. Requires WC API servers to be configured
	//     with OIDC authentication.
	Mode string

	// CAConfigMapSuffix is the suffix for CA ConfigMaps used in sso-passthrough mode.
	// The full ConfigMap name is: ${CLUSTER_NAME}${CAConfigMapSuffix}
	// These ConfigMaps contain the cluster's CA certificate (public key) for TLS verification.
	// Default: "-ca-public"
	CAConfigMapSuffix string

	// DisableCaching disables client caching in sso-passthrough mode.
	// When enabled, each request creates a fresh client with the current SSO token.
	// This is recommended for high-security deployments to ensure:
	//   - Tokens are never cached beyond their natural lifetime
	//   - Token revocation takes effect immediately
	//   - No risk of reusing expired tokens from cache
	//
	// Trade-off: Higher latency per request (no connection reuse).
	// Default: false (caching enabled for better performance)
	DisableCaching bool

	// GroupMappings is a map of source-group -> target-group for translating
	// OIDC group identifiers before setting Impersonate-Group headers.
	//
	// This is useful when the OIDC provider (e.g., Dex, Google, Okta) returns
	// group identifiers in a different format than what the workload cluster
	// RoleBindings expect. For example:
	//   - OIDC provider returns Azure AD display names ("customer:GroupA"),
	//     but workload cluster RoleBindings use Azure AD group GUIDs.
	//   - LDAP-backed provider returns group DNs, but the cluster expects short names.
	//
	// SECURITY: Mappings control which Kubernetes groups users are impersonated
	// into. Mapping to dangerous system groups (system:masters, system:nodes,
	// system:kube-controller-manager, system:kube-scheduler, system:kube-proxy)
	// is rejected at startup. Mapping to other "system:*" groups produces a
	// warning. Invalid mappings will prevent startup (fail-closed). Restrict
	// access to this configuration.
	//
	// Only used in "impersonation" mode. Unmapped groups pass through unchanged.
	// Configured via Helm values (native YAML map) or the WC_GROUP_MAPPINGS
	// environment variable (JSON-serialized by the Helm template).
	GroupMappings map[string]string
}

// PrivilegedAccessConfig configures the split-credential model for privileged access.
// When enabled, the ServiceAccount token is used for kubeconfig secret access and
// CAPI cluster discovery instead of user OAuth tokens. This prevents users from
// bypassing impersonation by extracting admin credentials via kubectl.
type PrivilegedAccessConfig struct {
	// Enabled controls whether the split-credential model is active.
	//
	// When true (default), a HybridOAuthClientProvider is created and
	// WithPrivilegedAccess is passed to the Manager. The resulting
	// CredentialMode depends on PrivilegedCAPIDiscovery:
	//   - true  → CredentialModeFullPrivileged
	//   - false → CredentialModePrivilegedSecrets
	//
	// When false, no privileged provider is created and the Manager
	// uses CredentialModeUser: all operations (CAPI discovery, secret
	// access) use the user's own OAuth token and RBAC.
	//
	// Default: true
	Enabled *bool

	// Strict mode: When enabled, fails instead of falling back to user credentials
	// when ServiceAccount access is unavailable.
	//
	// SECURITY RECOMMENDATION:
	// Enable this in production to enforce the split-credential security model.
	// When disabled (default), the system falls back to user credentials,
	// which may require users to have secret read permissions (weaker security).
	//
	// Default: false (fallback enabled for backward compatibility)
	Strict bool

	// PrivilegedCAPIDiscovery controls whether CAPI cluster discovery uses
	// ServiceAccount credentials instead of user credentials.
	//
	// When enabled (default), the ServiceAccount discovers all CAPI clusters,
	// eliminating the need for users to have cluster-scoped CAPI permissions.
	// This is the recommended setting because granting every user cluster-scoped
	// CAPI permissions is impractical in multi-tenant environments.
	//
	// When disabled, users must have their own RBAC permissions to list
	// clusters.cluster.x-k8s.io resources. This limits cluster visibility
	// to what the user's RBAC allows, providing tenant-level isolation of
	// cluster discovery.
	//
	// VISIBILITY NOTE:
	// When enabled, all users can see all CAPI clusters (names, namespaces,
	// status). Access to workload cluster operations is still governed by
	// the user's own RBAC via impersonation.
	//
	// Default: true (privileged CAPI discovery enabled)
	PrivilegedCAPIDiscovery *bool

	// RateLimitPerSecond is the rate limit for privileged access per user (requests/second).
	// Prevents abuse by limiting how often a user can trigger ServiceAccount-based secret access.
	// Default: 10.0
	RateLimitPerSecond float64

	// RateLimitBurst is the burst size for privileged access per user.
	// Allows short bursts of requests above the rate limit.
	// Default: 20
	RateLimitBurst int
}

// OAuthServeConfig holds OAuth-specific configuration.
type OAuthServeConfig struct {
	Enabled          bool
	DisableStreaming bool
	TLSCertFile      string
	TLSKeyFile       string

	// Settings is mcp-oauth's configuration, read from the OAUTH_* variables
	// by loadOAuthSettings.
	Settings oauthconfig.Settings
}

// loadEnvIfEmpty loads an environment variable into a string pointer if it's empty.
func loadEnvIfEmpty(target *string, envKey string) {
	if *target == "" {
		*target = os.Getenv(envKey)
	}
}

// loadBoolEnv sets target from a boolean environment variable; an invalid
// value is logged and leaves target unchanged.
func loadBoolEnv(target *bool, envKey string) {
	raw := os.Getenv(envKey)
	if raw == "" {
		return
	}
	parsed, err := strconv.ParseBool(raw)
	if err != nil {
		slog.Warn("invalid boolean environment variable, using default", //nolint:gosec // G706: env var from operator, not end-user input
			"name", envKey, "value", raw, "default", *target, "error", err)
		return
	}
	*target = parsed
}

// validURISchemePattern defines valid URI scheme syntax per RFC 3986 Section 3.1.
// Scheme must start with a letter and be followed by any combination of letters,
// digits, plus (+), hyphen (-), or period (.).
// Examples: http, https, cursor, vscode, vscode-insiders, my.app
var validURISchemePattern = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*$`)

// validateTrustedSchemes validates that all trusted URI schemes conform to RFC 3986 syntax.
// This is a defense-in-depth measure to ensure only valid scheme names are accepted.
// Per RFC 3986 Section 3.1, schemes must:
// - Start with a letter (a-z, A-Z)
// - Followed by any combination of letters, digits, plus (+), hyphen (-), or period (.)
// Schemes are normalized to lowercase for comparison.
func validateTrustedSchemes(schemes []string) error {
	if len(schemes) == 0 {
		return nil // Empty is valid (feature disabled)
	}

	for _, scheme := range schemes {
		// Check for empty scheme
		if scheme == "" {
			return fmt.Errorf("trusted scheme cannot be empty")
		}

		// Check length bounds (reasonable limit for scheme names)
		if len(scheme) > 64 {
			return fmt.Errorf("trusted scheme %q is too long (max 64 characters)", scheme)
		}

		// Validate against RFC 3986 scheme syntax
		if !validURISchemePattern.MatchString(scheme) {
			return fmt.Errorf("trusted scheme %q is invalid per RFC 3986 (must start with letter, followed by letters, digits, +, -, or .)", scheme)
		}

		// Warn about potentially dangerous schemes (but still allow them - operator's choice)
		lowerScheme := strings.ToLower(scheme)
		switch lowerScheme {
		case schemeHTTP, schemeHTTPS:
			slog.Warn("trustedPublicRegistrationSchemes includes a web scheme - this allows unauthenticated registration for web clients which may be a security risk",
				"scheme", scheme,
				"recommendation", "Consider using a registration token for web clients instead")
		case "javascript", "data", "file", "ftp":
			return fmt.Errorf("trusted scheme %q is not allowed - these schemes pose security risks (XSS, local file access)", scheme)
		}
	}

	return nil
}

// validateTLSFiles refuses a certificate without its key or a key without
// its certificate.
func validateTLSFiles(certFile, keyFile string) error {
	if (certFile == "") != (keyFile == "") {
		return fmt.Errorf("both --tls-cert-file and --tls-key-file must be provided together for HTTPS")
	}
	return nil
}

// authTokenEnv carries the static bearer token of the HTTP transports.
const authTokenEnv = "MCP_KUBERNETES_AUTH_TOKEN" //nolint:gosec // G101: an environment variable name, not a credential

// memoryStorageWarning returns the startup warning for OAuth with in-memory
// token storage (the default), or "" for persistent storage.
func memoryStorageWarning(settings oauthconfig.Settings) string {
	if settings.Valkey == nil {
		return "OAuth is enabled with in-memory token storage: sessions are lost on every pod restart " +
			"and rolling update, and are not shared between replicas"
	}
	return ""
}

// validateMaxRequestSize refuses a request size limit that would reject every
// request with a body.
func validateMaxRequestSize(config ServeConfig) error {
	if config.Transport != transportStdio && config.MaxRequestSize <= 0 {
		return fmt.Errorf("--max-request-size must be a positive number of bytes, got %d", config.MaxRequestSize)
	}
	return nil
}

// minAuthTokenLength is the shortest static bearer token accepted (32 bytes,
// e.g. `openssl rand -hex 16`).
const minAuthTokenLength = 32

// validateHTTPAuth refuses a network transport without authentication: the
// server acts with its Kubernetes credentials for every caller it accepts.
// streamable-http authenticates through OAuth 2.1 or a static bearer token,
// sse through the static bearer token only; stdio is a local process.
func validateHTTPAuth(config ServeConfig) error {
	switch config.Transport {
	case transportStreamableHTTP:
		if config.OAuth.Enabled {
			if config.AuthToken != "" {
				return fmt.Errorf("%s and --enable-oauth are mutually exclusive: choose one authentication for the streamable-http transport", authTokenEnv)
			}
			return nil
		}
	case transportSSE:
		if config.OAuth.Enabled {
			return fmt.Errorf("--enable-oauth is supported on the streamable-http transport only; the sse transport authenticates with %s", authTokenEnv)
		}
	default:
		return nil
	}
	if config.AuthToken == "" {
		return fmt.Errorf("the %s transport requires authentication: enable OAuth (--enable-oauth, streamable-http only) or set %s to a bearer token of at least %d characters", config.Transport, authTokenEnv, minAuthTokenLength)
	}
	if len(config.AuthToken) < minAuthTokenLength {
		return fmt.Errorf("%s must be at least %d characters long", authTokenEnv, minAuthTokenLength)
	}
	return nil
}

const (
	flagAllowPrivateOAuthURLs        = "allow-private-oauth-urls"
	allowPrivateOAuthURLsDeprecation = "it has no effect: the OAuth issuer is no longer checked for private addresses at startup; remove it"
)
