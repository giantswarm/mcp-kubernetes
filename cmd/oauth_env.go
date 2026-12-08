package cmd

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"

	"github.com/giantswarm/mcp-oauth/oauthconfig"
)

// oauthFlags holds the deprecated OAuth flags. The OAUTH_* variables of
// mcp-oauth's oauthconfig replace them.
type oauthFlags struct {
	baseURL                            string
	provider                           string
	googleClientID                     string
	googleClientSecret                 string
	dexIssuerURL                       string
	dexClientID                        string
	dexClientSecret                    string
	dexConnectorID                     string
	dexCAFile                          string
	dexKubernetesAuthenticatorClientID string
	initialAccessToken                 string
	registrationToken                  string
	allowPublicRegistration            bool
	maxClientsPerIP                    int
	encryptionKey                      string
	storageType                        string
	valkeyURL                          string
	valkeyUsername                     string
	valkeyPassword                     string
	valkeyTLS                          bool
	valkeyKeyPrefix                    string
	valkeyDB                           int
	privateIPRedirectURIHosts          []string
	trustedPublicRegistrationSchemes   []string
	enableCIMD                         bool
	cimdPrivateIPHosts                 []string
	cimdRestrictClientMetadata         bool
	trustedAudiences                   []string

	// Settings without an OAUTH_* variable, applied to the server
	// configuration after loading.
	allowPrivateIPRedirectURIs         bool
	allowLinkLocalRedirectURIs         bool
	disableDNSValidation               bool
	disableDNSValidationStrict         bool
	disableAuthorizationTimeValidation bool
	disableStrictSchemeMatching        bool
	cimdAllowPrivateIPs                bool
	ssoAllowPrivateIPs                 bool
}

// deprecatedOAuthOption is a flag, or the environment variable that also
// sets it, whose setting the OAUTH_* variable Replacement holds.
type deprecatedOAuthOption struct {
	Flag        string
	Env         string
	Replacement string
}

// oauthEnvironment returns the OAUTH_* values that oauthconfig.SettingsFromLookup
// reads over the environment: each deprecated option's value under its
// replacement, then mcp-kubernetes's defaults. A replacement the
// environment already sets wins. A flag counts when changed on the command
// line, its environment variable when set. The second result lists the
// deprecated options in use.
func oauthEnvironment(f *oauthFlags, changed func(string) bool, lookup func(string) (string, bool)) (map[string]string, []deprecatedOAuthOption) {
	set := map[string]string{}
	var deprecated []deprecatedOAuthOption
	present := func(name string) bool {
		if _, ok := set[name]; ok {
			return true
		}
		for _, candidate := range []string{name, name + "_FILE"} {
			if v, ok := lookup(candidate); ok && v != "" {
				return true
			}
		}
		return false
	}
	value := func(name string) string {
		if v, ok := set[name]; ok {
			return v
		}
		v, _ := lookup(name)
		return v
	}
	list := func(values []string) string { return strings.Join(values, ",") }

	for _, option := range []struct {
		deprecatedOAuthOption
		flag string
	}{
		{deprecatedOAuthOption{"oauth-base-url", "", "OAUTH_ISSUER"}, f.baseURL},
		{deprecatedOAuthOption{"oauth-provider", "", "OAUTH_PROVIDER"}, f.provider},
		{deprecatedOAuthOption{"google-client-id", "GOOGLE_CLIENT_ID", "OAUTH_GOOGLE_CLIENT_ID"}, f.googleClientID},
		{deprecatedOAuthOption{"google-client-secret", "GOOGLE_CLIENT_SECRET", "OAUTH_GOOGLE_CLIENT_SECRET"}, f.googleClientSecret},
		{deprecatedOAuthOption{"dex-issuer-url", "DEX_ISSUER_URL", "OAUTH_DEX_ISSUER_URL"}, f.dexIssuerURL},
		{deprecatedOAuthOption{"dex-client-id", "DEX_CLIENT_ID", "OAUTH_DEX_CLIENT_ID"}, f.dexClientID},
		{deprecatedOAuthOption{"dex-client-secret", "DEX_CLIENT_SECRET", "OAUTH_DEX_CLIENT_SECRET"}, f.dexClientSecret},
		{deprecatedOAuthOption{"dex-connector-id", "DEX_CONNECTOR_ID", "OAUTH_DEX_CONNECTOR_ID"}, f.dexConnectorID},
		{deprecatedOAuthOption{"dex-ca-file", "DEX_CA_FILE", "OAUTH_DEX_CA_FILE"}, f.dexCAFile},
		{deprecatedOAuthOption{"dex-k8s-authenticator-client-id", "DEX_K8S_AUTHENTICATOR_CLIENT_ID", "OAUTH_DEX_AUDIENCES"}, f.dexKubernetesAuthenticatorClientID},
		{deprecatedOAuthOption{"initial-access-token", "", "OAUTH_INITIAL_ACCESS_TOKEN"}, f.initialAccessToken},
		{deprecatedOAuthOption{"registration-token", "REGISTRATION_TOKEN", "OAUTH_INITIAL_ACCESS_TOKEN"}, f.registrationToken},
		{deprecatedOAuthOption{"allow-public-registration", "", "OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION"}, strconv.FormatBool(f.allowPublicRegistration)},
		{deprecatedOAuthOption{"max-clients-per-ip", "", "OAUTH_MAX_CLIENTS_PER_IP"}, strconv.Itoa(f.maxClientsPerIP)},
		{deprecatedOAuthOption{"oauth-encryption-key", "", "OAUTH_ENCRYPTION_KEY"}, f.encryptionKey},
		{deprecatedOAuthOption{"oauth-storage-type", "OAUTH_STORAGE_TYPE", "OAUTH_STORAGE_BACKEND"}, f.storageType},
		{deprecatedOAuthOption{"valkey-url", "VALKEY_URL", "OAUTH_VALKEY_ADDR"}, f.valkeyURL},
		{deprecatedOAuthOption{"valkey-username", "VALKEY_USERNAME", "OAUTH_VALKEY_USERNAME"}, f.valkeyUsername},
		{deprecatedOAuthOption{"valkey-password", "VALKEY_PASSWORD", "OAUTH_VALKEY_PASSWORD"}, f.valkeyPassword},
		{deprecatedOAuthOption{"valkey-tls", "VALKEY_TLS_ENABLED", "OAUTH_VALKEY_TLS"}, strconv.FormatBool(f.valkeyTLS)},
		{deprecatedOAuthOption{"valkey-key-prefix", "VALKEY_KEY_PREFIX", "OAUTH_VALKEY_KEY_PREFIX"}, f.valkeyKeyPrefix},
		{deprecatedOAuthOption{"valkey-db", "VALKEY_DB", "OAUTH_VALKEY_DB"}, strconv.Itoa(f.valkeyDB)},
		{deprecatedOAuthOption{"private-ip-redirect-uri-hosts", "", "OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS"}, list(f.privateIPRedirectURIHosts)},
		{deprecatedOAuthOption{"trusted-public-registration-schemes", "", "OAUTH_TRUSTED_REDIRECT_SCHEMES"}, list(f.trustedPublicRegistrationSchemes)},
		{deprecatedOAuthOption{"enable-cimd", "ENABLE_CIMD", "OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS"}, strconv.FormatBool(f.enableCIMD)},
		{deprecatedOAuthOption{"cimd-private-ip-hosts", "", "OAUTH_ALLOW_PRIVATE_IP_CLIENT_METADATA_HOSTS"}, list(f.cimdPrivateIPHosts)},
		{deprecatedOAuthOption{"cimd-restrict-client-metadata", "CIMD_RESTRICT_CLIENT_METADATA", "OAUTH_RESTRICT_CLIENT_METADATA"}, strconv.FormatBool(f.cimdRestrictClientMetadata)},
		{deprecatedOAuthOption{"", cimdPreRegisteredClientMetadataEnv, "OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS"}, ""},
		{deprecatedOAuthOption{"oauth-trusted-audiences", "", "OAUTH_TRUSTED_AUDIENCES"}, list(f.trustedAudiences)},
	} {
		var v string
		switch {
		case option.Flag != "" && changed(option.Flag):
			v = option.flag
		case option.Env != "":
			v, _ = lookup(option.Env)
		}
		if v == "" || v == value(option.Replacement) {
			continue
		}
		deprecated = append(deprecated, option.deprecatedOAuthOption)
		if !present(option.Replacement) {
			set[option.Replacement] = v
		}
	}

	if !present("OAUTH_PROVIDER") {
		set["OAUTH_PROVIDER"] = OAuthProviderDex
	}
	if !present("OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS") {
		set["OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS"] = "true"
	}
	if issuer := value("OAUTH_ISSUER"); value("OAUTH_PROVIDER") == OAuthProviderGoogle && issuer != "" && !present("OAUTH_GOOGLE_REDIRECT_URL") {
		set["OAUTH_GOOGLE_REDIRECT_URL"] = strings.TrimRight(issuer, "/") + "/oauth/callback"
	}
	return set, deprecated
}

// loadOAuthSettings reads mcp-oauth's settings from the OAUTH_* variables,
// with the values that deprecated options and mcp-kubernetes's defaults
// supply laid over the environment, and applies the settings that have no
// OAUTH_* variable.
func loadOAuthSettings(f *oauthFlags, changed func(string) bool, log *slog.Logger) (oauthconfig.Settings, error) {
	set, deprecated := oauthEnvironment(f, changed, os.LookupEnv)
	for _, option := range deprecated {
		source := "--" + option.Flag
		switch {
		case option.Flag == "":
			source = option.Env
		case option.Env != "":
			source += " (" + option.Env + ")"
		}
		log.Warn(source+" is deprecated: set "+option.Replacement,
			"replacement", option.Replacement)
	}
	lookup := func(name string) (string, bool) {
		if value, ok := set[name]; ok {
			return value, true
		}
		return os.LookupEnv(name)
	}
	settings, err := oauthconfig.SettingsFromLookup("OAUTH_", lookup)
	if err != nil {
		return oauthconfig.Settings{}, err
	}
	// GitHub issues no ID token, which --downstream-oauth presents to Kubernetes.
	if settings.GitHub != nil {
		return oauthconfig.Settings{}, errors.New("OAUTH_PROVIDER=github is not supported: use dex or google, which issue OpenID Connect ID tokens")
	}

	serverConfig := settings.Server
	serverConfig.AllowPrivateIPRedirectURIs = f.allowPrivateIPRedirectURIs //nolint:staticcheck // SA1019: kept for the deprecated --allow-private-ip-redirect-uris.
	serverConfig.AllowLinkLocalRedirectURIs = f.allowLinkLocalRedirectURIs
	serverConfig.DisableDNSValidation = f.disableDNSValidation
	serverConfig.DisableDNSValidationStrict = f.disableDNSValidationStrict
	serverConfig.DisableAuthorizationTimeValidation = f.disableAuthorizationTimeValidation
	serverConfig.DisableStrictSchemeMatching = f.disableStrictSchemeMatching
	serverConfig.AllowPrivateIPClientMetadata = f.cimdAllowPrivateIPs //nolint:staticcheck // SA1019: kept for the deprecated --cimd-allow-private-ips.
	serverConfig.AllowPrivateIPJWKS = f.ssoAllowPrivateIPs            //nolint:staticcheck // SA1019: kept for --sso-allow-private-ips.

	if err := validateTrustedSchemes(serverConfig.TrustedPublicRegistrationSchemes); err != nil {
		return oauthconfig.Settings{}, fmt.Errorf("invalid trusted public registration scheme: %w", err)
	}
	if !serverConfig.AllowPublicClientRegistration && serverConfig.InitialAccessToken == "" &&
		len(serverConfig.TrustedPublicRegistrationSchemes) == 0 && !serverConfig.EnableClientIDMetadataDocuments &&
		len(serverConfig.PreRegisteredClients) == 0 {
		return oauthconfig.Settings{}, errors.New("OAUTH_INITIAL_ACCESS_TOKEN is required when public registration is disabled, " +
			"no trusted schemes or pre-registered clients are configured, and Client ID Metadata Documents are disabled. " +
			"Set OAUTH_INITIAL_ACCESS_TOKEN, OAUTH_ALLOW_PUBLIC_CLIENT_REGISTRATION, OAUTH_TRUSTED_REDIRECT_SCHEMES or OAUTH_PRE_REGISTERED_CLIENTS, " +
			"or enable OAUTH_ENABLE_CLIENT_ID_METADATA_DOCUMENTS")
	}
	return settings, nil
}
