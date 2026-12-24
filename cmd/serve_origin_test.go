package cmd

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/giantswarm/mcp-toolkit/httpx"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/stretchr/testify/require"
)

const initializeRequest = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`

func TestStreamableHTTPHandlerOrigin(t *testing.T) {
	token := strings.Repeat("a", minAuthTokenLength)
	t.Setenv(httpx.EnvAllowedOrigins, "https://portal.example.com")
	handler, err := streamableHTTPHandler(mcpserver.NewMCPServer("fixture", "1"), "/mcp", token)
	require.NoError(t, err)

	for _, tc := range []struct {
		name   string
		origin string
		want   int
	}{
		{name: "no Origin passes", want: http.StatusOK},
		{name: "the server's own origin passes", origin: "http://example.com", want: http.StatusOK},
		{name: "a configured origin passes", origin: "https://portal.example.com", want: http.StatusOK},
		{name: "a foreign origin is refused", origin: "https://evil.example.net", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/mcp", strings.NewReader(initializeRequest))
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Accept", "application/json, text/event-stream")
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, tc.want, response.Code, response.Body.String())
		})
	}
}

func TestSSEHandlerOrigin(t *testing.T) {
	token := strings.Repeat("a", minAuthTokenLength)
	t.Setenv(httpx.EnvAllowedOrigins, "https://portal.example.com")
	handler, err := sseHandler(mcpserver.NewMCPServer("fixture", "1"), "/sse", "/message", token)
	require.NoError(t, err)

	for _, tc := range []struct {
		name   string
		origin string
		want   int
	}{
		{name: "no Origin passes", want: http.StatusBadRequest},
		{name: "a configured origin passes", origin: "https://portal.example.com", want: http.StatusBadRequest},
		{name: "a foreign origin is refused", origin: "https://evil.example.net", want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/message", strings.NewReader(initializeRequest))
			request.Header.Set("Authorization", "Bearer "+token)
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			require.Equal(t, tc.want, response.Code, response.Body.String())
		})
	}
}

func TestOriginPolicyRefusesMalformedOrigin(t *testing.T) {
	t.Setenv(httpx.EnvAllowedOrigins, "portal.example.com")
	_, err := streamableHTTPHandler(mcpserver.NewMCPServer("fixture", "1"), "/mcp", "token")
	require.ErrorContains(t, err, "MCP origin policy")
	_, err = sseHandler(mcpserver.NewMCPServer("fixture", "1"), "/sse", "/message", "token")
	require.ErrorContains(t, err, "MCP origin policy")
}
