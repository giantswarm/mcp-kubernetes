package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	brandmcpgo "github.com/giantswarm/mcp-toolkit/brand/mcpgo"
	tklogging "github.com/giantswarm/mcp-toolkit/telemetry/logging"
	"github.com/giantswarm/mcp-toolkit/toolpolicy"
	policymcpgo "github.com/giantswarm/mcp-toolkit/toolpolicy/mcpgo"
	"github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/mcp-kubernetes/internal/federation"
	"github.com/giantswarm/mcp-kubernetes/internal/instrumentation"
	"github.com/giantswarm/mcp-kubernetes/internal/k8s"
	"github.com/giantswarm/mcp-kubernetes/internal/logging"
	"github.com/giantswarm/mcp-kubernetes/internal/mcp/oauth"
	"github.com/giantswarm/mcp-kubernetes/internal/server"
	"github.com/giantswarm/mcp-kubernetes/internal/server/middleware"
	"github.com/giantswarm/mcp-kubernetes/internal/tools"
	"github.com/giantswarm/mcp-kubernetes/internal/tools/capi"
	"github.com/giantswarm/mcp-kubernetes/internal/tools/cluster"
	contexttools "github.com/giantswarm/mcp-kubernetes/internal/tools/context"
	"github.com/giantswarm/mcp-kubernetes/internal/tools/pod"
	"github.com/giantswarm/mcp-kubernetes/internal/tools/resource"
)

// Transport type constants for the MCP server.
const (
	transportStdio          = "stdio"
	transportSSE            = "sse"
	transportStreamableHTTP = "streamable-http"
)

// envValueTrue is the string value used to enable boolean environment variables.
const envValueTrue = "true"

// defaultOAuthTokenLifetime is a reasonable default assumption for OAuth token lifetime.
// Most OIDC providers issue tokens with 1-hour lifetime. This is used to warn operators
// if their cache TTL exceeds this value, which could lead to using expired tokens.
const defaultOAuthTokenLifetime = 1 * time.Hour

// parseDurationEnv parses a duration from an environment variable value.
// Returns the parsed duration and true if successful, or zero and false if parsing fails.
// Logs a warning if the value is present but invalid.
func parseDurationEnv(value, envName string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		slog.Warn("invalid duration for environment variable",
			"env", envName,
			"value", value,
			"error", err)
		return 0, false
	}
	return d, true
}

// applyBearerClientCacheConfig sets the TTL and size of the bearer token
// client cache from CLIENT_CACHE_TTL and CLIENT_CACHE_MAX_ENTRIES, the
// settings of the workload cluster client cache. Unset values keep the
// defaults of k8s.NewBearerTokenClientFactory.
func applyBearerClientCacheConfig(k8sConfig *k8s.ClientConfig, capi CAPIModeConfig) error {
	if capi.CacheTTL != "" {
		ttl, err := time.ParseDuration(capi.CacheTTL)
		if err != nil {
			return fmt.Errorf("invalid CLIENT_CACHE_TTL: %w", err)
		}
		k8sConfig.CacheTTL = ttl
	}
	if capi.CacheMaxEntries > 0 {
		k8sConfig.CacheMaxEntries = capi.CacheMaxEntries
	}
	return nil
}

func configureDiscoveryCaches(config ServeConfig) (managementCache, workloadCache *k8s.DiscoveryCache) {
	if !config.DiscoveryCache.Enabled {
		return nil, nil
	}
	managementCache = k8s.NewDiscoveryCache(config.DiscoveryCache.TTL)
	workloadCache = managementCache
	if config.CAPIMode.WorkloadClusterAuth.Mode == string(federation.WorkloadClusterAuthModeSSOPassthrough) &&
		config.CAPIMode.WorkloadClusterAuth.DisableCaching {
		workloadCache = nil
	}
	return managementCache, workloadCache
}

// parseIntEnv parses an integer from an environment variable value.
// Returns the parsed int and true if successful, or zero and false if parsing fails.
// Logs a warning if the value is present but invalid.
func parseIntEnv(value, envName string) (int, bool) {
	if value == "" {
		return 0, false
	}
	n, err := strconv.Atoi(value)
	if err != nil {
		slog.Warn("invalid integer for environment variable", //nolint:gosec // G706: env var from operator, not end-user input
			"env", envName,
			"value", value,
			"error", err)
		return 0, false
	}
	return n, true
}

// parseFloat64Env parses a float64 from an environment variable value.
// Returns the parsed float and true if successful, or zero and false if parsing fails.
// Logs a warning if the value is present but invalid.
func parseFloat64Env(value, envName string) (float64, bool) {
	if value == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(value, 64)
	if err != nil {
		slog.Warn("invalid float for environment variable", //nolint:gosec // G706: env var from operator, not end-user input
			"env", envName,
			"value", value,
			"error", err)
		return 0, false
	}
	return f, true
}

// parseFloat32Env parses a float32 from an environment variable value.
// Delegates to parseFloat64Env and casts the result.
func parseFloat32Env(value, envName string) (float32, bool) {
	f, ok := parseFloat64Env(value, envName)
	return float32(f), ok
}

// splitAndTrimAudiences splits a comma-separated string into a slice of trimmed audiences.
// Empty entries are filtered out. Returns nil if the result is empty.
// This is used to parse OAUTH_TRUSTED_AUDIENCES env var.
func splitAndTrimAudiences(value string) []string {
	if value == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed != "" {
			result = append(result, trimmed)
		}
	}
	if len(result) == 0 {
		return nil
	}
	return result
}

// newServeCmd creates the Cobra command for starting the MCP server.
func newServeCmd() *cobra.Command {
	var (
		nonDestructiveMode bool
		dryRun             bool
		qpsLimit           float32
		burstLimit         int
		debugMode          bool
		inCluster          bool

		// Discovery cache options
		discoveryCacheEnabled bool
		discoveryCacheTTL     time.Duration

		// Transport options
		transport       string
		httpAddr        string
		sseEndpoint     string
		messageEndpoint string
		httpEndpoint    string
		maxRequestSize  int64

		// Metrics server options
		metricsEnabled bool
		metricsAddr    string
		pprofEnabled   bool

		// OAuth options
		enableOAuth      bool
		disableStreaming bool
		downstreamOAuth  bool
		tlsCertFile      string
		tlsKeyFile       string
		oauth            oauthFlags
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the MCP Kubernetes server",
		Long: `Start the MCP Kubernetes server to provide tools for interacting
with Kubernetes clusters via the Model Context Protocol.

Supports multiple transport types:
  - stdio: Standard input/output (default)
  - sse: Server-Sent Events over HTTP
  - streamable-http: Streamable HTTP transport

Authentication modes:
  - Kubeconfig (default): Uses standard kubeconfig file authentication
  - In-cluster: Uses service account token when running inside a Kubernetes pod
  - OAuth (optional): Enable OAuth 2.1 authentication for HTTP transports

HTTP authentication:
  The sse and streamable-http transports refuse to start without authentication.
  streamable-http authenticates with OAuth (--enable-oauth) or a static bearer
  token; sse with the static bearer token. The token (at least 32 characters) is
  read from the MCP_KUBERNETES_AUTH_TOKEN environment variable and every request
  to the MCP endpoints must carry it as "Authorization: Bearer <token>".

Downstream OAuth (--downstream-oauth):
  When enabled with --enable-oauth and --in-cluster, the server will use each user's
  OAuth access token to authenticate with the Kubernetes API instead of the service
  account token. This ensures users only have their configured RBAC permissions.
  Requires the Kubernetes cluster to be configured for OIDC authentication.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if disabled, _ := cmd.Flags().GetBool("disable-production-mode"); disabled {
				return fmt.Errorf("--disable-production-mode is no longer supported: remove it; loopback redirect URIs need no setting and non-loopback HTTP redirect URIs are refused")
			}
			// Load TLS paths from environment if not provided via flags
			loadEnvIfEmpty(&tlsCertFile, "TLS_CERT_FILE")
			loadEnvIfEmpty(&tlsKeyFile, "TLS_KEY_FILE")

			// Request size limit from the environment if the flag was not set
			if v := os.Getenv("MAX_REQUEST_SIZE"); v != "" && !cmd.Flags().Changed("max-request-size") {
				n, err := strconv.ParseInt(v, 10, 64)
				if err != nil {
					return fmt.Errorf("MAX_REQUEST_SIZE must be a number of bytes: %w", err)
				}
				maxRequestSize = n
			}

			// Settings without an OAUTH_* variable keep their own environment variables.
			if !cmd.Flags().Changed("cimd-allow-private-ips") {
				loadBoolEnv(&oauth.cimdAllowPrivateIPs, "CIMD_ALLOW_PRIVATE_IPS")
			}
			if !cmd.Flags().Changed("sso-allow-private-ips") {
				loadBoolEnv(&oauth.ssoAllowPrivateIPs, "SSO_ALLOW_PRIVATE_IPS")
			}

			// Security warning: CLI password flags may be visible in process listings
			if cmd.Flags().Changed("valkey-password") {
				slog.Warn("valkey password provided via CLI flag",
					"warning", "password may be visible in process listings (ps aux)",
					"recommendation", "use the OAUTH_VALKEY_PASSWORD environment variable instead")
			}

			var oauthSettings oauthconfig.Settings
			if enableOAuth && transport == transportStreamableHTTP {
				logDeprecatedPrivateIPSettings(slog.Default(), &oauth)
				var err error
				if oauthSettings, err = loadOAuthSettings(&oauth, cmd.Flags().Changed, slog.Default()); err != nil {
					return fmt.Errorf("OAuth configuration: %w", err)
				}
			}

			config := ServeConfig{
				Transport:          transport,
				HTTPAddr:           httpAddr,
				SSEEndpoint:        sseEndpoint,
				MessageEndpoint:    messageEndpoint,
				HTTPEndpoint:       httpEndpoint,
				MaxRequestSize:     maxRequestSize,
				NonDestructiveMode: nonDestructiveMode,
				DryRun:             dryRun,
				QPSLimit:           qpsLimit,
				BurstLimit:         burstLimit,
				DebugMode:          debugMode,
				InCluster:          inCluster,
				DiscoveryCache: DiscoveryCacheServeConfig{
					Enabled: discoveryCacheEnabled,
					TTL:     discoveryCacheTTL,
				},
				AuthToken: os.Getenv(authTokenEnv),
				OAuth: OAuthServeConfig{
					Enabled:          enableOAuth,
					DisableStreaming: disableStreaming,
					TLSCertFile:      tlsCertFile,
					TLSKeyFile:       tlsKeyFile,
					Settings:         oauthSettings,
				},
				DownstreamOAuth: downstreamOAuth,
				Metrics: MetricsServeConfig{
					Enabled: metricsEnabled,
					Addr:    metricsAddr,
					Pprof:   pprofEnabled,
				},
			}
			if discoveryCacheEnabled && discoveryCacheTTL <= 0 {
				return fmt.Errorf("--discovery-cache-ttl must be positive, got %s; use --discovery-cache-enabled=false to read discovery on every resolution", discoveryCacheTTL)
			}
			return runServe(config)
		},
	}

	// Add flags for configuring the server
	cmd.Flags().BoolVar(&nonDestructiveMode, "non-destructive", true, "Enable non-destructive mode (default: true)")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Enable dry run mode (default: false)")
	cmd.Flags().Float32Var(&qpsLimit, "qps-limit", 20.0, "QPS limit for Kubernetes API calls (default: 20.0)")
	cmd.Flags().IntVar(&burstLimit, "burst-limit", 30, "Burst limit for Kubernetes API calls (default: 30)")
	cmd.Flags().BoolVar(&debugMode, "debug", false, "Enable debug logging (default: false)")
	cmd.Flags().BoolVar(&inCluster, "in-cluster", false, "Use in-cluster authentication (service account token) instead of kubeconfig (default: false)")
	cmd.Flags().BoolVar(&discoveryCacheEnabled, "discovery-cache-enabled", true, "Share API discovery documents per API server between requests; false reads them from the API server on every resource type resolution (default: true)")
	cmd.Flags().DurationVar(&discoveryCacheTTL, "discovery-cache-ttl", k8s.DefaultDiscoveryCacheTTL, "How long cached API discovery documents are used before they are read again (default: 5m)")

	// Transport flags
	cmd.Flags().StringVar(&transport, "transport", transportStdio, "Transport type: stdio, sse, or streamable-http")
	cmd.Flags().StringVar(&httpAddr, "http-addr", ":8080", "HTTP server address (for sse and streamable-http transports)")
	cmd.Flags().StringVar(&sseEndpoint, "sse-endpoint", "/sse", "SSE endpoint path (for sse transport)")
	cmd.Flags().StringVar(&messageEndpoint, "message-endpoint", "/message", "Message endpoint path (for sse transport)")
	cmd.Flags().StringVar(&httpEndpoint, "http-endpoint", "/mcp", "HTTP endpoint path (for streamable-http transport)")
	cmd.Flags().Int64Var(&maxRequestSize, "max-request-size", middleware.DefaultMaxRequestSize, "Maximum request body size in bytes for the HTTP transports; larger requests get 413 (can also be set via MAX_REQUEST_SIZE env var)")

	// Metrics server flags
	cmd.Flags().BoolVar(&metricsEnabled, "metrics-enabled", true, "Enable dedicated metrics server (default: true)")
	cmd.Flags().StringVar(&metricsAddr, "metrics-addr", ":9090", "Metrics server address (default: :9090)")
	cmd.Flags().BoolVar(&pprofEnabled, "pprof-enabled", false, "Serve net/http/pprof profiles under /debug/pprof/ on the metrics server (default: false)")

	// OAuth flags
	cmd.Flags().BoolVar(&enableOAuth, "enable-oauth", false, "Enable OAuth 2.1 authentication (for HTTP transports)")
	cmd.Flags().StringVar(&oauth.baseURL, "oauth-base-url", "", "OAuth base URL (e.g., https://mcp.example.com)")
	cmd.Flags().StringVar(&oauth.provider, "oauth-provider", OAuthProviderDex, fmt.Sprintf("OAuth provider: %s or %s (default: %s)", OAuthProviderDex, OAuthProviderGoogle, OAuthProviderDex))
	cmd.Flags().StringVar(&oauth.googleClientID, "google-client-id", "", "Google OAuth Client ID (can also be set via GOOGLE_CLIENT_ID env var)")
	cmd.Flags().StringVar(&oauth.googleClientSecret, "google-client-secret", "", "Google OAuth Client Secret (can also be set via GOOGLE_CLIENT_SECRET env var)")
	cmd.Flags().StringVar(&oauth.dexIssuerURL, "dex-issuer-url", "", "Dex OIDC issuer URL (can also be set via DEX_ISSUER_URL env var)")
	cmd.Flags().StringVar(&oauth.dexClientID, "dex-client-id", "", "Dex OAuth Client ID (can also be set via DEX_CLIENT_ID env var)")
	cmd.Flags().StringVar(&oauth.dexClientSecret, "dex-client-secret", "", "Dex OAuth Client Secret (can also be set via DEX_CLIENT_SECRET env var)")
	cmd.Flags().StringVar(&oauth.dexConnectorID, "dex-connector-id", "", "Dex connector ID to bypass connector selection (optional, can also be set via DEX_CONNECTOR_ID env var)")
	cmd.Flags().StringVar(&oauth.dexCAFile, "dex-ca-file", "", "Path to CA certificate file for Dex TLS verification. Applies to the Dex provider client and, passed explicitly to mcp-oauth, to the SSO forwarded-ID-token JWKS validation when --sso-allow-private-ips is set. (optional, can also be set via DEX_CA_FILE env var)")
	cmd.Flags().StringVar(&oauth.dexKubernetesAuthenticatorClientID, "dex-k8s-authenticator-client-id", "", "Dex client ID for Kubernetes API authentication (enables cross-client audience, can also be set via DEX_K8S_AUTHENTICATOR_CLIENT_ID env var)")
	cmd.Flags().BoolVar(&disableStreaming, "disable-streaming", false, "Disable streaming for streamable-http transport")
	cmd.Flags().StringVar(&oauth.initialAccessToken, "initial-access-token", "", "OAuth initial access token authorizing client registration (or OAUTH_INITIAL_ACCESS_TOKEN)")
	cmd.Flags().StringVar(&oauth.registrationToken, "registration-token", "", "Deprecated: use --initial-access-token or OAUTH_INITIAL_ACCESS_TOKEN")
	cmd.Flags().BoolVar(&oauth.allowPublicRegistration, "allow-public-registration", false, "Allow unauthenticated OAuth client registration (NOT RECOMMENDED for production)")
	cmd.Flags().Bool("allow-insecure-auth-without-state", false, "No effect")
	_ = cmd.Flags().MarkDeprecated("allow-insecure-auth-without-state", "it has no effect: clients may omit state and PKCE S256 is always required; remove it")
	cmd.Flags().Bool(flagAllowPrivateOAuthURLs, false, "Deprecated: has no effect")
	_ = cmd.Flags().MarkDeprecated(flagAllowPrivateOAuthURLs, allowPrivateOAuthURLsDeprecation)
	cmd.Flags().IntVar(&oauth.maxClientsPerIP, "max-clients-per-ip", 10, "Maximum number of OAuth clients that can be registered per IP address")
	cmd.Flags().StringVar(&oauth.encryptionKey, "oauth-encryption-key", "", "AES-256 encryption key for token encryption (32 bytes, can also be set via OAUTH_ENCRYPTION_KEY env var)")
	cmd.Flags().BoolVar(&downstreamOAuth, "downstream-oauth", false, "Use OAuth access tokens for downstream Kubernetes API authentication (requires --enable-oauth and --in-cluster)")

	// TLS flags for HTTPS support
	cmd.Flags().StringVar(&tlsCertFile, "tls-cert-file", "", "Path to TLS certificate file (PEM format). If provided with --tls-key-file, enables HTTPS")
	cmd.Flags().StringVar(&tlsKeyFile, "tls-key-file", "", "Path to TLS private key file (PEM format). If provided with --tls-cert-file, enables HTTPS")

	// OAuth storage flags
	cmd.Flags().StringVar(&oauth.storageType, "oauth-storage-type", "memory", "OAuth token storage type: memory or valkey (can also be set via OAUTH_STORAGE_TYPE env var)")
	cmd.Flags().StringVar(&oauth.valkeyURL, "valkey-url", "", "Valkey server address (e.g., valkey.namespace.svc:6379, can also be set via VALKEY_URL env var)")
	cmd.Flags().StringVar(&oauth.valkeyUsername, "valkey-username", "", "Valkey ACL username; empty authenticates as default (can also be set via VALKEY_USERNAME env var)")
	cmd.Flags().StringVar(&oauth.valkeyPassword, "valkey-password", "", "Valkey authentication password (can also be set via VALKEY_PASSWORD env var)")
	cmd.Flags().BoolVar(&oauth.valkeyTLS, "valkey-tls", false, "Enable TLS for Valkey connections (can also be set via VALKEY_TLS_ENABLED env var)")
	cmd.Flags().StringVar(&oauth.valkeyKeyPrefix, "valkey-key-prefix", "mcp:", "Prefix for all Valkey keys (can also be set via VALKEY_KEY_PREFIX env var)")
	cmd.Flags().IntVar(&oauth.valkeyDB, "valkey-db", 0, "Valkey database number (can also be set via VALKEY_DB env var)")

	// Redirect URI security flags (all default to secure values)
	// Use --disable-* flags to explicitly opt-out of security features
	cmd.Flags().Bool("disable-production-mode", false, "Reject the removed HTTP redirect URI bypass")
	_ = cmd.Flags().MarkDeprecated("disable-production-mode", "remove it: loopback redirect URIs need no setting and non-loopback HTTP redirect URIs are refused; this flag will be removed in v1.15.0 (2027-02-17)")
	cmd.Flags().Bool("allow-localhost-redirect-uris", false, "No effect")
	_ = cmd.Flags().MarkDeprecated("allow-localhost-redirect-uris", "it has no effect: loopback redirect URIs are always allowed on any port (RFC 8252 §7.3); remove it before v1.15.0 (2027-02-17)")
	cmd.Flags().BoolVar(&oauth.allowPrivateIPRedirectURIs, "allow-private-ip-redirect-uris", false, "Deprecated: list the hosts in --private-ip-redirect-uri-hosts instead. Allow browser redirects to private IP addresses (10.x, 172.16.x, 192.168.x) on every host")
	cmd.Flags().StringSliceVar(&oauth.privateIPRedirectURIHosts, "private-ip-redirect-uri-hosts", nil, "Exact HTTPS redirect hosts permitted to resolve to private addresses")
	cmd.Flags().BoolVar(&oauth.allowLinkLocalRedirectURIs, "allow-link-local-redirect-uris", false, "Allow browser redirects to link-local addresses (169.254.x.x)")
	cmd.Flags().BoolVar(&oauth.disableDNSValidation, "disable-dns-validation", false, "Disable DNS validation of redirect URI hostnames. WARNING: Allows DNS rebinding attacks")
	cmd.Flags().BoolVar(&oauth.disableDNSValidationStrict, "disable-dns-validation-strict", false, "Disable fail-closed DNS validation (allow registration on DNS failures). WARNING: Validation bypass risk")
	cmd.Flags().BoolVar(&oauth.disableAuthorizationTimeValidation, "disable-authorization-time-validation", false, "Disable redirect URI validation at authorization time. WARNING: Allows TOCTOU attacks")

	// Trusted scheme registration for Cursor/VSCode compatibility
	cmd.Flags().StringSliceVar(&oauth.trustedPublicRegistrationSchemes, "trusted-public-registration-schemes", nil, "URI schemes allowed for unauthenticated client registration (e.g., cursor,vscode). Best for internal/dev deployments. Must conform to RFC 3986 scheme syntax")
	cmd.Flags().BoolVar(&oauth.disableStrictSchemeMatching, "disable-strict-scheme-matching", false, "Allow mixed redirect URI schemes with trusted scheme registration. WARNING: Reduces security")

	// CIMD (Client ID Metadata Documents) - MCP 2025-11-25
	cmd.Flags().BoolVar(&oauth.enableCIMD, "enable-cimd", true, "Enable Client ID Metadata Documents (CIMD) per MCP 2025-11-25. Allows clients to use HTTPS URLs as client identifiers (can also be set via ENABLE_CIMD env var)")
	cmd.Flags().BoolVar(&oauth.cimdAllowPrivateIPs, "cimd-allow-private-ips", false, "Deprecated: pin the clients in "+cimdPreRegisteredClientMetadataEnv+" instead. Allow CIMD metadata URLs to resolve to private IPs (SSRF risk; can also be set via CIMD_ALLOW_PRIVATE_IPS env var)")
	cmd.Flags().StringSliceVar(&oauth.cimdPrivateIPHosts, "cimd-private-ip-hosts", nil, "Deprecated: pin the clients in "+cimdPreRegisteredClientMetadataEnv+" instead. Exact CIMD hosts permitted to resolve to private addresses")
	cmd.Flags().BoolVar(&oauth.cimdRestrictClientMetadata, "cimd-restrict-client-metadata", false, "Refuse every URL client_id that is not pinned in "+cimdPreRegisteredClientMetadataEnv+", without fetching it (can also be set via CIMD_RESTRICT_CLIENT_METADATA env var)")

	// Trusted audiences for SSO token forwarding from aggregators
	cmd.Flags().StringSliceVar(&oauth.trustedAudiences, "oauth-trusted-audiences", nil, "Client IDs whose tokens are accepted for SSO (e.g., muster-client). Enables token forwarding from trusted aggregators (can also be set via OAUTH_TRUSTED_AUDIENCES env var as comma-separated list)")
	cmd.Flags().BoolVar(&oauth.ssoAllowPrivateIPs, "sso-allow-private-ips", false, "Allow JWKS endpoints (for SSO token validation) to resolve to private IPs. Required when your IdP (e.g., Dex) runs on an internal network. (SSRF risk; internal deployments only, can also be set via SSO_ALLOW_PRIVATE_IPS env var)")

	return cmd
}

func initLogging(ctx context.Context, debug bool) (*slog.Logger, tklogging.Shutdown, error) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	options := []tklogging.Option{tklogging.WithLevel(level)}
	// The toolkit requires exporter configuration for WithStderrMirror;
	// otherwise its primary handler already writes to stderr.
	if os.Getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT") != "" ||
		os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" ||
		os.Getenv("OTEL_LOGS_EXPORTER") != "" {
		options = append(options, tklogging.WithStderrMirror())
	}
	return tklogging.Init(ctx, options...)
}

// runServe contains the main server logic with support for multiple transports
func runServe(config ServeConfig) error {
	logger, logShutdown, err := initLogging(context.Background(), config.DebugMode)
	if err != nil {
		return fmt.Errorf("initialising logger: %w", err)
	}
	defer func() {
		if shutdownErr := logShutdown(context.Background()); shutdownErr != nil {
			if config.Transport != transportStdio {
				slog.Error("log provider shutdown error", "error", shutdownErr)
			}
		}
	}()
	slog.SetDefault(logger)

	if err := validateHTTPAuth(config); err != nil {
		return err
	}
	if err := validateMaxRequestSize(config); err != nil {
		return err
	}

	// Create Kubernetes client configuration with structured logging
	var k8sLogger = logging.NewSlogAdapter(slog.Default())

	if err := loadCAPIModeConfig(&config.CAPIMode); err != nil {
		return fmt.Errorf("failed to load CAPI mode configuration: %w", err)
	}
	discoveryCache, workloadDiscoveryCache := configureDiscoveryCaches(config)

	k8sConfig := &k8s.ClientConfig{
		DiscoveryCache:     discoveryCache,
		NonDestructiveMode: config.NonDestructiveMode,
		DryRun:             config.DryRun,
		QPSLimit:           config.QPSLimit,
		BurstLimit:         config.BurstLimit,
		Timeout:            30 * time.Second,
		DebugMode:          config.DebugMode,
		InCluster:          config.InCluster,
		Logger:             k8sLogger,
	}

	// Create Kubernetes client
	k8sClient, err := k8s.NewClient(k8sConfig)
	if err != nil {
		return fmt.Errorf("failed to create Kubernetes client: %w", err)
	}

	// Validate downstream OAuth configuration
	if config.DownstreamOAuth {
		if !config.OAuth.Enabled {
			return fmt.Errorf("--downstream-oauth requires --enable-oauth to be set")
		}
		if !config.InCluster {
			return fmt.Errorf("--downstream-oauth requires --in-cluster mode (must be running inside a Kubernetes cluster)")
		}
	}

	// Setup graceful shutdown - listen for both SIGINT and SIGTERM
	shutdownCtx, cancel := signal.NotifyContext(context.Background(),
		os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Initialize OpenTelemetry instrumentation provider
	instrumentationConfig := instrumentation.DefaultConfig()
	instrumentationConfig.ServiceVersion = rootCmd.Version
	instrumentationProvider, err := instrumentation.NewProvider(shutdownCtx, instrumentationConfig)
	if err != nil {
		return fmt.Errorf("failed to create instrumentation provider: %w", err)
	}
	defer func() {
		if shutdownErr := instrumentationProvider.Shutdown(context.Background()); shutdownErr != nil {
			if config.Transport != transportStdio {
				slog.Error("error during instrumentation shutdown", "error", shutdownErr)
			}
		}
	}()

	if instrumentationProvider.Enabled() {
		slog.Info("opentelemetry instrumentation enabled",
			"metrics_exporter", instrumentationConfig.MetricsExporter,
			"tracing_exporter", instrumentationConfig.TracingExporter)
	}

	// Create server context with kubernetes client and shutdown context
	var serverContextOptions []server.Option
	serverContextOptions = append(serverContextOptions, server.WithK8sClient(k8sClient))
	serverContextOptions = append(serverContextOptions, server.WithInstrumentationProvider(instrumentationProvider))
	serverContextOptions = append(serverContextOptions, server.WithNonDestructiveMode(config.NonDestructiveMode))
	serverContextOptions = append(serverContextOptions, server.WithDryRun(config.DryRun))
	serverContextOptions = append(serverContextOptions, server.WithDiscoveryCache(workloadDiscoveryCache))

	if config.Metrics.Pprof && !config.Metrics.Enabled {
		slog.Warn("--pprof-enabled has no effect: pprof is served on the metrics server, which is disabled")
	}

	// Set in-cluster mode flag
	if config.InCluster {
		serverContextOptions = append(serverContextOptions, server.WithInCluster(true))
	}

	// Create client factory for downstream OAuth if enabled
	if config.DownstreamOAuth {
		if err := applyBearerClientCacheConfig(k8sConfig, config.CAPIMode); err != nil {
			return err
		}
		if instrumentationProvider.Enabled() {
			k8sConfig.CacheMetrics = instrumentationProvider.Metrics().ClientCache(instrumentation.ClientCacheBearer)
		}
		clientFactory, err := k8s.NewBearerTokenClientFactory(k8sConfig)
		if err != nil {
			return fmt.Errorf("failed to create bearer token client factory: %w", err)
		}
		serverContextOptions = append(serverContextOptions, server.WithClientFactory(clientFactory))
		serverContextOptions = append(serverContextOptions, server.WithDownstreamOAuth(true))

		// Strict mode is always enabled - fail closed for security
		// This ensures requests without valid OAuth tokens fail with authentication errors
		// rather than silently falling back to service account (which could be a security risk)
		serverContextOptions = append(serverContextOptions, server.WithDownstreamOAuthStrict(true))

		slog.Info("downstream OAuth enabled: requests without valid tokens will fail",
			"strict_mode", true)
	}

	// Create federation manager if CAPI mode is enabled
	var fedManager federation.ClusterClientManager
	var hybridProvider *federation.HybridOAuthClientProvider // Track for cleanup
	if config.CAPIMode.Enabled {
		// CAPI mode requires downstream OAuth and in-cluster mode
		if !config.DownstreamOAuth {
			return fmt.Errorf("CAPI mode requires downstream OAuth to be enabled (--downstream-oauth)")
		}
		if !config.InCluster {
			return fmt.Errorf("CAPI mode requires in-cluster mode (--in-cluster)")
		}

		// Create OAuth client provider (used for user-scoped operations in all modes)
		oauthProvider, err := federation.NewOAuthClientProviderFromInCluster()
		if err != nil {
			return fmt.Errorf("failed to create OAuth client provider: %w", err)
		}

		// Set the token extractor to use the OAuth token from context
		oauthProvider.SetTokenExtractor(oauth.GetIDTokenFromContext)

		// Set metrics recorder if instrumentation is enabled
		if instrumentationProvider.Enabled() {
			oauthProvider.SetMetrics(instrumentationProvider.Metrics())
		}

		// Determine the client provider and manager options based on privileged
		// access configuration. When privileged access is enabled (default), a
		// HybridOAuthClientProvider wraps the user provider with ServiceAccount
		// credentials. When disabled, the plain OAuth provider is used directly
		// and the Manager runs in CredentialModeUser.
		var clientProvider federation.ClientProvider

		// Default: privileged access is enabled unless explicitly disabled
		privilegedAccessEnabled := config.CAPIMode.PrivilegedAccess.Enabled == nil || *config.CAPIMode.PrivilegedAccess.Enabled

		if privilegedAccessEnabled {
			// Create HybridOAuthClientProvider for split-credential model
			// This wraps the OAuth provider with ServiceAccount-based secret access
			hybridConfig := &federation.HybridOAuthClientProviderConfig{
				UserProvider:            oauthProvider,
				StrictPrivilegedAccess:  config.CAPIMode.PrivilegedAccess.Strict,
				PrivilegedCAPIDiscovery: config.CAPIMode.PrivilegedAccess.PrivilegedCAPIDiscovery,
				RateLimitPerSecond:      config.CAPIMode.PrivilegedAccess.RateLimitPerSecond,
				RateLimitBurst:          config.CAPIMode.PrivilegedAccess.RateLimitBurst,
			}

			hybridProvider, err = federation.NewHybridOAuthClientProvider(hybridConfig)
			if err != nil {
				return fmt.Errorf("failed to create hybrid OAuth client provider: %w", err)
			}

			// Set privileged access metrics if instrumentation is enabled
			if instrumentationProvider.Enabled() {
				hybridProvider.SetPrivilegedAccessMetrics(instrumentationProvider.Metrics())
			}

			clientProvider = hybridProvider

			// Log the privileged access configuration (using provider's actual values after defaults applied)
			slog.Info("privileged access enabled (split-credential model)",
				"strict_mode", hybridProvider.IsStrictMode(),
				"privileged_capi_discovery", hybridProvider.PrivilegedCAPIDiscovery(),
				"rate_limit_per_second", hybridProvider.RateLimitPerSecond(),
				"rate_limit_burst", hybridProvider.RateLimitBurst())
		} else {
			// No privileged access: user's own RBAC for all operations.
			// Log at Warn because this significantly changes the security posture:
			// users need direct RBAC for CAPI clusters and kubeconfig secrets.
			clientProvider = oauthProvider

			slog.Warn("privileged access disabled (CredentialModeUser) - users need RBAC for CAPI discovery and secret access",
				"description", "all CAPI discovery and secret access use user RBAC; ensure users have appropriate ClusterRoleBindings")
		}

		// Build federation manager options
		var managerOpts []federation.ManagerOption

		// Configure workload cluster authentication mode
		wcAuthMode := config.CAPIMode.WorkloadClusterAuth.Mode
		if wcAuthMode == "" {
			wcAuthMode = string(federation.WorkloadClusterAuthModeImpersonation) // default
		}

		switch wcAuthMode {
		case string(federation.WorkloadClusterAuthModeImpersonation):
			managerOpts = append(managerOpts, federation.WithWorkloadClusterAuthMode(federation.WorkloadClusterAuthModeImpersonation))
			slog.Info("Workload cluster auth mode: impersonation",
				"description", "using admin credentials with user impersonation headers")

		case string(federation.WorkloadClusterAuthModeSSOPassthrough):
			// SSO passthrough requires OAuth downstream to be enabled
			// because the TokenExtractor needs the user's OAuth token from context
			if !config.DownstreamOAuth {
				return fmt.Errorf("SSO passthrough mode (WC_AUTH_MODE=sso-passthrough) requires downstream OAuth to be enabled (--downstream-oauth). " +
					"The SSO token must be available in the request context for forwarding to workload clusters")
			}
			managerOpts = append(managerOpts, federation.WithWorkloadClusterAuthMode(federation.WorkloadClusterAuthModeSSOPassthrough))

			// Configure SSO passthrough
			ssoConfig := federation.DefaultSSOPassthroughConfig()
			ssoConfig.TokenExtractor = oauth.GetIDTokenFromContext

			// Use custom CA ConfigMap suffix if configured
			if config.CAPIMode.WorkloadClusterAuth.CAConfigMapSuffix != "" {
				ssoConfig.CAConfigMapSuffix = config.CAPIMode.WorkloadClusterAuth.CAConfigMapSuffix
			}

			managerOpts = append(managerOpts, federation.WithSSOPassthroughConfig(ssoConfig))

			// Log configuration including security-relevant options
			slog.Info("Workload cluster auth mode: sso-passthrough",
				"description", "forwarding user SSO token directly to WC API servers",
				"ca_configmap_suffix", ssoConfig.CAConfigMapSuffix,
				"disable_caching", config.CAPIMode.WorkloadClusterAuth.DisableCaching)

			if config.CAPIMode.WorkloadClusterAuth.DisableCaching {
				slog.Info("SSO passthrough caching disabled",
					"description", "each request creates a fresh client with current SSO token",
					"security_benefit", "tokens never cached, immediate revocation effect")
			}

		default:
			return fmt.Errorf("invalid workload cluster auth mode: %s (supported: impersonation, sso-passthrough)", wcAuthMode)
		}

		// Configure cache (skip if SSO passthrough with caching disabled)
		ssoPassthroughNoCaching := wcAuthMode == string(federation.WorkloadClusterAuthModeSSOPassthrough) &&
			config.CAPIMode.WorkloadClusterAuth.DisableCaching

		if ssoPassthroughNoCaching {
			// Security: In SSO passthrough mode with caching disabled,
			// each request creates a fresh client with the current SSO token.
			// This ensures token revocation takes effect immediately.
			slog.Debug("Client caching disabled for SSO passthrough mode")
		} else if config.CAPIMode.CacheTTL != "" {
			ttl, err := time.ParseDuration(config.CAPIMode.CacheTTL)
			if err != nil {
				return fmt.Errorf("invalid cache TTL: %w", err)
			}

			// Determine OAuth token lifetime for validation
			// Use configured value if available, otherwise use default
			tokenLifetime := defaultOAuthTokenLifetime
			if config.CAPIMode.OAuthTokenLifetime != "" {
				if parsed, err := time.ParseDuration(config.CAPIMode.OAuthTokenLifetime); err == nil {
					tokenLifetime = parsed
				} else {
					slog.Warn("invalid OAUTH_TOKEN_LIFETIME, using default",
						"value", config.CAPIMode.OAuthTokenLifetime,
						"default", defaultOAuthTokenLifetime,
						"error", err)
				}
			}

			// Security warning: Cache TTL exceeding OAuth token lifetime
			// could lead to using expired tokens for cached clients.
			if ttl > tokenLifetime {
				// Provide more specific guidance for SSO passthrough mode
				if wcAuthMode == string(federation.WorkloadClusterAuthModeSSOPassthrough) {
					slog.Warn("SECURITY: cache TTL exceeds OAuth token lifetime in SSO passthrough mode",
						"cache_ttl", ttl,
						"token_lifetime", tokenLifetime,
						"risk", "expired tokens may be used for cached clients until cache eviction",
						"recommendation", "set CLIENT_CACHE_TTL <= token_lifetime, or enable WC_DISABLE_CACHING=true for high-security deployments")
				} else {
					slog.Warn("cache TTL exceeds OAuth token lifetime",
						"cache_ttl", ttl,
						"token_lifetime", tokenLifetime,
						"recommendation", "set CLIENT_CACHE_TTL <= token_lifetime or configure longer token lifetimes in your OAuth provider")
				}
			}

			cacheConfig := federation.CacheConfig{
				TTL:        ttl,
				MaxEntries: config.CAPIMode.CacheMaxEntries,
			}
			if config.CAPIMode.CacheCleanupInterval != "" {
				interval, err := time.ParseDuration(config.CAPIMode.CacheCleanupInterval)
				if err != nil {
					return fmt.Errorf("invalid cache cleanup interval: %w", err)
				}
				cacheConfig.CleanupInterval = interval
			}
			managerOpts = append(managerOpts, federation.WithManagerCacheConfig(cacheConfig))
		}

		// Configure connectivity
		if config.CAPIMode.ConnectivityTimeout != "" {
			connectivityConfig := federation.DefaultConnectivityConfig()
			if timeout, ok := parseDurationEnv(config.CAPIMode.ConnectivityTimeout, "CONNECTIVITY_TIMEOUT"); ok {
				connectivityConfig.ConnectionTimeout = timeout
			}
			if config.CAPIMode.ConnectivityRetryAttempts > 0 {
				connectivityConfig.RetryAttempts = config.CAPIMode.ConnectivityRetryAttempts
			}
			if backoff, ok := parseDurationEnv(config.CAPIMode.ConnectivityRetryBackoff, "CONNECTIVITY_RETRY_BACKOFF"); ok {
				connectivityConfig.RetryBackoff = backoff
			}
			if reqTimeout, ok := parseDurationEnv(config.CAPIMode.ConnectivityRequestTimeout, "CONNECTIVITY_REQUEST_TIMEOUT"); ok {
				connectivityConfig.RequestTimeout = reqTimeout
			}
			if config.CAPIMode.ConnectivityQPS > 0 {
				connectivityConfig.QPS = config.CAPIMode.ConnectivityQPS
			}
			if config.CAPIMode.ConnectivityBurst > 0 {
				connectivityConfig.Burst = config.CAPIMode.ConnectivityBurst
			}
			managerOpts = append(managerOpts, federation.WithConnectivityConfig(connectivityConfig))
		}

		// Add instrumentation metrics if enabled
		if instrumentationProvider.Enabled() {
			managerOpts = append(managerOpts, federation.WithManagerCacheMetrics(instrumentationProvider.Metrics()))
			managerOpts = append(managerOpts, federation.WithAuthMetrics(instrumentationProvider.Metrics()))
		}

		// When privileged access is enabled, pass WithPrivilegedAccess to the
		// Manager. This enables the split-credential model (ServiceAccount for
		// secrets + CAPI discovery, user OAuth for workload cluster operations).
		// Without it, the Manager uses CredentialModeUser where users need their
		// own RBAC for everything.
		if privilegedAccessEnabled {
			managerOpts = append(managerOpts, federation.WithPrivilegedAccess(hybridProvider))
			if instrumentationProvider.Enabled() {
				managerOpts = append(managerOpts, federation.WithPrivilegedAccessMetrics(instrumentationProvider.Metrics()))
			}
		}

		// Configure group mapping for impersonation mode
		if len(config.CAPIMode.WorkloadClusterAuth.GroupMappings) > 0 {
			groupMapper, err := federation.NewGroupMapper(
				config.CAPIMode.WorkloadClusterAuth.GroupMappings, slog.Default())
			if err != nil {
				return fmt.Errorf("failed to create group mapper: %w", err)
			}
			managerOpts = append(managerOpts, federation.WithGroupMapper(groupMapper))
			slog.Info("Group mapping enabled for workload cluster impersonation",
				"mapping_count", groupMapper.MappingCount())
		}

		// Create federation manager
		fedManager, err = federation.NewManager(clientProvider, managerOpts...)
		if err != nil {
			return fmt.Errorf("failed to create federation manager: %w", err)
		}

		serverContextOptions = append(serverContextOptions, server.WithFederationManager(fedManager))

		slog.Info("CAPI federation mode enabled: multi-cluster operations available")
	}

	serverContext, err := server.NewServerContext(shutdownCtx, serverContextOptions...)
	if err != nil {
		return fmt.Errorf("failed to create server context: %w", err)
	}
	defer func() {
		if err := serverContext.Shutdown(); err != nil {
			// Only log shutdown errors for non-stdio transports to avoid output interference
			if config.Transport != transportStdio {
				slog.Error("error during server context shutdown", "error", err)
			}
		}
		// Close federation manager if it was created
		if fedManager != nil {
			if err := fedManager.Close(); err != nil {
				if config.Transport != transportStdio {
					slog.Error("error during federation manager shutdown", "error", err)
				}
			}
		}
		// Close hybrid provider (stops background goroutine)
		if hybridProvider != nil {
			hybridProvider.Close()
		}
	}()

	// Create MCP server
	hooks := &mcpserver.Hooks{}
	hooks.AddAfterInitialize(func(ctx context.Context, id any, msg *mcp.InitializeRequest, result *mcp.InitializeResult) {
		slog.Info("session initialized",
			"client_name", msg.Params.ClientInfo.Name,
			"client_version", msg.Params.ClientInfo.Version,
			"protocol_version", msg.Params.ProtocolVersion,
		)
	})

	mcpSrv := mcpserver.NewMCPServer(serviceName, rootCmd.Version, append(instrumentation.MCPServerOptions(),
		mcpserver.WithToolCapabilities(true),
		brandmcpgo.WithIcon(kubernetesLogo),
		mcpserver.WithHooks(hooks),
		mcpserver.WithInputSchemaValidation(),
		mcpserver.WithStrictInputSchemaDefault(),
		mcpserver.WithToolFilter(tools.HideDeprecatedAliasesFilter),
		policymcpgo.New(toolpolicy.Options{
			Timeout:        30 * time.Second,
			MaxResultBytes: 128 << 10,
			Logger:         logger,
		}),
	)...)

	// Register all tool categories
	if err := resource.RegisterResourceTools(mcpSrv, serverContext); err != nil {
		return fmt.Errorf("failed to register resource tools: %w", err)
	}

	if err := pod.RegisterPodTools(mcpSrv, serverContext); err != nil {
		return fmt.Errorf("failed to register pod tools: %w", err)
	}

	if err := contexttools.RegisterContextTools(mcpSrv, serverContext); err != nil {
		return fmt.Errorf("failed to register context tools: %w", err)
	}

	if err := cluster.RegisterClusterTools(mcpSrv, serverContext); err != nil {
		return fmt.Errorf("failed to register cluster tools: %w", err)
	}

	// Register CAPI discovery tools (only registers when federation is enabled)
	if err := capi.RegisterCAPITools(mcpSrv, serverContext); err != nil {
		return fmt.Errorf("failed to register CAPI tools: %w", err)
	}

	// Start the appropriate server based on transport type
	switch config.Transport {
	case transportStdio:
		// Don't print startup message for stdio mode as it interferes with MCP communication
		return runStdioServer(mcpSrv)
	case transportSSE:
		slog.Info("starting MCP Kubernetes server", "transport", config.Transport)
		return runSSEServer(mcpSrv, config.HTTPAddr, config.SSEEndpoint, config.MessageEndpoint, config.AuthToken, config.MaxRequestSize, shutdownCtx, config.DebugMode, instrumentationProvider, config.Metrics)
	case transportStreamableHTTP:
		slog.Info("starting MCP Kubernetes server", "transport", config.Transport)
		if config.OAuth.Enabled {
			settings := config.OAuth.Settings
			if settings.Server == nil {
				return fmt.Errorf("OAuth is enabled but its settings were not loaded (set OAUTH_ISSUER and the provider's OAUTH_* variables)")
			}

			if err := validateTLSFiles(config.OAuth.TLSCertFile, config.OAuth.TLSKeyFile); err != nil {
				return err
			}

			if settings.Dex != nil && settings.Dex.AudienceResolver != nil && !config.DownstreamOAuth {
				slog.Warn("Dex cross-client audiences are configured but downstream OAuth is disabled; the audience tokens will be requested but not used for Kubernetes API authentication",
					"hint", "enable --downstream-oauth to use OAuth tokens for Kubernetes API authentication")
			}
			if len(settings.Server.TrustedAudiences) > 0 {
				slog.Warn("SSO token forwarding enabled: tokens from trusted upstream clients will be accepted",
					"trusted_audiences", settings.Server.TrustedAudiences,
					"security_note", "ensure only trusted services are listed")
			}
			if settings.Encryptor == nil {
				slog.Warn("OAuth encryption key not set - tokens will be stored unencrypted in memory")
			}
			if warning := memoryStorageWarning(settings); warning != "" {
				slog.Warn(warning,
					"recommendation", "configure Valkey storage (OAUTH_STORAGE_BACKEND=valkey) for production, see docs/oauth.md")
			}
			if settings.Server.AllowPublicClientRegistration {
				slog.Warn("public client registration is enabled - this allows unlimited client registration and may lead to DoS",
					"recommendation", "set OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION=false and use OAUTH_INITIAL_ACCESS_TOKEN")
			}
			if config.DebugMode {
				slog.Warn("debug logging is enabled - this may log sensitive information",
					"recommendation", "disable debug mode in production")
			}

			return runOAuthHTTPServer(mcpSrv, config.HTTPAddr, shutdownCtx, server.OAuthConfig{
				ServiceVersion:          rootCmd.Version,
				Settings:                settings,
				DisableStreaming:        config.OAuth.DisableStreaming,
				DebugMode:               config.DebugMode,
				MaxRequestSize:          config.MaxRequestSize,
				EnableHSTS:              os.Getenv("ENABLE_HSTS") == envValueTrue,
				AllowedOrigins:          os.Getenv("ALLOWED_ORIGINS"),
				TLSCertFile:             config.OAuth.TLSCertFile,
				TLSKeyFile:              config.OAuth.TLSKeyFile,
				InstrumentationProvider: instrumentationProvider,
			}, serverContext, config.Metrics)
		}
		return runStreamableHTTPServer(mcpSrv, config.HTTPAddr, config.HTTPEndpoint, config.AuthToken, config.MaxRequestSize, shutdownCtx, config.DebugMode, instrumentationProvider, serverContext, config.Metrics)
	default:
		return fmt.Errorf("unsupported transport type: %s (supported: stdio, sse, streamable-http)", config.Transport)
	}
}

// loadCAPIModeConfig loads CAPI mode configuration from environment variables.
// This matches the environment variables set by the Helm chart deployment.yaml.
//
// Returns an error for security-critical configuration that must not be silently
// ignored (e.g., malformed WC_GROUP_MAPPINGS). Non-critical values are logged
// as warnings and use defaults.
func loadCAPIModeConfig(config *CAPIModeConfig) error {
	// Check if CAPI mode is enabled
	if os.Getenv("CAPI_MODE_ENABLED") == envValueTrue {
		config.Enabled = true
	}

	// Workload cluster authentication mode
	if mode := os.Getenv("WC_AUTH_MODE"); mode != "" {
		config.WorkloadClusterAuth.Mode = mode
	}
	if suffix := os.Getenv("WC_CA_CONFIGMAP_SUFFIX"); suffix != "" {
		config.WorkloadClusterAuth.CAConfigMapSuffix = suffix
	}
	if os.Getenv("WC_DISABLE_CACHING") == envValueTrue {
		config.WorkloadClusterAuth.DisableCaching = true
	}
	// Group mappings for impersonation mode (JSON format).
	// This is a security-critical setting: if an operator sets it, malformed JSON
	// must fail startup rather than silently starting without mappings (fail-closed).
	if mappingsJSON := os.Getenv("WC_GROUP_MAPPINGS"); mappingsJSON != "" {
		mappings, err := federation.ParseGroupMappingsJSON(mappingsJSON)
		if err != nil {
			return fmt.Errorf("invalid WC_GROUP_MAPPINGS: %w (the server refuses to start "+
				"with a malformed group mapping to prevent silent misconfiguration)", err)
		}
		if len(mappings) > 0 {
			config.WorkloadClusterAuth.GroupMappings = mappings
			slog.Info("Group mappings loaded from WC_GROUP_MAPPINGS", //nolint:gosec // G706: env var from operator, not end-user input
				"mapping_count", len(mappings),
				"summary", federation.FormatGroupMappingsForLog(mappings))
		}
	}

	// Privileged access configuration (split-credential model)
	if v := os.Getenv("PRIVILEGED_ACCESS_ENABLED"); v != "" {
		val := v == envValueTrue
		config.PrivilegedAccess.Enabled = &val
	}
	// PRIVILEGED_ACCESS_STRICT (new) with PRIVILEGED_SECRET_ACCESS_STRICT (deprecated) fallback
	if os.Getenv("PRIVILEGED_ACCESS_STRICT") == envValueTrue || os.Getenv("PRIVILEGED_SECRET_ACCESS_STRICT") == envValueTrue {
		config.PrivilegedAccess.Strict = true
	}
	// Privileged CAPI discovery (default: true)
	if v := os.Getenv("PRIVILEGED_CAPI_DISCOVERY"); v != "" {
		val := v == envValueTrue
		config.PrivilegedAccess.PrivilegedCAPIDiscovery = &val
	}
	// PRIVILEGED_ACCESS_RATE_PER_SECOND (new) with PRIVILEGED_SECRET_ACCESS_RATE_PER_SECOND (deprecated) fallback
	if f, ok := parseFloat64Env(os.Getenv("PRIVILEGED_ACCESS_RATE_PER_SECOND"), "PRIVILEGED_ACCESS_RATE_PER_SECOND"); ok {
		config.PrivilegedAccess.RateLimitPerSecond = f
	} else if f, ok := parseFloat64Env(os.Getenv("PRIVILEGED_SECRET_ACCESS_RATE_PER_SECOND"), "PRIVILEGED_SECRET_ACCESS_RATE_PER_SECOND"); ok {
		config.PrivilegedAccess.RateLimitPerSecond = f
	}
	// PRIVILEGED_ACCESS_RATE_BURST (new) with PRIVILEGED_SECRET_ACCESS_RATE_BURST (deprecated) fallback
	if n, ok := parseIntEnv(os.Getenv("PRIVILEGED_ACCESS_RATE_BURST"), "PRIVILEGED_ACCESS_RATE_BURST"); ok {
		config.PrivilegedAccess.RateLimitBurst = n
	} else if n, ok := parseIntEnv(os.Getenv("PRIVILEGED_SECRET_ACCESS_RATE_BURST"), "PRIVILEGED_SECRET_ACCESS_RATE_BURST"); ok {
		config.PrivilegedAccess.RateLimitBurst = n
	}

	// Cache configuration - store as strings for later validation
	if ttl := os.Getenv("CLIENT_CACHE_TTL"); ttl != "" {
		config.CacheTTL = ttl
	}
	if n, ok := parseIntEnv(os.Getenv("CLIENT_CACHE_MAX_ENTRIES"), "CLIENT_CACHE_MAX_ENTRIES"); ok {
		config.CacheMaxEntries = n
	}
	if interval := os.Getenv("CLIENT_CACHE_CLEANUP_INTERVAL"); interval != "" {
		config.CacheCleanupInterval = interval
	}

	// OAuth token lifetime for cache TTL validation
	// This helps operators avoid cache TTLs that exceed their token lifetime
	if lifetime := os.Getenv("OAUTH_TOKEN_LIFETIME"); lifetime != "" {
		config.OAuthTokenLifetime = lifetime
	}

	// Connectivity configuration - store as strings for later validation
	if timeout := os.Getenv("CONNECTIVITY_TIMEOUT"); timeout != "" {
		config.ConnectivityTimeout = timeout
	}
	if n, ok := parseIntEnv(os.Getenv("CONNECTIVITY_RETRY_ATTEMPTS"), "CONNECTIVITY_RETRY_ATTEMPTS"); ok {
		config.ConnectivityRetryAttempts = n
	}
	if backoff := os.Getenv("CONNECTIVITY_RETRY_BACKOFF"); backoff != "" {
		config.ConnectivityRetryBackoff = backoff
	}
	if reqTimeout := os.Getenv("CONNECTIVITY_REQUEST_TIMEOUT"); reqTimeout != "" {
		config.ConnectivityRequestTimeout = reqTimeout
	}
	if f, ok := parseFloat32Env(os.Getenv("CONNECTIVITY_QPS"), "CONNECTIVITY_QPS"); ok {
		config.ConnectivityQPS = f
	}
	if n, ok := parseIntEnv(os.Getenv("CONNECTIVITY_BURST"), "CONNECTIVITY_BURST"); ok {
		config.ConnectivityBurst = n
	}

	return nil
}
