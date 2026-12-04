package server

import (
	"context"
	"maps"
	"testing"

	oauth "github.com/giantswarm/mcp-oauth"
	"github.com/giantswarm/mcp-oauth/oauthconfig"
	"github.com/stretchr/testify/require"
)

// oauthTestConfig sets the OAUTH_* variables of a Google-backed server over
// env and reads them with oauthconfig.SettingsFromEnv, the production path.
// With OAUTH_PROVIDER=dex in env, the Google variables are left out.
func oauthTestConfig(t *testing.T, env map[string]string) OAuthConfig {
	t.Helper()
	variables := map[string]string{
		"OAUTH_ISSUER": "https://mcp.example.com",
		"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true",
	}
	if env["OAUTH_PROVIDER"] != OAuthProviderDex {
		maps.Copy(variables, map[string]string{
			"OAUTH_PROVIDER":             OAuthProviderGoogle,
			"OAUTH_GOOGLE_CLIENT_ID":     "client",
			"OAUTH_GOOGLE_CLIENT_SECRET": "fixture",
			"OAUTH_GOOGLE_REDIRECT_URL":  "https://mcp.example.com/oauth/callback",
		})
	}
	maps.Copy(variables, env)
	for name, value := range variables {
		t.Setenv(name, value)
	}
	settings, err := oauthconfig.SettingsFromEnv()
	require.NoError(t, err)
	return OAuthConfig{Settings: settings}
}

// newTestOAuthServer creates the OAuth server of oauthTestConfig and shuts
// it down when the test ends.
func newTestOAuthServer(t *testing.T, env map[string]string) *oauth.Server {
	t.Helper()
	authorizationServer, cleanup, err := createOAuthServer(oauthTestConfig(t, env))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup(context.WithoutCancel(t.Context()))) })
	return authorizationServer
}
