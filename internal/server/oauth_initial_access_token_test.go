package server

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/giantswarm/mcp-oauth/handler"
	"github.com/stretchr/testify/require"
)

func TestInitialAccessTokenRegistration(t *testing.T) {
	for _, test := range []struct{ name, current, legacy, want string }{
		{"new setting", "current-secret", "", "current-secret"},
		{"deprecated setting", "", "legacy-secret", "legacy-secret"},
		{"new setting wins", "current-secret", "legacy-secret", "current-secret"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			authorizationServer := newTestOAuthServer(t, map[string]string{
				"OAUTH_GOOGLE_CLIENT_SECRET":      "provider-secret",
				"OAUTH_INITIAL_ACCESS_TOKEN":      test.current,
				"OAUTH_REGISTRATION_ACCESS_TOKEN": test.legacy,
			})
			require.Equal(t, test.want, authorizationServer.Config.InitialAccessToken)
			registrationHandler := handler.New(authorizationServer, slog.Default())
			mux := http.NewServeMux()
			mux.HandleFunc("/oauth/register", registrationHandler.ServeClientRegistration)
			for _, token := range []string{"", "wrong-secret", test.want} {
				request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/oauth/register", strings.NewReader(`{"client_name":"fixture","redirect_uris":["http://127.0.0.1:50123/callback"],"token_endpoint_auth_method":"client_secret_basic"}`))
				request.Header.Set("Content-Type", "application/json")
				if token != "" {
					request.Header.Set("Authorization", "Bearer "+token)
				}
				response := httptest.NewRecorder()
				mux.ServeHTTP(response, request)
				status := http.StatusUnauthorized
				if token == test.want {
					status = http.StatusCreated
				}
				require.Equal(t, status, response.Code, response.Body.String())
			}
			if test.legacy != "" {
				require.Contains(t, output.String(), "DEPRECATED:")
				require.Contains(t, output.String(), "OAUTH_INITIAL_ACCESS_TOKEN")
			}
			require.NotContains(t, output.String(), "current-secret")
			require.NotContains(t, output.String(), "legacy-secret")
		})
	}
}
