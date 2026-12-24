// Package server provides tests for OAuth HTTP server functionality.
// These tests verify HTTPS validation and server lifecycle management.
package server

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/giantswarm/mcp-oauth/providers"
	"github.com/giantswarm/mcp-oauth/providers/dex"
	"github.com/giantswarm/mcp-oauth/providers/google"
	oauthserver "github.com/giantswarm/mcp-oauth/server"
	"github.com/giantswarm/mcp-oauth/storage/valkey"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/giantswarm/mcp-kubernetes/internal/mcp/oauth"
)

// TestExtractBearerToken tests bearer token extraction from Authorization header
func TestExtractBearerToken(t *testing.T) {
	tests := []struct {
		name        string
		authHeader  string
		wantToken   string
		wantSuccess bool
	}{
		{ //nolint:gosec // G101: test fixture, not a real credential
			name:        "valid bearer token",
			authHeader:  "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
			wantToken:   "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9",
			wantSuccess: true,
		},
		{
			name:        "empty header",
			authHeader:  "",
			wantToken:   "",
			wantSuccess: false,
		},
		{
			name:        "only Bearer prefix",
			authHeader:  "Bearer ",
			wantToken:   "",
			wantSuccess: false,
		},
		{
			name:        "just Bearer without space",
			authHeader:  "Bearer",
			wantToken:   "",
			wantSuccess: false,
		},
		{
			name:        "wrong scheme - Basic",
			authHeader:  "Basic dXNlcjpwYXNz",
			wantToken:   "",
			wantSuccess: false,
		},
		{
			name:        "lowercase bearer",
			authHeader:  "bearer token123",
			wantToken:   "token123",
			wantSuccess: true,
		},
		{
			name:        "token with spaces in value",
			authHeader:  "Bearer token with spaces",
			wantToken:   "token with spaces",
			wantSuccess: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "http://localhost/test", nil)
			assert.NoError(t, err)

			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}

			token, ok := extractBearerToken(req)
			assert.Equal(t, tt.wantSuccess, ok)
			assert.Equal(t, tt.wantToken, token)
		})
	}
}

// TestValidateHTTPSRequirement tests HTTPS validation for OAuth 2.1 compliance
func TestValidateHTTPSRequirement(t *testing.T) {
	tests := []struct {
		name      string
		baseURL   string
		wantError bool
	}{
		{
			name:      "valid HTTPS URL",
			baseURL:   "https://mcp.example.com",
			wantError: false,
		},
		{
			name:      "localhost HTTP allowed",
			baseURL:   "http://localhost:8080",
			wantError: false,
		},
		{
			name:      "127.0.0.1 HTTP allowed",
			baseURL:   "http://127.0.0.1:8080",
			wantError: false,
		},
		{
			name:      "IPv6 loopback HTTP allowed",
			baseURL:   "http://[::1]:8080",
			wantError: false,
		},
		{
			name:      "HTTP non-localhost disallowed",
			baseURL:   "http://mcp.example.com",
			wantError: true,
		},
		{
			name:      "empty URL",
			baseURL:   "",
			wantError: true,
		},
		{
			name:      "invalid scheme",
			baseURL:   "ftp://mcp.example.com",
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateHTTPSRequirement(tt.baseURL)
			if tt.wantError {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestCreateOAuthServer tests OAuth server creation from the OAUTH_* settings
func TestCreateOAuthServer(t *testing.T) {
	oauthServer := newTestOAuthServer(t, map[string]string{
		"OAUTH_INITIAL_ACCESS_TOKEN": "test-token",
		"OAUTH_MAX_CLIENTS_PER_IP":   "5",
		"OAUTH_ENCRYPTION_KEY":       base64.StdEncoding.EncodeToString([]byte("abcdefghijklmnopqrstuvwxyz012345")),
	})

	require.NotNil(t, oauthServer.TokenStore())
	require.Equal(t, "https://mcp.example.com", oauthServer.Config.Issuer)
	require.False(t, oauthServer.Config.AllowPublicClientRegistration)
	require.Equal(t, "test-token", oauthServer.Config.InitialAccessToken)
	require.Equal(t, 5, oauthServer.Config.MaxClientsPerIP)
	require.True(t, oauthServer.Config.EnableClientIDMetadataDocuments)
}

func TestCreateOAuthServerCIMDDisabled(t *testing.T) {
	oauthServer := newTestOAuthServer(t, map[string]string{"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "false"})
	require.False(t, oauthServer.Config.EnableClientIDMetadataDocuments)
}

func TestCreateOAuthServerWithDefaults(t *testing.T) {
	oauthServer := newTestOAuthServer(t, nil)
	require.NotNil(t, oauthServer.Logger)
	require.Equal(t, DefaultMaxClientsPerIP, oauthServer.Config.MaxClientsPerIP)
}

func TestCreateOAuthServerRequiresSettings(t *testing.T) {
	_, _, err := createOAuthServer(OAuthConfig{})
	require.ErrorContains(t, err, "settings are required")
}

func TestCreateOAuthServerRefusesUnencryptedValkey(t *testing.T) {
	configuration := oauthTestConfig(t, nil)
	configuration.Settings.Valkey = &valkey.Config{Address: "valkey.invalid:6379"}
	_, _, err := createOAuthServer(configuration)
	require.ErrorContains(t, err, "requires encryption")
}

func TestWithServerDefaults(t *testing.T) {
	roots := x509.NewCertPool()
	settings := oauthconfig.Settings{
		Server: &oauthserver.Config{Issuer: "https://mcp.example.com"},
		Dex:    &dex.Config{RootCAs: roots},
		Google: &google.Config{},
		Valkey: &valkey.Config{Address: "valkey:6379"},
	}
	got := withServerDefaults(settings)
	require.Same(t, roots, got.Server.ClientMetadataRootCAs)
	require.Equal(t, googleOAuthScopes, got.Google.Scopes)
	require.True(t, got.Valkey.MigrateFamilyRevocationIndex)

	require.Nil(t, settings.Server.ClientMetadataRootCAs, "the caller's settings stay unchanged")
	require.Empty(t, settings.Google.Scopes, "the caller's settings stay unchanged")
	require.False(t, settings.Valkey.MigrateFamilyRevocationIndex, "the caller's settings stay unchanged")

	settings.Google.Scopes = []string{"openid"}
	require.Equal(t, []string{"openid"}, withServerDefaults(settings).Google.Scopes, "configured scopes are kept")
}

// TestJWTBearerGrantAdvertisedOnlyWhenConfigured checks that the ID-JAG
// redemption grant (RFC 7523 jwt-bearer) appears in the authorization server
// metadata only with JWT access tokens and a trusted IdP Authorization Server.
func TestJWTBearerGrantAdvertisedOnlyWhenConfigured(t *testing.T) {
	const jwtBearer = "urn:ietf:params:oauth:grant-type:jwt-bearer" //nolint:gosec // G101: a grant type URN, not a credential
	grantTypes := func(t *testing.T, env map[string]string) []string {
		t.Helper()
		oauthServer := newTestOAuthServer(t, env)
		response := httptest.NewRecorder()
		handler.New(oauthServer, oauthServer.Logger).ServeAuthorizationServerMetadata(response,
			httptest.NewRequest(http.MethodGet, "https://mcp.example.com/.well-known/oauth-authorization-server", nil))
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var metadata struct {
			GrantTypesSupported []string `json:"grant_types_supported"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &metadata))
		return metadata.GrantTypesSupported
	}

	require.NotContains(t, grantTypes(t, nil), jwtBearer)
	require.Contains(t, grantTypes(t, map[string]string{
		"OAUTH_ACCESS_TOKEN_FORMAT": "jwt",
		"OAUTH_TRUSTED_ISSUERS":     `[{"issuer":"https://dex.example.com","jwksURI":"https://dex.example.com/keys","audiences":["https://mcp.example.com"],"idPAuthorizationServer":true}]`,
	}), jwtBearer)
}

// TestProtectedResourceMetadataPaths checks that the metadata is served at the
// root and at the path RFC 9728 section 3.1 derives from the resource identifier.
func TestProtectedResourceMetadataPaths(t *testing.T) {
	const root = "/.well-known/oauth-protected-resource"
	for _, tt := range []struct {
		name     string
		env      map[string]string
		resource string
		paths    []string
	}{
		{name: "default resource", resource: "https://mcp.example.com", paths: []string{root}},
		{
			name:     "resource with a path",
			env:      map[string]string{"OAUTH_RESOURCE": "https://mcp.example.com/mcp"},
			resource: "https://mcp.example.com/mcp",
			paths:    []string{root, root + "/mcp"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			oauthServer := newTestOAuthServer(t, tt.env)
			mux := http.NewServeMux()
			(&OAuthHTTPServer{oauthHandler: handler.New(oauthServer, oauthServer.Logger)}).setupOAuthRoutes(mux)
			for _, path := range tt.paths {
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "https://mcp.example.com"+path, nil))
				require.Equal(t, http.StatusOK, response.Code, path)
				var metadata struct {
					Resource string `json:"resource"`
				}
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &metadata))
				require.Equal(t, tt.resource, metadata.Resource, path)
			}
		})
	}
}

// TestClientRegistrationRateLimiterConfiguration tests that maxClientsPerIP is properly passed
// to the client registration rate limiter
func TestClientRegistrationRateLimiterConfiguration(t *testing.T) {
	for _, tt := range []struct {
		name            string
		maxClientsPerIP string
		expectedMax     int
	}{
		{name: "custom maxClientsPerIP", maxClientsPerIP: "5", expectedMax: 5},
		{name: "higher maxClientsPerIP", maxClientsPerIP: "25", expectedMax: 25},
		{name: "default maxClientsPerIP", expectedMax: DefaultMaxClientsPerIP},
	} {
		t.Run(tt.name, func(t *testing.T) {
			env := map[string]string{}
			if tt.maxClientsPerIP != "" {
				env["OAUTH_MAX_CLIENTS_PER_IP"] = tt.maxClientsPerIP
			}
			oauthServer := newTestOAuthServer(t, env)
			require.NotNil(t, oauthServer.ClientRegistrationRateLimiter, "client registration rate limiter should be set")
			require.Equal(t, tt.expectedMax, oauthServer.ClientRegistrationRateLimiter.GetStats().MaxPerWindow)
		})
	}
}

// TestAccessTokenInjectorMiddleware_SSOToken tests that SSO-forwarded tokens are used directly
// as the ID token without looking them up in the token store.
func TestAccessTokenInjectorMiddleware_SSOToken(t *testing.T) {
	// Create a mock next handler that captures the context
	var capturedCtx context.Context
	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCtx = r.Context()
		w.WriteHeader(http.StatusOK)
	})

	// Create a minimal OAuthHTTPServer with no token store (SSO doesn't need it)
	s := &OAuthHTTPServer{}

	// Create the middleware
	middleware := s.createAccessTokenInjectorMiddleware(nextHandler)

	// Create a request with an SSO-validated user
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	//nolint:gosec // G101 false positive - this is a test token, not a credential
	ssoToken := "eyJhbGciOiJSUzI1NiIsInR5cCI6IkpXVCJ9.sso-token-payload.signature"
	req.Header.Set("Authorization", "Bearer "+ssoToken)

	// Set up context with SSO user info (TokenSource = SSO)
	userInfo := &providers.UserInfo{
		ID:          "user-123",
		Email:       "test@example.com",
		TokenSource: providers.TokenSourceSSO,
	}
	ctx := handler.ContextWithUserInfo(req.Context(), userInfo)
	req = req.WithContext(ctx)

	// Execute the middleware
	rr := httptest.NewRecorder()
	middleware.ServeHTTP(rr, req)

	// Verify the request completed successfully
	assert.Equal(t, http.StatusOK, rr.Code)

	// Verify the ID token was injected into context (it should be the Bearer token itself)
	injectedToken, ok := oauth.GetIDTokenFromContext(capturedCtx)
	assert.True(t, ok, "ID token should be present in context for SSO tokens")
	assert.Equal(t, ssoToken, injectedToken, "SSO token should be used directly as ID token")
}

// TestAccessTokenInjectorMiddleware_SSOTokenIsSSO verifies IsSSO() method behavior
func TestAccessTokenInjectorMiddleware_SSOTokenIsSSO(t *testing.T) {
	tests := []struct {
		name        string
		tokenSource providers.TokenSource
		isSSO       bool
		isOAuth     bool
	}{
		{
			name:        "SSO token source",
			tokenSource: providers.TokenSourceSSO,
			isSSO:       true,
			isOAuth:     false,
		},
		{
			name:        "OAuth token source",
			tokenSource: providers.TokenSourceOAuth,
			isSSO:       false,
			isOAuth:     true,
		},
		{
			name:        "Empty token source (backward compatibility)",
			tokenSource: "",
			isSSO:       false,
			isOAuth:     true, // Empty is treated as OAuth for backward compatibility
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			userInfo := &providers.UserInfo{
				Email:       "test@example.com",
				TokenSource: tt.tokenSource,
			}

			assert.Equal(t, tt.isSSO, userInfo.IsSSO(), "IsSSO() mismatch")
			assert.Equal(t, tt.isOAuth, userInfo.IsOAuth(), "IsOAuth() mismatch")
		})
	}
}

// TestAccessTokenInjectorMiddleware_NoUserInfo tests that requests without user info pass through
func TestAccessTokenInjectorMiddleware_NoUserInfo(t *testing.T) {
	var capturedCtx context.Context
	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCtx = r.Context()
		w.WriteHeader(http.StatusOK)
	})

	s := &OAuthHTTPServer{}
	middleware := s.createAccessTokenInjectorMiddleware(nextHandler)

	// Request without user info in context
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer some-token")

	rr := httptest.NewRecorder()
	middleware.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)

	// No token should be injected
	_, ok := oauth.GetIDTokenFromContext(capturedCtx)
	assert.False(t, ok, "No token should be injected without user info")
}

// TestAccessTokenInjectorMiddleware_NoBearerToken tests that requests without bearer token pass through
func TestAccessTokenInjectorMiddleware_NoBearerToken(t *testing.T) {
	var capturedCtx context.Context
	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCtx = r.Context()
		w.WriteHeader(http.StatusOK)
	})

	s := &OAuthHTTPServer{}
	middleware := s.createAccessTokenInjectorMiddleware(nextHandler)

	// Request with user info but no Authorization header
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	userInfo := &providers.UserInfo{
		Email:       "test@example.com",
		TokenSource: providers.TokenSourceSSO,
	}
	ctx := handler.ContextWithUserInfo(req.Context(), userInfo)
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	middleware.ServeHTTP(rr, req)

	assert.Equal(t, http.StatusOK, rr.Code)

	// No token should be injected
	_, ok := oauth.GetIDTokenFromContext(capturedCtx)
	assert.False(t, ok, "No token should be injected without bearer token")
}

// TestAccessTokenInjectorMiddleware_NilTokenStoreWithOAuthToken tests that requests with OAuth tokens
// (non-SSO) gracefully handle nil tokenStore by passing through without injecting a token.
// This ensures defensive coding against misconfiguration.
func TestAccessTokenInjectorMiddleware_NilTokenStoreWithOAuthToken(t *testing.T) {
	var capturedCtx context.Context
	nextHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCtx = r.Context()
		w.WriteHeader(http.StatusOK)
	})

	// Create OAuthHTTPServer with nil tokenStore (simulates misconfiguration)
	s := &OAuthHTTPServer{
		tokenStore: nil, // Explicitly nil - this is the condition we're testing
	}
	middleware := s.createAccessTokenInjectorMiddleware(nextHandler)

	// Request with OAuth user info (NOT SSO - so it will try to look up token)
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer mcp-access-token-123")
	userInfo := &providers.UserInfo{
		ID:          "user-456",
		Email:       "oauth-user@example.com",
		TokenSource: providers.TokenSourceOAuth, // OAuth, not SSO
	}
	ctx := handler.ContextWithUserInfo(req.Context(), userInfo)
	req = req.WithContext(ctx)

	rr := httptest.NewRecorder()
	middleware.ServeHTTP(rr, req)

	// Request should complete successfully (not panic)
	assert.Equal(t, http.StatusOK, rr.Code)

	// No token should be injected (token store lookup would fail/panic without nil check)
	_, ok := oauth.GetIDTokenFromContext(capturedCtx)
	assert.False(t, ok, "No token should be injected when tokenStore is nil")
}
