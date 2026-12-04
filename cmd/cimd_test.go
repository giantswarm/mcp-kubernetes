package cmd

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestLogDeprecatedPrivateIPSettings(t *testing.T) {
	var output bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&output, nil))

	logDeprecatedPrivateIPSettings(logger, &oauthFlags{
		cimdPrivateIPHosts:        []string{"muster.internal"},
		privateIPRedirectURIHosts: []string{"callback.internal"},
	})
	require.Contains(t, output.String(), "--cimd-private-ip-hosts")
	require.NotContains(t, output.String(), "--cimd-allow-private-ips")
	require.NotContains(t, output.String(), "redirect")

	output.Reset()
	logDeprecatedPrivateIPSettings(logger, &oauthFlags{
		cimdAllowPrivateIPs:        true,
		allowPrivateIPRedirectURIs: true,
	})
	require.Contains(t, output.String(), "level=WARN")
	require.Contains(t, output.String(), "CIMD_ALLOW_PRIVATE_IPS")
	require.Contains(t, output.String(), "mcpKubernetes.oauth.cimd.preRegisteredClientMetadata")
	require.Contains(t, output.String(), "mcpKubernetes.oauth.redirectURISecurity.privateIPHosts")

	output.Reset()
	logDeprecatedPrivateIPSettings(logger, &oauthFlags{})
	require.Empty(t, output.String())
}
