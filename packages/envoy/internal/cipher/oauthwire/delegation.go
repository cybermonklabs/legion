package oauthwire

const (
	SubjectTokenTypeRegisteredSession = "urn:envoy:params:oauth:token-type:registered-session"

	// Older verifiers refuse an unknown project scope instead of ignoring the narrowing.
	ProjectScopeDelegated = "delegated"

	DelegationActorNotADaemon        = "DELEGATION_ACTOR_NOT_A_DAEMON"
	DelegationSubjectNotRegistered   = "DELEGATION_SUBJECT_NOT_REGISTERED"
	DelegationSubjectEvidenceMissing = "DELEGATION_SUBJECT_EVIDENCE_MISSING"
	DelegationSubjectAccountUnlisted = "DELEGATION_SUBJECT_ACCOUNT_UNLISTED"
	DelegationSubjectProjectMismatch = "DELEGATION_SUBJECT_PROJECT_MISMATCH"
	DelegationSubjectNameHeld        = "DELEGATION_SUBJECT_NAME_HELD"
	DelegationRequestInvalid         = "DELEGATION_REQUEST_INVALID"
)

// Actor retains RFC 8693's actor chain so a verifier can refuse a nested delegation rather than
// silently treating it as a single actor. ClientID also preserves ordinary machine-person actors.
type Actor struct {
	Subject  string `json:"sub,omitempty"`
	ClientID string `json:"client_id,omitempty"`
	Act      *Actor `json:"act,omitempty"`
}
