package cmd

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestValidateTrustedSchemes tests RFC 3986 scheme validation
func TestValidateTrustedSchemes(t *testing.T) {
	tests := []struct {
		name    string
		schemes []string
		wantErr bool
		errMsg  string
	}{
		{
			name:    "empty schemes list is valid",
			schemes: nil,
			wantErr: false,
		},
		{
			name:    "valid simple scheme",
			schemes: []string{"cursor"},
			wantErr: false,
		},
		{
			name:    "valid multiple schemes",
			schemes: []string{"cursor", "vscode", "vscode-insiders"},
			wantErr: false,
		},
		{
			name:    "valid scheme with plus",
			schemes: []string{"my+scheme"},
			wantErr: false,
		},
		{
			name:    "valid scheme with period",
			schemes: []string{"my.scheme"},
			wantErr: false,
		},
		{
			name:    "valid scheme with hyphen",
			schemes: []string{"my-scheme"},
			wantErr: false,
		},
		{
			name:    "valid scheme with digits",
			schemes: []string{"scheme123"},
			wantErr: false,
		},
		{
			name:    "invalid empty scheme",
			schemes: []string{""},
			wantErr: true,
			errMsg:  "cannot be empty",
		},
		{
			name:    "invalid scheme starting with digit",
			schemes: []string{"123scheme"},
			wantErr: true,
			errMsg:  "invalid per RFC 3986",
		},
		{
			name:    "invalid scheme starting with hyphen",
			schemes: []string{"-scheme"},
			wantErr: true,
			errMsg:  "invalid per RFC 3986",
		},
		{
			name:    "invalid scheme with spaces",
			schemes: []string{"my scheme"},
			wantErr: true,
			errMsg:  "invalid per RFC 3986",
		},
		{
			name:    "invalid scheme with special characters",
			schemes: []string{"scheme@test"},
			wantErr: true,
			errMsg:  "invalid per RFC 3986",
		},
		{
			name:    "dangerous javascript scheme blocked",
			schemes: []string{"javascript"},
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "dangerous data scheme blocked",
			schemes: []string{"data"},
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "dangerous file scheme blocked",
			schemes: []string{"file"},
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "dangerous ftp scheme blocked",
			schemes: []string{"ftp"},
			wantErr: true,
			errMsg:  "not allowed",
		},
		{
			name:    "scheme too long",
			schemes: []string{"thisisaverylongschemename" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
			wantErr: true,
			errMsg:  "too long",
		},
		{
			name:    "mixed valid and invalid schemes",
			schemes: []string{"cursor", "123invalid"},
			wantErr: true,
			errMsg:  "invalid per RFC 3986",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTrustedSchemes(tt.schemes)
			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateTLSFiles(t *testing.T) {
	for _, tt := range []struct {
		name, cert, key string
		wantErr         bool
	}{
		{name: "no TLS"},
		{name: "both cert and key", cert: "/path/to/cert.pem", key: "/path/to/key.pem"},
		{name: "only cert", cert: "/path/to/cert.pem", wantErr: true},
		{name: "only key", key: "/path/to/key.pem", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTLSFiles(tt.cert, tt.key)
			if tt.wantErr {
				require.ErrorContains(t, err, "both --tls-cert-file and --tls-key-file must be provided together")
				return
			}
			require.NoError(t, err)
		})
	}
}
