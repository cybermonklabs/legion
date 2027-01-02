package credentialrequests

import (
	"time"

	"github.com/sjawhar/envoy/cipherwire"
)

// CredentialRequestV2 is one request in the caller's list, and the one that a look-up by its code finds.
// Its members are named here and not taken from the broker's own type, so a member that the broker adds
// reaches no caller of Dispatch before it stands here.
type CredentialRequestV2 struct {
	RecordID       string                       `json:"record_id"`
	Kind           string                       `json:"kind" doc:"agent_secret for a secret request, launcher_credential for a machine login or a Dispatch sign-in, and person_signin_approve for a box sign-in, which the list never holds."`
	Identifiers    []string                     `json:"identifiers" doc:"The secrets that a secret request asks for, or the machine that logs in. Empty for a box sign-in."`
	RequestedAt    time.Time                    `json:"requested_at"`
	Session        cipherwire.RecordSessionResp `json:"session" doc:"The session that the request names, and the one that its enrollment named. Both are null for a login."`
	ApproveURL     string                       `json:"approve_url,omitempty" doc:"The broker's own page, where a secret request is decided. Absent for every request that is decided by its code, and from a broker that serves no page."`
	State          string                       `json:"state,omitempty" enum:"pending,expired,approved,denied,cancelled,revoked" doc:"The list holds pending and expired alone. Absent from a broker that is older than the field, whose requests are all pending."`
	ExpiresAt      time.Time                    `json:"expires_at,omitzero" doc:"When the request expires, or expired, undecided. Absent from a broker that is older than the field."`
	DispatchScopes *[]string                    `json:"dispatch_scopes" doc:"The Dispatch scopes that a Dispatch sign-in asks for, none or more. Null for every other request."`
	Reason         string                       `json:"reason" doc:"What the session or the tool that asks says that the request is for, as it said it."`
	Login          *CredentialRequestLoginV2    `json:"login" doc:"What the broker tells of a login to a caller that has its code. Null on each row of the list."`
}

// CredentialRequestLoginV2 is what only the holder of a login's code reads of it.
type CredentialRequestLoginV2 struct {
	Approver        string                       `json:"approver" doc:"The one login that may decide the request, or anyone for a service's machine login."`
	MachineAccount  *string                      `json:"machine_account" doc:"The Google account of the machine, for a box sign-in alone."`
	Thumbprint      *string                      `json:"thumbprint" doc:"The RFC 7638 thumbprint of the box's key, for a box sign-in alone."`
	Service         *string                      `json:"service" doc:"The service that a machine login logs in. Null where it logs in a person's machine."`
	LifetimeSeconds *int                         `json:"lifetime_seconds" doc:"How long the credential lasts once the login is approved. Null where an approval makes none."`
	RulesVersion    string                       `json:"rules_version" doc:"The version of the secret policy when the login was asked for, or decided."`
	Decided         *CredentialRequestDecisionV2 `json:"decided" doc:"Null while nobody has decided the login."`
}

type CredentialRequestDecisionV2 struct {
	Event        string    `json:"event" enum:"approved,denied,expired,cancelled,revoked"`
	At           time.Time `json:"at"`
	CredentialID *string   `json:"credential_id" doc:"The machine credential that an approval made. Null for every other end."`
}
