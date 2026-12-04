package cmd

import (
	"log/slog"
)

// cimdPreRegisteredClientMetadataEnv is the deprecated name of
// OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS.
const cimdPreRegisteredClientMetadataEnv = "CIMD_PRE_REGISTERED_CLIENT_METADATA"

// logDeprecatedPrivateIPSettings names the deployment setting behind each
// deprecated mcp-oauth private-address field. mcp-oauth logs its own warning
// for the field.
func logDeprecatedPrivateIPSettings(logger *slog.Logger, f *oauthFlags) {
	const pinCIMD = "pin the clients in mcpKubernetes.oauth.cimd.preRegisteredClientMetadata (OAUTH_PRE_REGISTERED_CLIENT_ID_METADATA_DOCUMENTS) instead"
	if f.cimdAllowPrivateIPs {
		logger.Warn("--cimd-allow-private-ips (CIMD_ALLOW_PRIVATE_IPS, Helm mcpKubernetes.oauth.cimd.allowPrivateIPs) is deprecated and will be removed; " + pinCIMD)
	}
	if len(f.cimdPrivateIPHosts) > 0 {
		logger.Warn("--cimd-private-ip-hosts (Helm mcpKubernetes.oauth.cimd.privateIPHosts) is deprecated and will be removed; " + pinCIMD)
	}
	if f.allowPrivateIPRedirectURIs {
		logger.Warn("--allow-private-ip-redirect-uris (Helm mcpKubernetes.oauth.redirectURISecurity.allowPrivateIPRedirectURIs) is deprecated and will be removed; list the hosts in mcpKubernetes.oauth.redirectURISecurity.privateIPHosts (OAUTH_ALLOW_PRIVATE_IP_REDIRECT_URI_HOSTS) instead")
	}
}
