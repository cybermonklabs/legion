package oauthwire

const (
	ConnectionProofMethod = "CONNECT"
	ConnectionProofTarget = "nats:connect"
)

// ManagedPodProofHeader carries current Pod proof alongside an existing broker credential.
const ManagedPodProofHeader = "Cipher-Managed-Pod-Token"
