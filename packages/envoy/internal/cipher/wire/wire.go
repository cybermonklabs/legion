package wire

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const RequestDeadline = 45 * time.Second

const RequestWriteMargin = 15 * time.Second

const HeaderApproverBrowser = "Dispatch-Approver-Browser"

const ReleaseDeadline = 25 * time.Second

const RelayedDeadline = 4 * time.Second

const OAuthDeadline = 8 * time.Second

// LossesDeadline is longer than RelayedDeadline since a note of lost access can wait for the trades of
// its names, and one that is cut off starts from the beginning.
const LossesDeadline = 15 * time.Second

// CallerMargin is how far below the timeout of each of its callers a bounded route must end: the
// time the broker's failure needs to reach a caller that is still waiting, on a loaded pod and
// across the network between them. The broker's tests hold each bound above to it, and
// Dispatch's tests hold its broker client's window to RelayedDeadline plus it.
const CallerMargin = time.Second

// PendingEntry is one undecided record in GET /v1/pending's answer: one a decision may still
// settle, or one whose deadline passed before anybody decided it.
type PendingEntry struct {
	// The credential-request record's id, which the approval page and the machine login's approve
	// and deny routes take.
	RecordID string `json:"record_id"`
	// "agent_secret" (a secret request) or "launcher_credential" (a machine login).
	Kind string `json:"kind"`
	// The secrets a secret request asks for, or the machine a machine login names.
	Identifiers []string `json:"identifiers"`
	// When it was asked.
	RequestedAt time.Time `json:"requested_at"`
	// The session this request names, read independently of each other; see
	// RecordSessionResp, this row's exact shape here too.
	Session RecordSessionResp `json:"session"`
	// A secret request's page on the broker, <BROKER_PUBLIC_URL>/approve/<record>, where a person
	// signed in to the broker decides it; absent for a machine login, which is decided with its
	// typed code, and on a broker with BROKER_SIGNIN=off, which serves no page. An expired row
	// carries it too, and that page shows the request expired, with nothing left to decide; the
	// Inbox and `dispatch inbox` link no expired row to it.
	ApproveURL string `json:"approve_url,omitempty"`
	// "pending" for a record a decision may still settle, and "expired" for one whose deadline
	// passed before anybody decided it, which every decision refuses and which a list asking for
	// ?state=expired holds until somebody dismisses it (POST
	// /v1/credential-requests/{record}/dismiss). A broker from before records had a state sends
	// none, and a reader takes a row with no state as pending.
	State string `json:"state,omitempty" enum:"pending,expired"`
	// The record's deadline: a secret request's own expiry, the moment its decision compares
	// with, and a machine login's. A broker from before records had a state sends none.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// The Dispatch scopes a Dispatch sign-in asks for, none or more: the actions of its launcher
	// credential detail, which the broker stores with the record when the sign-in opens, so a row
	// says it is a sign-in in every state, an expired one included. Null for a machine login and
	// for a secret request. A broker from before Dispatch sign-ins sends none.
	DispatchScopes *[]string `json:"dispatch_scopes"`
	// The reason the record's request object signed, verbatim: what the session or tool that asks
	// says it is for. "" when it signed none. A broker from before this field sends none.
	Reason string `json:"reason"`
}

// PendingResponse is GET /v1/pending's answer to a caller that asks for no page, the whole list.
type PendingResponse struct {
	// The undecided records the named person decides. With no ?state=, every record still
	// pending by what is stored, newest first, an overdue one included until the expiry sweep
	// ends it; with ?state=, the records of the states asked for, the pending ones first and the
	// expired ones nobody has dismissed after them, each newest first.
	Pending []PendingEntry `json:"pending"`
}

// PendingPageResponse is GET /v1/pending's answer with what a page of it (?limit=) adds. It is a type
// beside PendingResponse because Dispatch declares that one as the answer of a route of its own, which
// has no pages.
type PendingPageResponse struct {
	// The undecided records the named person decides. With no ?state=, every record still
	// pending by what is stored, newest first, an overdue one included until the expiry sweep
	// ends it; with ?state=, the records of the states asked for, the pending ones first and the
	// expired ones nobody has dismissed after them, each newest first. A page (?limit=) holds the
	// records of the states asked for in one order, by requested_at and then record_id: newest
	// first, or oldest first with ?sort=requested_at.
	Pending []PendingEntry `json:"pending"`
	// What to send as ?after= for the next page, beside the same ?state= and ?sort=, on a page that
	// is not the last. A page can hold fewer records than its limit and still name a next one,
	// since the records the named person may not see are left out of it; it is empty only where no
	// record follows.
	NextAfter string `json:"next_after,omitempty"`
}

// PendingCountResponse is GET /v1/pending/count's answer.
type PendingCountResponse struct {
	// How many records GET /v1/pending lists for the named person in the states asked for, or, with
	// no ?state=, how many they can still decide, which are those of ?state=pending.
	Pending int `json:"pending"`
}

// DismissResponse is what POST /v1/credential-requests/{record}/dismiss answers: the record's one
// dismissal, the one this call made or, for a record dismissed already, the earlier one, whose
// values a second dismissal answers unchanged.
type DismissResponse struct {
	// The dismissed record's id.
	RecordID string `json:"record_id"`
	// Who dismissed it: the canonical login of the person whose dismissal took it off every list,
	// or "broker" for a record that had already left the lists, expired, when the broker began
	// keeping dismissals (store migration 0033).
	DismissedBy string `json:"dismissed_by"`
	// When it was dismissed.
	DismissedAt time.Time `json:"dismissed_at"`
}

// ApproverGrantResp is one grant in GET /v1/grants?approver=<login>: a live grant, on any session,
// whose recorded approver is the login or a group that lists the login, or a live grant of a
// session that acts for the login now, automatic or approved. The list holds no other grant. It is
// not the set of grants the login may revoke by id: the revoke route decides that by its own rule.
type ApproverGrantResp struct {
	// The grant's id, which the revoke route takes.
	GrantID string `json:"grant_id"`
	// How the session got it: "automatic" (the policy gave it without asking) or "approval".
	// GrantsForApprover writes one of the two (machine_read.go, policy.Automatic and
	// policy.Approval), so it is a closed set.
	Granted string `json:"granted" enum:"automatic,approval"`
	// The credential-request record its approval rests on; null for an automatic grant.
	RecordID *string `json:"record_id"`
	// The session holding it.
	Enrollment RecordEnrollmentResp `json:"enrollment"`
	// The secrets it covers.
	Names []string `json:"names"`
	// The grant's recorded approver: a person's login, a group as "group:<address>", or "anyone";
	// null for an automatic grant. For a grant the model judge approved it is the record's own
	// approver — the owner, a group, or "anyone" for a shared secret — in whose stead the judge
	// decided. The revoke rule reads it (requests.Machine.RevokeByApprover's mayRevoke), and so does
	// the grant list, which lists a grant to the person or group members it names but never through
	// "anyone". Who decided it is DecidedBy, which for a judged grant is the judge and not this
	// approver.
	Approver *string `json:"approver"`
	// Who decided the request this grant rests on (requests.decided_by): the approving person's
	// own login, or "judge:<model id>" where the model judge approved it. Null for an automatic
	// grant, which nobody decided. A page that says who decided a grant says this, so that a
	// judged grant names the judge rather than a person who never saw the request.
	DecidedBy *string `json:"decided_by"`
	// When it expires; null for a grant that lasts until its session ends.
	ExpiresAt *time.Time `json:"expires_at"`
	// When it was granted.
	CreatedAt time.Time `json:"created_at"`
}

// ApproverGrantsResponse is GET /v1/grants's answer.
type ApproverGrantsResponse struct {
	// The named person's live grants, newest first: each one whose recorded approver is the person
	// or a group that lists them, and each one of a session that acts for them now.
	Grants []ApproverGrantResp `json:"grants"`
}

// LauncherCredentialResp is one machine login in GET /v1/launcher-credentials?approver=<email> and
// GET /v1/operator/machines.
type LauncherCredentialResp struct {
	// The launcher credential's id, which the revoke route takes.
	CredentialID string `json:"credential_id"`
	// The machine's host name, as a person's machine login named it; for a token login, its
	// ServiceAccount's <namespace>/<name>, or a machine's <project>/<zone>/<instance name>.
	Host string `json:"host"`
	// The service a service's login is for (legion-daemon), whose sessions are its pods, the
	// login service of a person's pod login, or the fleet a machine belongs to; null for a
	// person's own machine.
	Service *string `json:"service"`
	// What a token login proved: its ServiceAccount
	// (system:serviceaccount:<namespace>:<name>), or a machine as the token exchange names it
	// (google.MachineSubject); null for every login a person approved.
	Subject *string `json:"subject"`
	// For a person's pod login, the person it acts for. A person's pod login is the token login
	// of a pod that acts for a person: one whose Kubernetes ServiceAccount BROKER_POD_OPERATORS
	// maps to a person, and this is that person as the setting maps the account now; or one of a
	// role namespace of BROKER_PERSON_ROSTER_GROUPS, and this is the person its owner label named
	// at its login. Only that person lists and revokes the login.
	// Null for every other login, a service's and a person's own machine's among them.
	Person *string `json:"person"`
	// The login of the person who approved the login (anyone signed in may have approved a service's
	// login before token logins); "" for every token login, a service's and a person's pod login
	// among them, which no person approves.
	ApprovedBy string `json:"approved_by"`
	// When the login was approved, or a token login's first login.
	IssuedAt time.Time `json:"issued_at"`
	// When the credential expires. Each refresh of a person's device login moves it to
	// BROKER_LAUNCHER_CREDENTIAL_SECONDS from then; a login through the earlier route never
	// refreshes; a token login moves it later at each login, at most an hour away.
	ExpiresAt time.Time `json:"expires_at"`
	// True once expires_at has passed: the login enrolls nothing more, but sessions it enrolled
	// still run (each renews with its own key), and revoking it ends them.
	Expired bool `json:"expired"`
	// The Dispatch scopes a Dispatch sign-in's person approved, none or more: a device login
	// approved for Dispatch alone, which enrolls no session and reads no secret
	// (oauthwire.ScopeDispatch). Written once when its credential is minted and never changed.
	// Null for every other login.
	DispatchScopes *[]string `json:"dispatch_scopes"`
	// The reason the login's request object signed, so a person tells several logins of one host
	// apart; "" when it signed none, and for every token login, which signs no request object. A
	// broker from before this field sends none.
	Reason string `json:"reason"`
}

// LauncherCredentialsResponse is GET /v1/launcher-credentials's and GET /v1/operator/machines's
// answer.
type LauncherCredentialsResponse struct {
	// The machine logins that are not revoked and are either unexpired or expired with a session
	// still running, newest first: every service's, the named person's own machines' and that
	// person's pod logins on Dispatch's page; the calling operator's own machines' and pod logins
	// alone on the operator route. A person's pod login is on its person's list alone.
	Credentials []LauncherCredentialResp `json:"credentials"`
}

// PersonSignInResp is one live sign-in in GET /v1/person-signins?person=<email>.
type PersonSignInResp struct {
	// The sign-in's id, which the revoke route takes.
	SignInID string `json:"signin_id"`
	// The Google account of the machine the person signed in on, as BROKER_VM_SERVICES lists it:
	// the fleet's account, which is what names the box on the person's own list.
	Machine string `json:"machine"`
	// The RFC 7638 thumbprint of the box key the sign-in is bound to, which is what tells this
	// sign-in from the person's others on the same fleet. It is public: it is what the box's
	// DPoP proofs already carry.
	Thumbprint string `json:"thumbprint"`
	// When the person first signed in on that box.
	CreatedAt time.Time `json:"created_at"`
	// When that box last traded a token under this sign-in.
	LastUsedAt time.Time `json:"last_used_at"`
	// Whether the person confirmed Dispatch's approve scope for this sign-in.
	Approve bool `json:"approve"`
}

// PersonSignInsResponse is GET /v1/person-signins's answer.
type PersonSignInsResponse struct {
	// The named person's live sign-ins, newest first: one per box key they signed in with and
	// have not revoked. A revoked sign-in is not listed, and neither is anyone else's.
	SignIns []PersonSignInResp `json:"signins"`
}

// PersonSignInRevokedResponse is POST /v1/person-signins/{id}/revoke's answer.
type PersonSignInRevokedResponse struct {
	// Always "revoked": the sign-in no longer trades, whether this call ended it or an earlier
	// one did.
	State string `json:"state"`
	// How many of that person's live access tokens this call ended with it, the ones minted on
	// that box under that sign-in. It is 0 for a sign-in revoked already, and for one whose
	// tokens had all expired.
	TokensEnded int `json:"tokens_ended"`
}

// RevokePersonSubjectRequest is POST /v1/person-subjects/revoke's body: Dispatch tells the broker
// that one Google account no longer holds an address, which another account holds now. Every field
// is required, and Subject differs from HolderSubject.
type RevokePersonSubjectRequest struct {
	// The address, a login as record.CanonicalLogin spells it.
	Person string `json:"person"`
	// The identity provider both accounts are of, as oidc.CanonicalIssuer spells it.
	Issuer string `json:"issuer"`
	// The `sub` of the account that no longer holds the address: every credential it holds under
	// the address ends, and the broker refuses it any new one.
	Subject string `json:"subject"`
	// The `sub` of the account that holds the address now, which keeps every credential it holds
	// and which the broker no longer refuses if an earlier revocation named it.
	HolderSubject string `json:"holder_subject"`
	// The address's session generation at Dispatch once the replacing sign-in committed (Dispatch's
	// user_sessions.generation, which every recording of an account moves): the broker refuses a
	// machine-login approval whose approver_session_generation is lower, since Dispatch checked
	// that approver before this replacement, and answers a revoke below the greatest generation it
	// applied at the address superseded. Required: the broker answers 400
	// SESSION_GENERATION_REQUIRED without it. It is a pointer so that a body that leaves it out is
	// told from one carrying 0. The route and the field came in one change, so no caller sends the
	// route without it.
	SessionGeneration *int64 `json:"session_generation,omitempty"`
}

// PersonSubjectRevokedResponse is POST /v1/person-subjects/revoke's answer.
type PersonSubjectRevokedResponse struct {
	// PersonSubjectRevoked: the replaced account holds no credential and no approval-page session
	// under the address, and the broker refuses it any new one, whether this call or an earlier one
	// ended them. PersonSubjectSuperseded: the revoke carried a session generation below the
	// greatest one a revoke the broker applied at the address carried (SupersededBy), so a later
	// replacement at the address has been applied since, and this one changed nothing; its caller
	// can tell from it that its own generations for the address are below the broker's. The
	// broker's migration 0047 says how such a revoke can arrive.
	State string `json:"state" enum:"revoked,superseded"`
	// The greatest session generation a revoke the broker applied at the address carried, which is
	// above this revoke's; given with PersonSubjectSuperseded alone.
	SupersededBy *int64 `json:"superseded_by,omitempty"`
	// How many of the replaced account's sign-ins on a machine this call ended; 0 for a repeat
	// and for a superseded revoke.
	SignIns int `json:"signins"`
	// How many of the replaced account's own machines' logins this call ended; 0 for a repeat and
	// for a superseded revoke.
	MachineLogins int `json:"machine_logins"`
	// How many live access tokens those revokes ended with them.
	TokensEnded int `json:"tokens_ended"`
	// How many of the replaced account's sessions on the broker's own approval page this call
	// ended; 0 for a repeat and for a superseded revoke.
	ApprovalSessions int `json:"approval_sessions"`
}

const (
	PersonSubjectRevoked    = "revoked"
	PersonSubjectSuperseded = "superseded"
)

// RecordSessionResp is a credential request's two possibly-differing session ids, read
// independently: Enrollment is the id the requesting session's own enrollment
// stated when it enrolled, Request is the id the request itself stated as an unsigned override
// in its body. Either is null when that id was never set; a machine login (which has no request
// row and no requesting enrollment) always answers both null, so every record POST
// /v1/machine-logins/lookup answers carries two nulls. GET /v1/pending's own
// PendingEntry.Session carries this same shape, where a secret request's row names the ids it
// has.
type RecordSessionResp struct {
	// The id the request itself stated as an unsigned override in its body; null when it named
	// none.
	Request *string `json:"request"`
	// The id the requesting session's own enrollment stated when it enrolled; null when it named
	// none, or for a machine login, which has no requesting enrollment at all.
	Enrollment *string `json:"enrollment"`
}

// RecordEnrollmentResp is a record's or a grant's requesting enrollment. Slot is a pod
// enrollment's slot, one of several independent identities in one pod, and null for every
// enrollment without one.
type RecordEnrollmentResp struct {
	// "session" (an agent session on a machine its person logged in) or "pod".
	Kind string `json:"kind"`
	// The session's runtime: whatever names the session on its machine (the helper's
	// host:pid:start time, a container's id), or a pod's UID.
	RuntimeID string `json:"runtime_id"`
	// The person the session runs for. On a record it is as the enrollment row held it when the
	// request was made: for a pod, the person that a person's pod login (enroll.Service.PersonPodLogin)
	// carried when it enrolled the pod, and empty for any other pod. On a grant list (GET
	// /v1/grants and GET /v1/operator/grants) it is the person the enrollment acts for now, as the
	// broker decides it (requests' operatorOf): empty for a person's pod that BROKER_POD_OPERATORS
	// no longer maps.
	Operator string `json:"operator"`
	// The pod slot it holds; null for every enrollment without one.
	Slot *string `json:"slot"`
}

// RecordDecisionResp is a decided record's terminal event. CredentialID is null unless the
// decision minted a launcher credential: an agent_secret record's approval names none.
type RecordDecisionResp struct {
	// "approved", "denied", "expired" or "cancelled".
	Event string `json:"event"`
	// When it was decided.
	At time.Time `json:"at"`
	// The machine credential an approved machine login minted; null otherwise.
	CredentialID *string `json:"credential_id"`
}

const KindPersonSignInApprove = "person_signin_approve"

// RecordResponse is a credential-request record as POST /v1/machine-logins/lookup answers it.
type RecordResponse struct {
	// The record's id: the SHA-256 of its text, or a random id for a box-approve request.
	RecordID string `json:"record_id"`
	// "agent_secret" (a secret request), "launcher_credential" (a machine login or Dispatch
	// sign-in), or "person_signin_approve" (a box-approve request).
	Kind string `json:"kind"`
	// "pending", or how it ended: "approved", "denied", "expired", "cancelled" or "revoked".
	State string `json:"state"`
	// The one login that may decide it, or "anyone": any signed-in person may decide a request
	// for a shared human-tier secret, and may deny a service's machine login (which only a broker
	// before token logins opened, and which nobody approves any more), whatever person it names.
	Approver string `json:"approver"`
	// The Google account of the machine for a box-approve request; null for every other kind.
	MachineAccount *string `json:"machine_account"`
	// The box key's RFC 7638 thumbprint for a box-approve request; null for every other kind.
	Thumbprint *string `json:"thumbprint"`
	// The session asking; null for a machine login or box-approve request.
	Enrollment *RecordEnrollmentResp `json:"enrollment"`
	// The session this record names, read independently of each other; null fields where that id
	// was never set.
	Session RecordSessionResp `json:"session"`
	// The secrets asked for, or the machine logging in. Empty for a box-approve request.
	Identifiers []string `json:"identifiers"`
	// The service a machine login is for, when it logs a service in rather than a person's
	// machine; null otherwise.
	Service *string `json:"service"`
	// The Dispatch scopes a Dispatch sign-in asked for, none or more, which the person approves
	// some or all of (oauthwire.ScopeDispatch): always the scopes asked, in every state, also once
	// it is decided, expired or its device code is gone, since the broker stores them with the
	// record. The scopes its person approved are its machine login's
	// (LauncherCredentialResp.DispatchScopes). Null for a machine login, a secret request, and a
	// box-approve request.
	DispatchScopes *[]string `json:"dispatch_scopes"`
	// The reason the session gave, verbatim.
	Reason string `json:"reason"`
	// How many seconds the grant or credential lasts once approved; null for a grant that lasts
	// until its session ends or when the decision creates no credential, as for a box-approve
	// request. A machine login's credential always names one.
	LifetimeSeconds *int `json:"lifetime_seconds"`
	// The version of the secret policy it was decided under (the SHA-256 of every agent secret's
	// name, owner, tier and ARN); for a machine login, the version current when it was asked.
	RulesVersion string `json:"rules_version"`
	// When it expires undecided.
	ExpiresAt time.Time `json:"expires_at"`
	// When it was asked.
	RequestedAt time.Time `json:"requested_at"`
	// How it was decided; null while nobody has decided it: while it is pending, and while it is
	// expired before the expiry sweep records its expiry. A box-approve request has a decision
	// only if it was approved or denied, never for expiry or revocation.
	Decided *RecordDecisionResp `json:"decided"`
}

// DecisionResponse is what a machine login's approval answers.
type DecisionResponse struct {
	// The machine credential the approval minted.
	CredentialID *string `json:"credential_id"`
	// "approved": decideMachineLogin writes this body for an approval alone
	// (handlers_ui_records.go), and a denial answers StateResponse instead.
	State string `json:"state" enum:"approved"`
}

// StateResponse is what a denial, a cancel or a revoke answers.
type StateResponse struct {
	// The state the call left the request, record or grant in: "denied", "cancelled" or
	// "revoked". Every writer of this body states one of the three as a literal (a denial, a
	// cancel, a grant's revoke and a launcher credential's).
	State string `json:"state" enum:"denied,cancelled,revoked"`
}

// MachineLookupRequest is the body POST /v1/machine-logins/lookup takes, which Dispatch relays
// to the broker unparsed (its own POST /api/v1/credential-requests/machine-lookup).
type MachineLookupRequest struct {
	// The XXXX-XXXX confirmation code the machine shows, as the approver typed it.
	Code string `json:"code" required:"true"`
}

// DecideRequest is both approve's and deny's request body for a machine login, {"approver", "code",
// "approver_issuer", "approver_subject", "approver_session_generation", "scopes"}. approver is the
// deciding person's login, which Dispatch's server sets from its own session, and code the login's
// confirmation code: machine.Service.ApplyDecision checks it on both approve and deny. The two
// approver_ account fields are the account that person signed in to Dispatch as, which an approval
// records on the credential it mints and is refused by once that account no longer holds the
// address; approver_session_generation is where the caller's check of that person stood, by which
// an approval checked before a replacement is refused. Dispatch in this tree sends none of the
// three, and its approvals record no account; the change that records accounts at Dispatch sends
// them, and only to a broker whose GET /v1/settings says it takes them
// (settingsResponse.ApproverFields), since a broker from before them refuses a body carrying any
// of them 400 INVALID_DECISION.
// scopes are the Dispatch scopes a person approves for a Dispatch sign-in, carried by its approval
// alone, the empty list included (machine.Service.ApplyDecision's decisionScopes).
// A box-approve request uses the same body. Its approval must grant exactly ["approve"].
type DecideRequest struct {
	// The login of the person deciding, which the record's rule must admit: its approver, or
	// anyone signed in for the denial of a service's machine login.
	Approver string `json:"approver"`
	// The machine login's or box-approve request's confirmation code, typed again.
	Code *string `json:"code,omitempty"`
	// The identity provider of the account the deciding person signed in to Dispatch as, as
	// Dispatch spells it; given with approver_subject or not at all.
	ApproverIssuer string `json:"approver_issuer,omitempty"`
	// That account's `sub`: an approval records it on the credential it mints, and is refused
	// 403 APPROVER_REPLACED once another account holds the approver's address.
	ApproverSubject string `json:"approver_subject,omitempty"`
	// The approver's address's session generation at Dispatch as Dispatch's check of the approver
	// read it (its user_sessions.generation, 0 when it holds none): an approval is refused 403
	// APPROVER_REPLACED when a revoke recorded a replacement of the address at a greater one,
	// since the check passed before that replacement, whichever account it names. Every approve
	// Dispatch relays in this tree carries none, and its approval naming no account is held to a
	// time window after a replacement instead (machine.ApprovalInFlightWindow).
	ApproverSessionGeneration *int64 `json:"approver_session_generation,omitempty"`
	// The Dispatch scopes the person approves for a Dispatch sign-in, a subset of those it asked
	// for, each consentable: required on a sign-in's approval (400 SCOPES_REQUIRED), the empty list
	// for an approval of none; refused on a machine login's approval (400 SCOPE_NOT_ASKED) and on
	// every denial (400 SCOPES_ON_DENIAL), since a denial grants nothing.
	// A box-approve approval requires exactly ["approve"].
	Scopes *[]string `json:"scopes,omitempty"`
}

// DismissRequest is the dismiss route's request body, {"approver"}: the dismissing person's login,
// which Dispatch's server sets from its own session.
type DismissRequest struct {
	// The login of the person dismissing the record: its approver, a member of the group that is
	// its approver, or anyone signed in for a record whose approver is anyone, which is whose list
	// holds it. A person Dispatch calls a restricted member dismisses only their own machine logins.
	Approver string `json:"approver"`
}

// RevokeByApproverRequest is {"approver"}, the body of both revoke-by-approver routes (a grant's
// and a launcher credential's): the revoking person's login, which Dispatch's server sets from its
// own session.
type RevokeByApproverRequest struct {
	// The login of the person revoking: for a grant, its approver or its session's operator; for a
	// person's machine login, the person who approved it; for a person's pod login, the person
	// BROKER_POD_OPERATORS maps the pod's account to; for a service's machine login, anyone signed
	// in.
	Approver string `json:"approver"`
}

// RevokePersonSignInRequest is POST /v1/person-signins/{id}/revoke's body.
type RevokePersonSignInRequest struct {
	// The login of the person whose sign-in it is. A sign-in of anyone else is answered as an
	// unknown id.
	Person string `json:"person"`
}

// Refusal is the body of the broker's refusal on its /v1 routes.
type Refusal struct {
	// The refusal's code.
	Code string `json:"code"`
	// What was refused and, where one helps, what to do about it.
	Error string `json:"error"`
	// The id under which the broker logged the refusal.
	AnswerID string `json:"answer_id,omitempty"`
	// The record's page on the broker's own approval page, <BROKER_PUBLIC_URL>/approve/<record>,
	// on a refusal that a person can answer there; absent on a broker with BROKER_SIGNIN=off, where
	// that page is a 404.
	ApproveURL string `json:"approve_url,omitempty"`
}

// DecodeRefusal reads the body of an answer that is not 2xx. A body that carries no code, such as
// the page of a proxy before the broker, is no refusal of the broker's, and an error. A member of another
// type than its field's is left out, so the code beside it stands.
func DecodeRefusal(body []byte) (Refusal, error) {
	var refusal Refusal
	var mistyped *json.UnmarshalTypeError
	if err := json.Unmarshal(body, &refusal); err != nil && !errors.As(err, &mistyped) {
		return Refusal{}, fmt.Errorf("read the broker's refusal: %w", err)
	}
	if refusal.Code == "" {
		return Refusal{}, errors.New("the answer carries no refusal code")
	}
	return refusal, nil
}

// AppOperationRequest is POST /v1/github/app-operations's body: the one GitHub App operation a
// caller asks the broker to make, and that operation's own arguments. Each argument belongs to the
// operations its comment names and is refused beside any other. The broker decides the App, signs
// its JSON Web Token and builds the request GitHub is sent, so the body names none of them: a
// field this type does not declare, a URL, an App id, a header, a permission or a payload to sign
// among them, is refused.
type AppOperationRequest struct {
	// The operation: getApp, listInstallations, getInstallation, getRepositoryInstallation,
	// listHookDeliveries, getHookDelivery or redeliverHookDelivery.
	Operation string `json:"operation" required:"true"`
	// The page of installations to read, from 1 (listInstallations).
	Page int `json:"page,omitempty"`
	// How many entries a page holds, 1 to 100 (listInstallations and listHookDeliveries).
	PerPage int `json:"per_page,omitempty"`
	// The installation's id, from 1 (getInstallation).
	InstallationID int64 `json:"installation_id,omitempty"`
	// The login of the repository's owner (getRepositoryInstallation).
	Owner string `json:"owner,omitempty"`
	// The repository's name (getRepositoryInstallation).
	Repo string `json:"repo,omitempty"`
	// The cursor of a page after the first, as the rel="next" link of the page before it names it,
	// sent to GitHub as that one query value; absent for the first page (listHookDeliveries).
	Cursor string `json:"cursor,omitempty"`
	// The delivery's id, from 1 (getHookDelivery and redeliverHookDelivery).
	DeliveryID int64 `json:"delivery_id,omitempty"`
}

const (
	AppOperationGetApp                    = "getApp"
	AppOperationListInstallations         = "listInstallations"
	AppOperationGetInstallation           = "getInstallation"
	AppOperationGetRepositoryInstallation = "getRepositoryInstallation"
	AppOperationListHookDeliveries        = "listHookDeliveries"
	AppOperationGetHookDelivery           = "getHookDelivery"
	AppOperationRedeliverHookDelivery     = "redeliverHookDelivery"
)

const HeaderUpstream = "Cipher-Upstream"

const UpstreamGitHub = "github"

const AppOperationAnswerLimit = 4 << 20

// MaxAccessLosses is the most losses that POST /v1/access-losses takes in one request.
const MaxAccessLosses = 500

// AccessLoss is one loss of access that Dispatch tells the broker of: a person's in one project, a
// person's who became a limited member, everybody's in a project that turned private, or that of each
// session that signs in with one agent token. ID is Dispatch's own for the loss, so the broker can tell
// a repeated note from a second loss.
type AccessLoss struct {
	// Dispatch's id for the loss, a UUID.
	ID string `json:"id"`
	// The login of the person who lost access; absent where everybody lost it.
	Person string `json:"person,omitempty"`
	// The key of the project; absent where the person became a limited member.
	Project string `json:"project,omitempty"`
	// Whether the person became a limited member, who sees only the projects that name them.
	Limited bool `json:"limited,omitempty"`
	// Dispatch's id of an agent token that was revoked, a UUID. Such a loss names no person and no project.
	AgentToken string `json:"agent_token,omitempty"`
	// When Dispatch recorded the loss (RFC 3339).
	RecordedAt time.Time `json:"recorded_at"`
}

// AccessLosses is the body that POST /v1/access-losses takes. A 204 says yes to each loss in it, and any
// other answer to none.
type AccessLosses struct {
	// The losses, 1 to 500 of them.
	Losses []AccessLoss `json:"losses"`
}

// SessionTokenRequest is the body that POST /v1/session-tokens takes: the session for which Dispatch asks
// for a token, and the agent token that the session has shown to Dispatch. Dispatch has checked the agent
// token. The broker checks the session's proof of its key, which Dispatch passes on as it came.
type SessionTokenRequest struct {
	// The session that the token is for.
	Session string `json:"session"`
	// The login of the person whose agent token it is.
	Person string `json:"person"`
	// The keys of the projects that the agent token may use now, at most 16. An empty list is every
	// project that the person sees, and is refused for a limited member.
	Projects []string `json:"projects"`
	// Dispatch's id of the agent token, a UUID.
	AgentToken string `json:"agent_token"`
	// When the agent token ends (RFC 3339); absent for one that has no end.
	AgentTokenExpiresAt *time.Time `json:"agent_token_expires_at,omitempty"`
	// The SHA-256 of the agent token in base64url without padding, which the proof's ath must be.
	AgentTokenHash string `json:"agent_token_hash"`
	// The session's DPoP proof (RFC 9449), signed with the key that the token is to be bound to.
	Proof string `json:"proof"`
	// The method of the session's request to Dispatch, which the proof's htm must be: POST.
	ProofMethod string `json:"proof_method"`
	// The address of the session's request to Dispatch, which the proof's htu must be. Its path is
	// /api/v2/agents/<session>/envoy-tokens, with the session's id escaped or as it is.
	ProofURL string `json:"proof_url"`
}

// SessionToken is the answer of POST /v1/session-tokens, in the field names of the token endpoint's.
type SessionToken struct {
	// The token. Only the Envoy hub takes it, with a proof of the session's key.
	AccessToken string `json:"access_token"`
	// Always "DPoP".
	TokenType string `json:"token_type"`
	// For how many seconds the token is good: an hour at most, and never longer than the agent token.
	ExpiresIn int64 `json:"expires_in"`
	// The rights of the token, in the text from which the session computes its context id.
	Authority json.RawMessage `json:"authority"`
	// The session's mail path, always "native".
	Path string `json:"envoy_path"`
	// The place of the session's newest change of its path, 0 where it never changed.
	PathPlace *int64 `json:"envoy_path_place,omitempty"`
	// Why the hub gives the session no mail with this token, such as "another_list" where the session still
	// holds connections with other rights, which it has to close first.
	PathProblem string `json:"envoy_path_problem,omitempty"`
	// The parts in which those rights differ, joined by one space.
	ListDiffers string `json:"envoy_list_differs,omitempty"`
}
