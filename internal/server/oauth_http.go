package server

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	oauth "github.com/giantswarm/mcp-oauth"
	"github.com/giantswarm/mcp-oauth/handler"
	oauthinstrumentation "github.com/giantswarm/mcp-oauth/instrumentation"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/security"
	oauthserver "github.com/giantswarm/mcp-oauth/server"
	"github.com/giantswarm/mcp-oauth/storage"
	"github.com/giantswarm/mcp-toolkit/httpx"
	mcpserver "github.com/mark3labs/mcp-go/server"

	"github.com/giantswarm/mcp-kubernetes/internal/instrumentation"
	"github.com/giantswarm/mcp-kubernetes/internal/logging"
	mcpoauth "github.com/giantswarm/mcp-kubernetes/internal/mcp/oauth"
	"github.com/giantswarm/mcp-kubernetes/internal/server/middleware"
)

const (
	// OAuth provider constants
	OAuthProviderDex    = "dex"
	OAuthProviderGoogle = "google"

	// DefaultIPRateLimit is the default rate limit for requests per IP (requests/second).
	// All users of an MCP gateway share its address, so the limit must fit many people.
	DefaultIPRateLimit = 50

	// DefaultIPBurst is the default burst size for IP rate limiting
	DefaultIPBurst = 100

	// DefaultUserRateLimit is the default rate limit for authenticated users (requests/second)
	DefaultUserRateLimit = 100

	// DefaultUserBurst is the default burst size for authenticated user rate limiting
	DefaultUserBurst = 200

	// DefaultMaxClientsPerIP is the default maximum number of clients per IP address
	DefaultMaxClientsPerIP = 10

	// DefaultReadHeaderTimeout is the default timeout for reading request headers
	DefaultReadHeaderTimeout = 10 * time.Second

	// DefaultWriteTimeout is the default timeout for writing responses (increased for long-running MCP operations)
	DefaultWriteTimeout = 120 * time.Second

	// DefaultIdleTimeout is the default idle timeout for keepalive connections
	DefaultIdleTimeout = 120 * time.Second
)

// googleOAuthScopes are the OAuth scopes requested when using the Google
// provider; oauthconfig has no variable for them.
var googleOAuthScopes = []string{
	"https://www.googleapis.com/auth/cloud-platform",
	"https://www.googleapis.com/auth/userinfo.email",
	"https://www.googleapis.com/auth/userinfo.profile",
}

// OAuthConfig holds mcp-kubernetes's OAuth HTTP server configuration.
type OAuthConfig struct {
	// ServiceVersion is the version of mcp-kubernetes for instrumentation
	ServiceVersion string

	// Settings is mcp-oauth's configuration, read from the OAUTH_* variables
	// by mcp-oauth's oauthconfig.
	Settings oauthconfig.Settings

	// DisableStreaming disables streaming for streamable-http transport
	DisableStreaming bool

	// DebugMode enables debug logging
	DebugMode bool

	// MaxRequestSize is the largest request body in bytes the server accepts;
	// a larger one gets 413 Request Entity Too Large.
	MaxRequestSize int64

	// EnableHSTS enables HSTS header (for reverse proxy scenarios)
	EnableHSTS bool

	// AllowedOrigins is a comma-separated list of allowed CORS origins
	AllowedOrigins string

	// TLSCertFile and TLSKeyFile are the PEM certificate and key; with both
	// set the server uses HTTPS.
	TLSCertFile string
	TLSKeyFile  string

	// InstrumentationProvider is the OpenTelemetry instrumentation provider for metrics/tracing
	InstrumentationProvider *instrumentation.Provider
}

// OAuthHTTPServer wraps an MCP server with OAuth 2.1 authentication
type OAuthHTTPServer struct {
	mcpServer               *mcpserver.MCPServer
	oauthServer             *oauth.Server
	oauthCleanup            func(context.Context) error
	oauthHandler            *handler.Handler
	tokenStore              storage.TokenStore
	httpServer              *http.Server
	serverType              string // "streamable-http"
	disableStreaming        bool
	instrumentationProvider *instrumentation.Provider
	healthChecker           *HealthChecker
}

// createOAuthServer creates the OAuth server from mcp-oauth's settings. The
// cleanup shuts it down and closes its storage.
func createOAuthServer(config OAuthConfig) (*oauth.Server, func(context.Context) error, error) {
	logger := slog.Default()
	if config.Settings.Server == nil {
		return nil, nil, fmt.Errorf("OAuth server settings are required")
	}
	settings := withServerDefaults(config.Settings)
	serverConfig := *settings.Server
	if settings.Logger == nil {
		settings.Logger = logger
	}

	// Instrumentation for mcp-oauth internal metrics (CIMD, rate limiting, etc.)
	// Uses Prometheus exporter to expose metrics alongside mcp-kubernetes metrics.
	inst, err := oauthinstrumentation.New(oauthinstrumentation.Config{
		Enabled:         true,
		ServiceName:     "mcp-kubernetes",
		ServiceVersion:  config.ServiceVersion,
		MetricsExporter: "prometheus",
	})
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create instrumentation: %w", err)
	}
	settings.Instrumentation = inst

	maxClientsPerIP := serverConfig.MaxClientsPerIP
	if maxClientsPerIP == 0 {
		maxClientsPerIP = DefaultMaxClientsPerIP
	}
	ipRateLimiter := security.NewRateLimiter(DefaultIPRateLimit, DefaultIPBurst, logger)
	userRateLimiter := security.NewRateLimiter(DefaultUserRateLimit, DefaultUserBurst, logger)
	clientRegRL := security.NewClientRegistrationRateLimiterWithConfig(
		maxClientsPerIP,
		security.DefaultRegistrationWindow,
		security.DefaultMaxRegistrationEntries,
		logger,
	)
	runtime, cleanup, err := oauthconfig.Setup(settings,
		oauth.WithAuditor(security.NewAuditor(logger, true)),
		oauth.WithRateLimiter(ipRateLimiter),
		oauth.WithUserRateLimiter(userRateLimiter),
		oauth.WithClientRegistrationRateLimiter(clientRegRL),
	)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to create OAuth server: %w", err)
	}
	logger.Info("OAuth server created", "issuer", serverConfig.Issuer,
		"storage", storageName(settings), "trustedIssuers", len(settings.TrustedIssuers),
		"accessTokenFormat", cmp.Or(serverConfig.AccessTokenFormat, oauthserver.AccessTokenFormatOpaque),
		"ipRateLimit", DefaultIPRateLimit, "userRateLimit", DefaultUserRateLimit, "maxClientsPerIP", maxClientsPerIP)
	return runtime.Server, cleanup, nil
}

// withServerDefaults returns a copy of settings with what mcp-kubernetes adds
// to mcp-oauth's settings: Client ID Metadata Documents are fetched through
// the Dex CA, the Google provider requests googleOAuthScopes, and Valkey
// indexes family revocations while serving (every release on a key prefix
// writes the marker first, mcp-oauth v1.17.2 or newer).
func withServerDefaults(settings oauthconfig.Settings) oauthconfig.Settings {
	serverConfig := *settings.Server
	if settings.Dex != nil && serverConfig.ClientMetadataRootCAs == nil {
		serverConfig.ClientMetadataRootCAs = settings.Dex.RootCAs
	}
	settings.Server = &serverConfig
	if settings.Google != nil && len(settings.Google.Scopes) == 0 {
		googleConfig := *settings.Google
		googleConfig.Scopes = append([]string(nil), googleOAuthScopes...)
		settings.Google = &googleConfig
	}
	if settings.Valkey != nil {
		valkeyConfig := *settings.Valkey
		valkeyConfig.MigrateFamilyRevocationIndex = true
		settings.Valkey = &valkeyConfig
	}
	return settings
}

func storageName(settings oauthconfig.Settings) string {
	if settings.Valkey != nil {
		return "valkey"
	}
	return "memory"
}

// NewOAuthHTTPServer creates a new OAuth-enabled HTTP server
func NewOAuthHTTPServer(mcpServer *mcpserver.MCPServer, serverType string, config OAuthConfig) (*OAuthHTTPServer, error) {
	oauthServer, cleanup, err := createOAuthServer(config)
	if err != nil {
		return nil, err
	}

	return &OAuthHTTPServer{
		mcpServer:               mcpServer,
		oauthServer:             oauthServer,
		oauthCleanup:            cleanup,
		oauthHandler:            handler.New(oauthServer, oauthServer.Logger),
		tokenStore:              oauthServer.TokenStore(),
		serverType:              serverType,
		disableStreaming:        config.DisableStreaming,
		instrumentationProvider: config.InstrumentationProvider,
	}, nil
}

// setupOAuthRoutes registers OAuth 2.1 endpoints on the mux
func (s *OAuthHTTPServer) setupOAuthRoutes(mux *http.ServeMux) {
	// Protected Resource Metadata endpoints (RFC 9728): the root and the path of the resource identifier
	s.oauthHandler.RegisterProtectedResourceMetadataRoutes(mux, "")

	// Authorization Server Metadata endpoint (RFC 8414)
	mux.HandleFunc("/.well-known/oauth-authorization-server", s.oauthHandler.ServeAuthorizationServerMetadata)

	// Dynamic Client Registration endpoint (RFC 7591)
	mux.HandleFunc("/oauth/register", s.oauthHandler.ServeClientRegistration)

	// OAuth Authorization endpoint
	mux.HandleFunc("/oauth/authorize", s.oauthHandler.ServeAuthorization)

	// OAuth Token endpoint
	mux.HandleFunc("/oauth/token", s.oauthHandler.ServeToken)

	// OAuth Callback endpoint (from provider)
	mux.HandleFunc("/oauth/callback", s.oauthHandler.ServeCallback)

	// Token Revocation endpoint (RFC 7009)
	mux.HandleFunc("/oauth/revoke", s.oauthHandler.ServeTokenRevocation)

	// Token Introspection endpoint (RFC 7662)
	mux.HandleFunc("/oauth/introspect", s.oauthHandler.ServeTokenIntrospection)
}

// setupMCPRoutes registers MCP endpoints on the mux. They refuse a request
// whose Origin or Host the policy of MCP_ALLOWED_HOSTS and MCP_ALLOWED_ORIGINS
// does not accept; corsOrigins, the origins of ALLOWED_ORIGINS, are accepted
// too.
func (s *OAuthHTTPServer) setupMCPRoutes(mux *http.ServeMux, corsOrigins []string) error {

	switch s.serverType {
	case "streamable-http":
		origins := httpx.OriginPolicyFromEnv()
		origins.TrustedOrigins = append(origins.TrustedOrigins, corsOrigins...)

		// Create Streamable HTTP server with HTTPContextFunc to propagate access token
		// to mcp-go's tool execution context. The token is set in r.Context() by our
		// middleware chain, and we copy it to mcp-go's internal context here.
		httpContextFunc := s.createHTTPContextFunc()

		var httpServer http.Handler
		if s.disableStreaming {
			httpServer = mcpserver.NewStreamableHTTPServer(s.mcpServer,
				mcpserver.WithEndpointPath("/mcp"),
				mcpserver.WithDisableStreaming(true),
				mcpserver.WithHTTPContextFunc(httpContextFunc),
				mcpserver.WithAllowedHosts(origins.AllowedHosts...),
			)
		} else {
			httpServer = mcpserver.NewStreamableHTTPServer(s.mcpServer,
				mcpserver.WithEndpointPath("/mcp"),
				mcpserver.WithHTTPContextFunc(httpContextFunc),
				mcpserver.WithAllowedHosts(origins.AllowedHosts...),
			)
		}

		// Create middleware to inject access token into request context for downstream K8s auth
		accessTokenInjector := s.createAccessTokenInjectorMiddleware(httpServer)

		// Fail fast when the validated UserInfo carries no email claim; without
		// an email there is no Impersonate-User to send to the Kubernetes API.
		requireIdentity := middleware.RequireIdentity(s.oauthServer.Auditor, s.oauthServer.Logger)

		// Authenticate configured forwarded ID tokens or normal OAuth bearers.
		// Require an email before the injector and Kubernetes tool dispatch.
		protected, err := httpx.ProtectOriginWith(s.authenticateForwardedBearer(requireIdentity(accessTokenInjector)), origins)
		if err != nil {
			return fmt.Errorf("MCP origin policy: %w", err)
		}
		mux.Handle("/mcp", protected)

		return nil
	default:
		return fmt.Errorf("unsupported server type: %s", s.serverType)
	}
}

// validateStartConfig validates the configuration before starting the server
func (s *OAuthHTTPServer) validateStartConfig(config OAuthConfig) ([]string, error) {
	// Validate HTTPS requirement for OAuth 2.1
	baseURL := s.oauthServer.Config.Issuer
	if err := validateHTTPSRequirement(baseURL); err != nil {
		return nil, err
	}

	// Validate and parse allowed CORS origins
	allowedOrigins, err := middleware.ValidateAllowedOrigins(config.AllowedOrigins)
	if err != nil {
		return nil, fmt.Errorf("invalid ALLOWED_ORIGINS: %w", err)
	}

	return allowedOrigins, nil
}

// Start starts the OAuth-enabled HTTP server
func (s *OAuthHTTPServer) Start(addr string, config OAuthConfig) error {
	// Validate configuration
	allowedOrigins, err := s.validateStartConfig(config)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()

	// Setup OAuth 2.1 endpoints
	s.setupOAuthRoutes(mux)

	// Setup MCP endpoints
	if err := s.setupMCPRoutes(mux, allowedOrigins); err != nil {
		return err
	}

	// Note: Prometheus metrics are now served on a separate metrics server
	// for security. The /metrics endpoint should NOT be exposed on the main
	// HTTP server to prevent unauthorized access to operational information.
	// See MetricsServer for the dedicated metrics endpoint.

	// Setup health check endpoints
	if s.healthChecker != nil {
		s.healthChecker.RegisterHealthEndpoints(mux)
	}

	// Create HTTP server with security, CORS, and metrics middleware
	// Order: Tracing (outermost) -> Metrics -> Security Headers -> CORS -> Request size limit -> Handler
	handler := middleware.Tracing(middleware.HTTPMetrics(s.instrumentationProvider)(
		middleware.SecurityHeaders(config.EnableHSTS)(
			middleware.CORS(allowedOrigins)(
				middleware.MaxRequestBody(config.MaxRequestSize)(mux),
			),
		),
	))

	s.httpServer = &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		WriteTimeout:      DefaultWriteTimeout,
		IdleTimeout:       DefaultIdleTimeout,
	}

	// Start server with TLS if certificates are provided
	if config.TLSCertFile != "" && config.TLSKeyFile != "" {
		return s.httpServer.ListenAndServeTLS(config.TLSCertFile, config.TLSKeyFile)
	}

	// Start server without TLS
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully shuts down the server
func (s *OAuthHTTPServer) Shutdown(ctx context.Context) error {
	// Shutdown OAuth server (handles rate limiters, storage cleanup, etc.)
	if s.oauthCleanup != nil {
		if err := s.oauthCleanup(ctx); err != nil {
			return fmt.Errorf("failed to shutdown OAuth server: %w", err)
		}
	}

	// Shutdown HTTP server
	if s.httpServer != nil {
		return s.httpServer.Shutdown(ctx)
	}
	return nil
}

// GetOAuthServer returns the OAuth server for testing or direct access
func (s *OAuthHTTPServer) GetOAuthServer() *oauth.Server {
	return s.oauthServer
}

// GetOAuthHandler returns the OAuth handler for testing or direct access
func (s *OAuthHTTPServer) GetOAuthHandler() *handler.Handler {
	return s.oauthHandler
}

// GetTokenStore returns the token store for downstream OAuth passthrough
func (s *OAuthHTTPServer) GetTokenStore() storage.TokenStore {
	return s.tokenStore
}

// SetHealthChecker sets the health checker for health check endpoints.
func (s *OAuthHTTPServer) SetHealthChecker(hc *HealthChecker) {
	s.healthChecker = hc
}

// extractBearerToken extracts the bearer token from the Authorization header.
// Returns the token string and true if found, or empty string and false if not.
func extractBearerToken(r *http.Request) (string, bool) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return "", false
	}

	// Bearer token format: "Bearer <token>"
	const bearerPrefix = "Bearer "
	if len(authHeader) <= len(bearerPrefix) {
		return "", false
	}
	if !strings.EqualFold(authHeader[:len(bearerPrefix)], bearerPrefix) {
		return "", false
	}

	return authHeader[len(bearerPrefix):], true
}

// createAccessTokenInjectorMiddleware creates middleware that injects the user's
// OAuth provider token (specifically the ID token) into the request context.
// This token can then be used for downstream Kubernetes API authentication.
//
// Token Injection Strategy:
//
//  1. SSO Token Forwarding (IsSSO() == true):
//     When the token was validated via TrustedAudiences/JWKS (SSO token forwarding),
//     the Bearer token IS the ID token forwarded from a trusted upstream service
//     (e.g., muster). We use it directly without token store lookup.
//
//  2. Normal OAuth Flow (IsSSO() == false):
//     When the token was issued by this server's OAuth flow, we look up the provider's
//     ID token from the token store using the MCP access token as the key.
//     This ensures we get the most up-to-date provider token, including any tokens
//     that have been proactively refreshed by mcp-oauth's token validation.
//
// Background: mcp-oauth stores provider tokens keyed by the MCP access token during
// token exchange and proactive refresh. Looking up by access token (instead of email)
// ensures we always get the current provider token, even after automatic refreshes.
func (s *OAuthHTTPServer) createAccessTokenInjectorMiddleware(next http.Handler) http.Handler {
	// Helper to record SSO token injection metrics
	recordMetric := func(ctx context.Context, result string) {
		if s.instrumentationProvider != nil && s.instrumentationProvider.Metrics() != nil {
			s.instrumentationProvider.Metrics().RecordSSOTokenInjection(ctx, result)
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Log entry to confirm middleware is being called
		slog.Debug("AccessTokenInjector: middleware entry", //nolint:gosec // G706: values emitted via structured slog handler which escapes control chars
			slog.String("method", r.Method),
			slog.String("path", r.URL.Path),
			slog.String("content_type", r.Header.Get("Content-Type")))

		ctx := r.Context()

		// Get user info from context (set by ValidateToken middleware)
		// This confirms the token has been validated
		userInfo, ok := handler.UserInfoFromContext(ctx)
		if !ok || userInfo == nil {
			slog.Debug("AccessTokenInjector: no user info in context")
			recordMetric(ctx, "no_user")
			next.ServeHTTP(w, r)
			return
		}

		// Extract the Bearer token from the Authorization header
		bearerToken, ok := extractBearerToken(r)
		if !ok || bearerToken == "" {
			slog.Debug("AccessTokenInjector: no bearer token in Authorization header",
				"user_id", userInfo.ID)
			recordMetric(ctx, "no_token")
			next.ServeHTTP(w, r)
			return
		}

		// SSO Token Forwarding: If the token was validated via TrustedAudiences/JWKS,
		// the Bearer token IS the ID token - use it directly instead of looking it up.
		// This happens when an upstream aggregator (e.g., muster) forwards a user's ID token.
		if userInfo.IsSSO() {
			slog.Debug("AccessTokenInjector: using SSO-forwarded token directly as ID token",
				logging.UserHash(userInfo.Email))
			ctx = mcpoauth.ContextWithIDToken(ctx, bearerToken)
			r = r.WithContext(ctx)
			recordMetric(ctx, "sso_success")
			next.ServeHTTP(w, r)
			return
		}

		// Normal OAuth flow: Look up the provider's ID token from the token store
		// Safety check: tokenStore should always be set in production, but handle nil defensively
		if s.tokenStore == nil {
			slog.Debug("AccessTokenInjector: tokenStore is nil, cannot look up provider token",
				logging.UserHash(userInfo.Email))
			recordMetric(ctx, "no_store")
			next.ServeHTTP(w, r)
			return
		}

		slog.Debug("AccessTokenInjector: looking up provider token by MCP access token",
			logging.UserHash(userInfo.Email))

		// Retrieve the provider token using the MCP access token (Bearer token) as the key
		// This is the same key used by mcp-oauth during token exchange and proactive refresh
		token, err := s.tokenStore.GetToken(ctx, bearerToken)
		if err != nil {
			slog.Debug("AccessTokenInjector: failed to get token from store by access token", //nolint:gosec // G706: email is hashed, err is internal
				logging.UserHash(userInfo.Email), logging.Err(err))
			// Fallback to email-based lookup for backwards compatibility
			token, err = s.tokenStore.GetToken(ctx, userInfo.Email)
			if err != nil {
				slog.Debug("AccessTokenInjector: fallback email lookup also failed",
					logging.UserHash(userInfo.Email), logging.Err(err))
				recordMetric(ctx, "lookup_failed")
				next.ServeHTTP(w, r)
				return
			}
			slog.Debug("AccessTokenInjector: using fallback email-based token lookup",
				logging.UserHash(userInfo.Email))
		}
		if token == nil {
			slog.Debug("AccessTokenInjector: token is nil for user",
				logging.UserHash(userInfo.Email))
			recordMetric(ctx, "lookup_failed")
			next.ServeHTTP(w, r)
			return
		}

		// Extract the ID token for Kubernetes OIDC authentication
		// Kubernetes OIDC validates the ID token, not the access token
		idToken := mcpoauth.GetIDToken(token)
		if idToken == "" {
			slog.Debug("AccessTokenInjector: no ID token in stored token", //nolint:gosec // G706: email is hashed, other values are bools
				logging.UserHash(userInfo.Email),
				slog.Bool("has_access_token", token.AccessToken != ""),
				slog.Bool("has_refresh_token", token.RefreshToken != ""))
			slog.Debug("AccessTokenInjector: calling next handler without ID token")
			recordMetric(ctx, "no_id_token")
			next.ServeHTTP(w, r)
			slog.Debug("AccessTokenInjector: next handler returned (no ID token path)")
			return
		}

		slog.Debug("AccessTokenInjector: successfully injected ID token",
			logging.UserHash(userInfo.Email))
		ctx = mcpoauth.ContextWithIDToken(ctx, idToken)
		r = r.WithContext(ctx)
		recordMetric(ctx, "oauth_success")

		slog.Debug("AccessTokenInjector: calling next handler (mcp-go)")
		next.ServeHTTP(w, r)
		slog.Debug("AccessTokenInjector: next handler returned")
	})
}

// createHTTPContextFunc creates an HTTPContextFunc that copies the ID token
// from the HTTP request context (set by our middleware) to mcp-go's internal context.
// This is necessary because mcp-go creates its own context for tool execution and
// doesn't automatically inherit values from the HTTP request context.
func (s *OAuthHTTPServer) createHTTPContextFunc() mcpserver.HTTPContextFunc {
	return func(ctx context.Context, r *http.Request) context.Context {
		// The ID token was set in r.Context() by createAccessTokenInjectorMiddleware
		// We need to copy it to mcp-go's context for tool handlers to access it
		idToken, ok := mcpoauth.GetIDTokenFromContext(r.Context())
		if ok && idToken != "" {
			slog.Debug("HTTPContextFunc: propagating ID token to mcp-go context")
			return mcpoauth.ContextWithIDToken(ctx, idToken)
		}
		slog.Debug("HTTPContextFunc: no ID token in request context to propagate")
		return ctx
	}
}

// validateHTTPSRequirement ensures OAuth 2.1 HTTPS compliance
// Allows HTTP only for loopback addresses (localhost, 127.0.0.1, ::1)
func validateHTTPSRequirement(baseURL string) error {
	if baseURL == "" {
		return fmt.Errorf("base URL cannot be empty")
	}

	// Parse URL to properly validate scheme and host
	u, err := url.Parse(baseURL)
	if err != nil {
		return fmt.Errorf("invalid base URL: %w", err)
	}

	// Allow HTTP only for loopback addresses
	if u.Scheme == "http" {
		host := u.Hostname()
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			return fmt.Errorf("OAuth 2.1 requires HTTPS for production (got: %s). Use HTTPS or localhost for development", baseURL)
		}
	} else if u.Scheme != "https" {
		return fmt.Errorf("invalid URL scheme: %s. Must be http (localhost only) or https", u.Scheme)
	}

	return nil
}
