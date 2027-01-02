package config

// DispatchAccountTokenFileEnvVar, DispatchGoogleAudienceEnvVar, DispatchIDTokenAccountEnvVar and
// DispatchIDTokenAudienceEnvVar name Dispatch's settings of its identity at the Envoy listener,
// one source at a time: the file of its projected Kubernetes token; the audience of the token the
// metadata server mints for its machine's own account; and the Google service account, with the
// audience, of the token IAM Credentials mints for it.
const (
	DispatchAccountTokenFileEnvVar = "ENVOY_ACCOUNT_TOKEN_FILE"
	DispatchGoogleAudienceEnvVar   = "ENVOY_ACCOUNT_GOOGLE_AUDIENCE"
	DispatchIDTokenAccountEnvVar   = "ENVOY_ACCOUNT_ID_TOKEN_ACCOUNT"
	DispatchIDTokenAudienceEnvVar  = "ENVOY_ACCOUNT_ID_TOKEN_AUDIENCE"
)
