package cmd

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
	oauthserver "github.com/giantswarm/mcp-oauth/server"
	"github.com/go-jose/go-jose/v4"
	"github.com/stretchr/testify/require"
)

// oauthVariables are the variables loadOAuthSettings reads.
var oauthVariables = []string{
	"OAUTH_ISSUER", "OAUTH_PROVIDER", "OAUTH_GOOGLE_CLIENT_ID", "OAUTH_GOOGLE_CLIENT_SECRET", "OAUTH_GOOGLE_REDIRECT_URL",
	"OAUTH_DEX_ISSUER_URL", "OAUTH_DEX_CLIENT_ID", "OAUTH_DEX_CLIENT_SECRET", "OAUTH_DEX_CONNECTOR_ID", "OAUTH_DEX_CA_FILE",
	"OAUTH_DEX_AUDIENCES", "OAUTH_INITIAL_ACCESS_TOKEN", "OAUTH_REGISTRATION_ACCESS_TOKEN", "OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION",
	"OAUTH_MAX_CLIENTS_PER_IP", "OAUTH_ENCRYPTION_KEY", "OAUTH_STORAGE_BACKEND", "OAUTH_VALKEY_ADDR", "OAUTH_VALKEY_USERNAME",
	"OAUTH_VALKEY_PASSWORD", "OAUTH_VALKEY_TLS", "OAUTH_VALKEY_KEY_PREFIX", "OAUTH_VALKEY_DB",
	"OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS", "OAUTH_TRUSTED_REDIRECT_SCHEMES", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS",
	"OAUTH_ALLOW_PRIVATE_IP_CLIENT_METADATA_HOSTS", "OAUTH_RESTRICT_CLIENT_METADATA", "OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS",
	"OAUTH_TRUSTED_AUDIENCES", "OAUTH_ACCESS_TOKEN_FORMAT", "OAUTH_PRE_REGISTERED_CLIENTS", "OAUTH_TRUSTED_ISSUERS",
	"OAUTH_GITHUB_CLIENT_ID", "OAUTH_GITHUB_CLIENT_SECRET", "OAUTH_GITHUB_REDIRECT_URL",
	"GOOGLE_CLIENT_ID", "GOOGLE_CLIENT_SECRET", "DEX_ISSUER_URL", "DEX_CLIENT_ID", "DEX_CLIENT_SECRET", "DEX_CONNECTOR_ID",
	"DEX_CA_FILE", "DEX_K8S_AUTHENTICATOR_CLIENT_ID", "REGISTRATION_TOKEN", "OAUTH_STORAGE_TYPE", "VALKEY_URL", "VALKEY_USERNAME",
	"VALKEY_PASSWORD", "VALKEY_TLS_ENABLED", "VALKEY_KEY_PREFIX", "VALKEY_DB", "ENABLE_CIMD", "CIMD_RESTRICT_CLIENT_METADATA",
	cimdPreRegisteredClientMetadataEnv,
}

// isolateOAuthEnvironment sets env over an empty OAuth environment, which
// the test restores afterwards.
func isolateOAuthEnvironment(t *testing.T, env map[string]string) {
	t.Helper()
	for _, name := range oauthVariables {
		t.Setenv(name, "")
		require.NoError(t, os.Unsetenv(name))
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
}

func changedFlags(names ...string) func(string) bool {
	return func(name string) bool { return slices.Contains(names, name) }
}

func lookupIn(env map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		value, ok := env[name]
		return value, ok
	}
}

func TestOAuthEnvironment(t *testing.T) {
	for _, tt := range []struct {
		name           string
		flags          oauthFlags
		changed        []string
		env            map[string]string
		wantSet        map[string]string
		wantDeprecated []string
	}{
		{
			name:    "defaults only",
			wantSet: map[string]string{"OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
		},
		{
			name:           "a deprecated variable sets its replacement",
			env:            map[string]string{"DEX_ISSUER_URL": "https://dex.example.com", "VALKEY_TLS_ENABLED": "true"},
			wantSet:        map[string]string{"OAUTH_DEX_ISSUER_URL": "https://dex.example.com", "OAUTH_VALKEY_TLS": "true", "OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
			wantDeprecated: []string{"OAUTH_DEX_ISSUER_URL", "OAUTH_VALKEY_TLS"},
		},
		{
			name:           "a changed flag sets its replacement, an unchanged one does not",
			flags:          oauthFlags{baseURL: "https://mcp.example.com", maxClientsPerIP: 10, enableCIMD: false, dexKubernetesAuthenticatorClientID: "dex-k8s-authenticator"},
			changed:        []string{"oauth-base-url", "enable-cimd", "dex-k8s-authenticator-client-id"},
			wantSet:        map[string]string{"OAUTH_ISSUER": "https://mcp.example.com", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "false", "OAUTH_DEX_AUDIENCES": "dex-k8s-authenticator", "OAUTH_PROVIDER": "dex"},
			wantDeprecated: []string{"OAUTH_ISSUER", "OAUTH_DEX_AUDIENCES", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS"},
		},
		{
			name:           "a replacement already set wins",
			env:            map[string]string{"VALKEY_URL": "old:6379", "OAUTH_VALKEY_ADDR": "new:6379", "OAUTH_PROVIDER": "google", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "false"},
			wantSet:        map[string]string{},
			wantDeprecated: []string{"OAUTH_VALKEY_ADDR"},
		},
		{
			name:    "the same value under both names is not deprecated use",
			env:     map[string]string{"OAUTH_TRUSTED_AUDIENCES": "muster"},
			flags:   oauthFlags{trustedAudiences: []string{"muster"}},
			changed: []string{"oauth-trusted-audiences"},
			wantSet: map[string]string{"OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
		},
		{
			name:           "the first of two options for one replacement wins",
			flags:          oauthFlags{initialAccessToken: "current"},
			changed:        []string{"initial-access-token"},
			env:            map[string]string{"REGISTRATION_TOKEN": "legacy"},
			wantSet:        map[string]string{"OAUTH_INITIAL_ACCESS_TOKEN": "current", "OAUTH_PROVIDER": "dex", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
			wantDeprecated: []string{"OAUTH_INITIAL_ACCESS_TOKEN", "OAUTH_INITIAL_ACCESS_TOKEN"},
		},
		{
			name:           "google gets the callback under the issuer",
			flags:          oauthFlags{baseURL: "https://mcp.example.com/", provider: "google"},
			changed:        []string{"oauth-base-url", "oauth-provider"},
			wantSet:        map[string]string{"OAUTH_ISSUER": "https://mcp.example.com/", "OAUTH_PROVIDER": "google", "OAUTH_GOOGLE_REDIRECT_URL": "https://mcp.example.com/oauth/callback", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true"},
			wantDeprecated: []string{"OAUTH_ISSUER", "OAUTH_PROVIDER"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			set, deprecated := oauthEnvironment(&tt.flags, changedFlags(tt.changed...), lookupIn(tt.env))
			require.Equal(t, tt.wantSet, set)
			var replacements []string
			for _, option := range deprecated {
				replacements = append(replacements, option.Replacement)
			}
			require.Equal(t, tt.wantDeprecated, replacements)
		})
	}
}

// TestDeprecatedOptionsGiveTheSameSettings loads a deployment's settings once
// through the deprecated flags and variables and once through the OAUTH_*
// variables that replace them.
func TestDeprecatedOptionsGiveTheSameSettings(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("abcdefghijklmnopqrstuvwxyz012345"))
	pinned := `[{"client_id":"https://muster.example.com/client.json","client_name":"muster","redirect_uris":["https://muster.example.com/oauth/callback"]}]`
	load := func(t *testing.T, flags oauthFlags, changed []string, env map[string]string) oauthconfig.Settings {
		t.Helper()
		isolateOAuthEnvironment(t, env)
		settings, err := loadOAuthSettings(&flags, changedFlags(changed...), slog.New(slog.DiscardHandler))
		require.NoError(t, err)
		return settings
	}

	deprecated := load(t, oauthFlags{
		baseURL: "https://mcp.example.com", maxClientsPerIP: 5, encryptionKey: key,
		privateIPRedirectURIHosts: []string{"callback.internal"}, trustedPublicRegistrationSchemes: []string{"cursor"},
		trustedAudiences: []string{"muster", "agent-platform"},
	}, []string{
		"oauth-base-url", "max-clients-per-ip", "oauth-encryption-key", "private-ip-redirect-uri-hosts",
		"trusted-public-registration-schemes", "oauth-trusted-audiences",
	}, map[string]string{
		"DEX_ISSUER_URL": "https://dex.example.com", "DEX_CLIENT_ID": "mcp-kubernetes", "DEX_CLIENT_SECRET": "secret",
		"DEX_CONNECTOR_ID": "github", "DEX_K8S_AUTHENTICATOR_CLIENT_ID": "dex-k8s-authenticator",
		"OAUTH_STORAGE_TYPE": "valkey", "VALKEY_URL": "valkey:6379", "VALKEY_USERNAME": "mcp-kubernetes", "VALKEY_PASSWORD": "valkey-secret",
		"VALKEY_TLS_ENABLED": "true", "VALKEY_KEY_PREFIX": "mcp:", "VALKEY_DB": "2",
		"ENABLE_CIMD": "true", "CIMD_RESTRICT_CLIENT_METADATA": "true", cimdPreRegisteredClientMetadataEnv: pinned,
		"REGISTRATION_TOKEN": "registration-secret",
	})
	current := load(t, oauthFlags{}, nil, map[string]string{
		"OAUTH_ISSUER": "https://mcp.example.com", "OAUTH_PROVIDER": "dex", "OAUTH_MAX_CLIENTS_PER_IP": "5", "OAUTH_ENCRYPTION_KEY": key,
		"OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS": "callback.internal", "OAUTH_TRUSTED_REDIRECT_SCHEMES": "cursor",
		"OAUTH_TRUSTED_AUDIENCES": "muster,agent-platform",
		"OAUTH_DEX_ISSUER_URL":    "https://dex.example.com", "OAUTH_DEX_CLIENT_ID": "mcp-kubernetes", "OAUTH_DEX_CLIENT_SECRET": "secret",
		"OAUTH_DEX_CONNECTOR_ID": "github", "OAUTH_DEX_AUDIENCES": "dex-k8s-authenticator",
		"OAUTH_STORAGE_BACKEND": "valkey", "OAUTH_VALKEY_ADDR": "valkey:6379", "OAUTH_VALKEY_USERNAME": "mcp-kubernetes", "OAUTH_VALKEY_PASSWORD": "valkey-secret",
		"OAUTH_VALKEY_TLS": "true", "OAUTH_VALKEY_KEY_PREFIX": "mcp:", "OAUTH_VALKEY_DB": "2",
		"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "true", "OAUTH_RESTRICT_CLIENT_METADATA": "true",
		"OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS": pinned,
		"OAUTH_INITIAL_ACCESS_TOKEN":                        "registration-secret",
	})

	require.Equal(t, *current.Server, *deprecated.Server)
	require.Equal(t, *current.Valkey, *deprecated.Valkey)
	require.NotNil(t, deprecated.Encryptor)
	require.Equal(t, current.Dex.AudienceResolver(), deprecated.Dex.AudienceResolver())
	currentDex, deprecatedDex := *current.Dex, *deprecated.Dex
	currentDex.AudienceResolver, deprecatedDex.AudienceResolver = nil, nil
	require.Equal(t, currentDex, deprecatedDex)
	require.Equal(t, []string{"dex-k8s-authenticator"}, deprecated.Dex.AudienceResolver())
	require.Equal(t, "registration-secret", deprecated.Server.InitialAccessToken)
}

func TestLoadOAuthSettingsWarnsAboutDeprecatedOptions(t *testing.T) {
	isolateOAuthEnvironment(t, map[string]string{ //nolint:gosec // G101: test fixture, not a credential
		"DEX_ISSUER_URL": "https://dex.example.com", "DEX_CLIENT_ID": "mcp-kubernetes", "DEX_CLIENT_SECRET": "dex-client-secret-value",
	})
	var output bytes.Buffer
	_, err := loadOAuthSettings(&oauthFlags{baseURL: "https://mcp.example.com"}, changedFlags("oauth-base-url"), slog.New(slog.NewTextHandler(&output, nil)))
	require.NoError(t, err)
	require.Contains(t, output.String(), "--oauth-base-url is deprecated")
	require.Contains(t, output.String(), "--dex-client-secret (DEX_CLIENT_SECRET) is deprecated")
	require.Contains(t, output.String(), "replacement=OAUTH_DEX_CLIENT_SECRET")
	require.NotContains(t, output.String(), "dex-client-secret-value")
}

func TestLoadOAuthSettingsLeavesEnvironmentUnchanged(t *testing.T) {
	isolateOAuthEnvironment(t, map[string]string{ //nolint:gosec // G101: test fixture, not a credential
		"DEX_ISSUER_URL": "https://dex.example.com", "DEX_CLIENT_ID": "mcp-kubernetes", "DEX_CLIENT_SECRET": "secret",
	})
	settings, err := loadOAuthSettings(&oauthFlags{baseURL: "https://mcp.example.com"}, changedFlags("oauth-base-url"), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, "https://mcp.example.com", settings.Server.Issuer)
	for _, name := range []string{"OAUTH_ISSUER", "OAUTH_PROVIDER", "OAUTH_DEX_CLIENT_SECRET", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS"} {
		_, ok := os.LookupEnv(name)
		require.False(t, ok, name)
	}
}

func dexEnvironment(extra map[string]string) map[string]string {
	env := map[string]string{
		"OAUTH_ISSUER": "https://mcp.example.com", "OAUTH_DEX_ISSUER_URL": "https://dex.example.com",
		"OAUTH_DEX_CLIENT_ID": "mcp-kubernetes", "OAUTH_DEX_CLIENT_SECRET": "secret",
	}
	for name, value := range extra {
		env[name] = value
	}
	return env
}

func TestLoadOAuthSettingsAppliesSwitchesWithoutVariable(t *testing.T) {
	isolateOAuthEnvironment(t, dexEnvironment(nil))
	settings, err := loadOAuthSettings(&oauthFlags{
		allowPrivateIPRedirectURIs: true, allowLinkLocalRedirectURIs: true, disableDNSValidation: true,
		disableDNSValidationStrict: true, disableAuthorizationTimeValidation: true, disableStrictSchemeMatching: true,
		cimdAllowPrivateIPs: true, ssoAllowPrivateIPs: true,
	}, changedFlags(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	server := settings.Server
	require.True(t, server.AllowPrivateIPRedirectURIs) //nolint:staticcheck // SA1019: the deprecated flag keeps working until it is removed.
	require.True(t, server.AllowLinkLocalRedirectURIs)
	require.True(t, server.DisableDNSValidation)
	require.True(t, server.DisableDNSValidationStrict)
	require.True(t, server.DisableAuthorizationTimeValidation)
	require.True(t, server.DisableStrictSchemeMatching)
	require.True(t, server.AllowPrivateIPClientMetadata) //nolint:staticcheck // SA1019: the deprecated flag keeps working until it is removed.
	require.True(t, server.AllowPrivateIPJWKS)           //nolint:staticcheck // SA1019: --sso-allow-private-ips keeps working.
}

func TestLoadOAuthSettingsRefusals(t *testing.T) {
	for _, tt := range []struct {
		name    string
		env     map[string]string
		wantErr string
	}{
		{
			name:    "no way to register a client",
			env:     dexEnvironment(map[string]string{"OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS": "false"}),
			wantErr: "OAUTH_INITIAL_ACCESS_TOKEN is required",
		},
		{
			name:    "an unsafe trusted scheme",
			env:     dexEnvironment(map[string]string{"OAUTH_TRUSTED_REDIRECT_SCHEMES": "javascript"}),
			wantErr: "not allowed",
		},
		{
			name: "GitHub, which issues no ID token",
			env: map[string]string{
				"OAUTH_ISSUER": "https://mcp.example.com", "OAUTH_PROVIDER": "github",
				"OAUTH_GITHUB_CLIENT_ID": "client", "OAUTH_GITHUB_CLIENT_SECRET": "secret",
				"OAUTH_GITHUB_REDIRECT_URL": "https://mcp.example.com/oauth/callback",
			},
			wantErr: "OAUTH_PROVIDER=github is not supported",
		},
		{
			name:    "a missing issuer",
			env:     map[string]string{"OAUTH_DEX_ISSUER_URL": "https://dex.example.com", "OAUTH_DEX_CLIENT_ID": "c", "OAUTH_DEX_CLIENT_SECRET": "s"},
			wantErr: "OAUTH_ISSUER",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			isolateOAuthEnvironment(t, tt.env)
			_, err := loadOAuthSettings(&oauthFlags{}, changedFlags(), slog.New(slog.DiscardHandler))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestLoadOAuthSettingsReadsIDJAGSettings(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	jwk, err := jose.JSONWebKey{Key: &key.PublicKey, KeyID: "muster-1", Algorithm: "ES256", Use: "sig"}.MarshalJSON()
	require.NoError(t, err)
	client, err := json.Marshal([]map[string]any{{ //nolint:gosec // G101: a grant type URN and a public key, not credentials
		"client_id":                       "muster",
		"grant_types":                     []string{"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"token_endpoint_auth_method":      "private_key_jwt",
		"token_endpoint_auth_signing_alg": "ES256",
		"jwks":                            map[string]any{"keys": []json.RawMessage{jwk}},
	}})
	require.NoError(t, err)

	isolateOAuthEnvironment(t, dexEnvironment(map[string]string{
		"OAUTH_ACCESS_TOKEN_FORMAT":    "jwt",
		"OAUTH_PRE_REGISTERED_CLIENTS": string(client),
		"OAUTH_TRUSTED_ISSUERS":        `[{"issuer":"https://dex.example.com","jwksURI":"https://dex.example.com/keys","audiences":["https://mcp.example.com"],"idPAuthorizationServer":true}]`,
	}))
	settings, err := loadOAuthSettings(&oauthFlags{}, changedFlags(), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.Equal(t, oauthserver.AccessTokenFormatJWT, settings.Server.AccessTokenFormat)
	require.Len(t, settings.Server.PreRegisteredClients, 1)
	require.Len(t, settings.TrustedIssuers, 1)
	require.True(t, settings.TrustedIssuers[0].IdPAuthorizationServer) //nolint:staticcheck // SA1019: verify the deprecated JSON field still loads for existing deployments.
	require.False(t, strings.Contains(string(client), "\"d\""), "only the public key is configured")
}
