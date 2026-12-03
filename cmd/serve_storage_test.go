package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/giantswarm/mcp-kubernetes/internal/server"
)

func TestLoadOAuthStorageEnvVarsUsername(t *testing.T) {
	t.Run("env sets the username", func(t *testing.T) {
		t.Setenv("VALKEY_USERNAME", "mcp-kubernetes")
		cmd := newServeCmd()
		config := server.OAuthStorageConfig{}

		loadOAuthStorageEnvVars(cmd, &config)

		require.Equal(t, "mcp-kubernetes", config.Valkey.Username)
	})

	t.Run("flag wins over env", func(t *testing.T) {
		t.Setenv("VALKEY_USERNAME", "from-env")
		cmd := newServeCmd()
		require.NoError(t, cmd.Flags().Set("valkey-username", "from-flag"))
		config := server.OAuthStorageConfig{Valkey: server.ValkeyStorageConfig{Username: "from-flag"}}

		loadOAuthStorageEnvVars(cmd, &config)

		require.Equal(t, "from-flag", config.Valkey.Username)
	})

	t.Run("unset stays empty", func(t *testing.T) {
		t.Setenv("VALKEY_USERNAME", "")
		cmd := newServeCmd()
		config := server.OAuthStorageConfig{}

		loadOAuthStorageEnvVars(cmd, &config)

		require.Empty(t, config.Valkey.Username)
	})
}
