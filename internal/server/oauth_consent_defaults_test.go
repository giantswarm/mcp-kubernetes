package server

import (
	"context"
	"testing"

	oauthserver "github.com/giantswarm/mcp-oauth/server"
	"github.com/stretchr/testify/require"
)

func TestOAuthConsentIsEnabledWithoutOverrides(t *testing.T) {
	authorizationServer := newTestOAuthServer(t, nil)
	require.True(t, authorizationServer.RequiresConsent("https://client.example/metadata.json", "https://client.example/callback"))
	require.Empty(t, authorizationServer.Config.TrustedClients)
	require.Len(t, authorizationServer.Config.ConsentCookieKey, 32)
	require.False(t, authorizationServer.Config.AllowPrivateIPClientMetadata) //nolint:staticcheck // SA1019: verifies the defaults of compatibility fields used by current deployments.
	require.False(t, authorizationServer.Config.AllowPrivateIPRedirectURIs)   //nolint:staticcheck // SA1019: verifies the defaults of compatibility fields used by current deployments.
}

func TestPrivateOAuthHostsRemainScoped(t *testing.T) {
	authorizationServer := newTestOAuthServer(t, map[string]string{
		"OAUTH_ALLOW_PRIVATE_IP_CLIENT_METADATA_HOSTS": "client.internal",
		"OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS":    "callback.internal",
	})
	require.Equal(t, []string{"client.internal"}, authorizationServer.Config.AllowPrivateIPClientMetadataHosts) //nolint:staticcheck // SA1019: the deprecated host list keeps working until it is removed.
	require.Equal(t, []string{"callback.internal"}, authorizationServer.Config.AllowPrivateIPRedirectURIHosts)
	require.False(t, authorizationServer.Config.AllowPrivateIPClientMetadata) //nolint:staticcheck // SA1019: verifies that host lists do not enable the blanket compatibility fields.
	require.False(t, authorizationServer.Config.AllowPrivateIPRedirectURIs)   //nolint:staticcheck // SA1019: verifies that host lists do not enable the blanket compatibility fields.
}

func TestPinnedCIMDClientWithRestrictClientMetadata(t *testing.T) {
	const pinned = "https://muster.example.com/.well-known/oauth-client.json"
	authorizationServer := newTestOAuthServer(t, map[string]string{
		"OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS": `[{"client_id":"` + pinned + `","client_name":"muster","redirect_uris":["https://muster.example.com/oauth/callback"]}]`,
		"OAUTH_RESTRICT_CLIENT_METADATA":                    "true",
	})

	client, err := authorizationServer.GetClient(t.Context(), pinned)
	require.NoError(t, err)
	require.Equal(t, []string{"https://muster.example.com/oauth/callback"}, client.RedirectURIs)

	_, err = authorizationServer.GetClient(t.Context(), "https://unpinned.invalid/client.json")
	require.ErrorIs(t, err, oauthserver.ErrClientMetadataNotAllowed)
}

func TestRestrictClientMetadataWithoutPinsIsRefused(t *testing.T) {
	_, _, err := createOAuthServer(oauthTestConfig(t, map[string]string{"OAUTH_RESTRICT_CLIENT_METADATA": "true"}))
	require.Error(t, err)
}

func TestDeprecatedPrivateIPSettingsArePassedThrough(t *testing.T) {
	configuration := oauthTestConfig(t, nil)
	configuration.Settings.Server.AllowPrivateIPClientMetadata = true //nolint:staticcheck // SA1019: the deprecated settings keep working until they are removed.
	configuration.Settings.Server.AllowPrivateIPRedirectURIs = true   //nolint:staticcheck // SA1019: the deprecated settings keep working until they are removed.
	authorizationServer, cleanup, err := createOAuthServer(configuration)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, cleanup(context.WithoutCancel(t.Context()))) })
	require.True(t, authorizationServer.Config.AllowPrivateIPClientMetadata) //nolint:staticcheck // SA1019: the deprecated settings keep working until they are removed.
	require.True(t, authorizationServer.Config.AllowPrivateIPRedirectURIs)   //nolint:staticcheck // SA1019: the deprecated settings keep working until they are removed.
}
