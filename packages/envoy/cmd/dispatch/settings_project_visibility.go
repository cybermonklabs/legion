package main

const (
	projectVisibilityReadersSetting = "DISPATCH_PROJECT_VISIBILITY_READERS"
	projectVisibilitySocketSetting  = "DISPATCH_PROJECT_VISIBILITY_SOCKET"
	oidcSTSIssuersSetting           = "DISPATCH_OIDC_STS_ISSUERS"
	oidcIssuerSocketsSetting        = "DISPATCH_OIDC_ISSUER_SOCKETS"
)

var _ = declareSettingGroup(settingGroup{
	Order: 71,
	Settings: []setting{
		{Name: projectVisibilityReadersSetting, Required: "no", Default: "no caller may classify public visibility",
			Description: "Comma-separated <subject>=<issuer name> entries allowed to read only GET /api/v2/projects/{key}/public-visibility, with no query. Nonempty entries require named DISPATCH_OIDC_ISSUER values and DISPATCH_OIDC_AUDIENCE=envoy-dispatch. For an issuer explicitly named in DISPATCH_OIDC_STS_ISSUERS, the principal is its verified stable IAM role ARN instead of sub. This list grants no membership, person, content or privacy acknowledgement access. Missing, preparing and private projects all answer private; database failures are errors."},
		{Name: oidcSTSIssuersSetting, Required: "no", Default: "all visibility readers match their JWT subject",
			Description: "Comma-separated existing nonempty DISPATCH_OIDC_ISSUER aliases whose visibility-reader entries match a verified STS principal_id role ARN. Unknown, duplicate and unnamed aliases refuse startup. Other service-account lists still match the actual JWT subject."},
		{Name: oidcIssuerSocketsSetting, Required: "no", Default: "normal issuer HTTP transport",
			Description: "Comma-separated <issuer name>=<absolute Unix socket path> entries for named DISPATCH_OIDC_ISSUER values. Unknown, duplicate and unnamed aliases refuse startup. Discovery and every JWKS refresh for that exact issuer use only its socket, with normal issuer, audience, signature and expiry verification and no proxy, redirect or TCP fallback."},
		{Name: projectVisibilitySocketSetting, Required: "no", Default: "no additional listener",
			Description: "Absolute protected Unix socket path for an additional listener in this Dispatch process. It exposes only the authenticated public-visibility GET through the same verifier and handler, never the browser router. Requires nonempty DISPATCH_PROJECT_VISIBILITY_READERS. Dispatch refuses symlinks, non-socket replacements and unsafe parent ownership or write permissions; the socket is mode 0660 and inherits its protected directory's group."},
	},
})
