package oauthwire

import "encoding/json"

const (
	SubjectTokenTypeRegisteredSession = "urn:envoy:params:oauth:token-type:registered-session"

	// Older verifiers refuse an unknown project scope instead of ignoring the narrowing.
	ProjectScopeDelegated = "delegated"

	DelegationActorNotADaemon        = "DELEGATION_ACTOR_NOT_A_DAEMON"
	DelegationSubjectNotRegistered   = "DELEGATION_SUBJECT_NOT_REGISTERED"
	DelegationSubjectEvidenceMissing = "DELEGATION_SUBJECT_EVIDENCE_MISSING"
	DelegationSubjectIssuerNotNamed  = "DELEGATION_SUBJECT_ISSUER_NOT_NAMED"
	DelegationSubjectAccountUnlisted = "DELEGATION_SUBJECT_ACCOUNT_UNLISTED"
	DelegationSubjectProjectMismatch = "DELEGATION_SUBJECT_PROJECT_MISMATCH"
	DelegationSubjectNameHeld        = "DELEGATION_SUBJECT_NAME_HELD"
	DelegationSubjectHeld            = "DELEGATION_SUBJECT_HELD"
	DelegationSubjectProjectUnseen   = "DELEGATION_SUBJECT_PROJECT_UNSEEN"
	DelegationSubjectSessionMismatch = "DELEGATION_SUBJECT_SESSION_MISMATCH"
	DelegationRequestInvalid         = "DELEGATION_REQUEST_INVALID"
)

// Actor retains RFC 8693's actor so a verifier can refuse a nested delegation rather than
// silently treating it as a single actor. ClientID also preserves ordinary machine-person actors.
type Actor struct {
	// Subject is the acting identity: legion-daemon:<PROJECT> for a registered-session delegation.
	Subject string `json:"sub,omitempty"`
	// ClientID is the OAuth client an ordinary machine actor was issued to; a delegation has none.
	ClientID string `json:"client_id,omitempty"`
	// Act is a further actor in the chain, passed through as the stored claim holds it. A
	// verifier refuses a delegation that carries one, whatever it holds.
	Act json.RawMessage `json:"act,omitempty"`
}
