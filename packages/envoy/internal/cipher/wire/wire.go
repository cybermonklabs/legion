// Package wire is the broker's response shapes: the JSON bodies the routes Dispatch relays
// answer with, each declared once here and exported so that Dispatch's OpenAPI emitter can name
// the shapes its relay routes answer. Dispatch relays them with relayBrokerResponse
// (packages/envoy/internal/dispatch/api/credential_requests.go), which writes the broker's bytes
// unparsed, so the shape a generated client is given has to be named from the broker's own
// declaration rather than read off the relay. It also holds how long the broker works on one
// request (RequestDeadline, RequestWriteMargin), which cmd/cipherd serves by and a caller of the
// broker can count on, so the two read one figure, and the shorter bounds of the routes whose
// callers give up before RequestDeadline (ReleaseDeadline, RelayedDeadline, OAuthDeadline).
//
// It is a leaf: data and its doc comments, importing nothing of the broker's API package and
// nothing holding a store, an OAuth client or a database.
package wire

import "time"

// RequestDeadline is how long the broker lets one request's handler work: cmd/cipherd ends each
// request's context this long after its handler starts (requestDeadline, withRequestDeadline), so
// no write a handler makes under that context begins after it. It is the outer bound of every
// route; a route whose callers give up sooner ends inside it, at its own bound (ReleaseDeadline,
// RelayedDeadline, OAuthDeadline).
const RequestDeadline = 45 * time.Second

// RequestWriteMargin is the time past RequestDeadline that the broker's server gives a handler
// that honours its context to finish what it already began and write its answer: cmd/cipherd's
// http.Server WriteTimeout is the two together (writeTimeout). WriteTimeout bounds the writing of
// that answer, not the broker's database: a COMMIT the handler sent before RequestDeadline is over
// when that database completes it, which no deadline here ends, and a cancel does not undo a commit
// the database already received. A caller may count on the broker's database completing such a
// commit within this margin, and so on a write the broker began for a request being over within
// RequestDeadline + RequestWriteMargin of the handler's start, whether or not that caller is still
// waiting for the answer.
const RequestWriteMargin = 15 * time.Second

// HeaderApproverBrowser is set to "true" by Dispatch when it relays a lookup or decision from
// a human caller. The broker accepts it only from a caller with the relaysDecisions power.
const HeaderApproverBrowser = "Dispatch-Approver-Browser"

// ReleaseDeadline is how long the broker lets a release of a grant's values (POST
// /v1/grants/{id}/values) and a reread of a secret (POST /v1/secrets/{name}/reread) work, from
// the moment the broker's API package starts the route: authentication, the hold step and the
// handler. Their callers give up after 30 seconds: agent-secrets and agent-secrets-helper
// (leasetime.RenewClientTimeout) and every client of internal/cipherclient (HTTPClient). Below
// that, a store or an upstream that stalls ends the request as the broker's own
// context.DeadlineExceeded while its caller still waits, so the handler writes its failure line
// and the answer is counted failed. A caller that leaves first ends it as context.Canceled, which
// writes no line and is counted cancelled; at or past the callers' timeout every stalled request
// would end that way, and a store that stalls on every request would leave no line at all.
//
// It bounds a third thing, the airlock's grant reads (internal/cipher/proxy's grantReads): every
// grant read and the hold check of one request on the proxy port, from the moment its handler
// starts, but for the two that come after the proxy has read the command's body or called an
// upstream, each from its own start; and those of each check of a call the proxy carries, from
// the check's start, since what the proxy reads is that same release. Their callers are the
// commands an agent runs through the airlock, whose timeouts are their own or none, so it is this
// bound that ends a read the store stalls as the broker's own context.DeadlineExceeded, with the
// proxy's ERROR line, rather than at the command's leaving, which writes the proxy's line at
// INFO. It bounds no call the proxy carries to a service, nor a tunnel.
const ReleaseDeadline = 25 * time.Second

// RelayedDeadline is how long the broker lets two routes Dispatch's server relays work: the list
// of what waits on a person (GET /v1/pending) and a person's revoke of a grant (POST
// /v1/grants/{id}/revoke-by-approver). Their one caller is Dispatch's broker client, which gives
// each call 5 seconds (internal/dispatch/cipher's CallTimeout). It is below that timeout for the
// reason ReleaseDeadline is below its callers': a store that stalls ends the request as the
// broker's own context.DeadlineExceeded, with its failure line, before Dispatch gives up.
const RelayedDeadline = 4 * time.Second

// OAuthDeadline is how long the broker lets its OAuth provider's device authorization (POST
// /v1/oauth/device_authorization), token endpoint (POST /v1/oauth/token) and revocation (POST
// /v1/oauth/revoke) work. The shortest of their callers' timeouts is internal/oidc's TokenTimeout,
// 10 seconds, which bounds each call of Dispatch's sign-in code flow to a broker that is its
// issuer; the TypeScript cipher-client gives a device login's calls 15 seconds and a trade more,
// and the Go clients 30 seconds (leasetime.RenewClientTimeout, internal/cipherclient's
// HTTPClient). It is below the shortest for the reason ReleaseDeadline is below its callers': a
// store that stalls ends the request as the broker's own context.DeadlineExceeded, with its
// failure line, before the caller gives up.
const OAuthDeadline = 8 * time.Second

// KeyDecisionResp describes one admitted key, not authority over its companions.
// Actionable is true only for an unresolved, person-controlled key. ScopeDigest
// binds the scope printed by the broker; neither field authorizes a relayed decision.
type KeyDecisionResp struct {
	// The key's secret name.
	Name string `json:"name"`
	// Who may decide this key: an email, group:<address> for a member of that group, or anyone
	// for any person signed in to the broker.
	Approver string `json:"approver"`
	// Who decides it now: judge while the model judge holds the key, person once it is a person's
	// to decide. Absent on an answer from a broker that recorded no controller.
	Controller string `json:"controller,omitempty"`
	// The key's own result: pending, granted or denied.
	Result string `json:"result,omitempty"`
	// Who decided the key: human:<email> for a person, judge:<model> for the model judge, or
	// broker:policy for a check of the policy that denied it. Absent while it is undecided.
	Actor string `json:"actor,omitempty"`
	// The id of the key's own decision record, which an approval or a denial of the key alone
	// appends. Absent while it is undecided.
	RecordID string `json:"record_id,omitempty"`
	// The lifetime, in seconds, of a grant of the key: the lifetime the request asked for. Absent
	// for a grant that lasts until its session ends.
	LifetimeSeconds *int `json:"lifetime_seconds,omitempty"`
	// The purpose the judge gave for the key: ordinary, seed-approval or root-pr-approval. Only an
	// ordinary purpose lets the judge decide the key; a reserved one goes to its person.
	Purpose string `json:"purpose,omitempty"`
	// The model that judged the key. Absent where no model was asked.
	Model string `json:"model,omitempty"`
	// The verdict of the key's model call: grant, deny, or none for a call that gave no valid
	// verdict.
	Verdict string `json:"verdict,omitempty"`
	// The model's reason for its verdict on this key.
	Reason string `json:"reason,omitempty"`
	// Why the key's judge run gave no result: its failed model call or the check that stopped it.
	// A failure is no deny.
	Error string `json:"error,omitempty"`
	// When the key was decided.
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	// When the judge handed the key to its person.
	HandedOverAt *time.Time `json:"handed_over_at,omitempty"`
	// Why the judge handed the key to its person.
	HandoverReason string `json:"handover_reason,omitempty"`
	// When the key's approver revoked what was granted on the key.
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// Who revoked what was granted on the key.
	RevokedBy string `json:"revoked_by,omitempty"`
	// True only for an unresolved key a person controls, which the page offers to decide. It is
	// no authority to decide the key elsewhere.
	Actionable bool `json:"actionable"`
	// The digest of the key's scope as the broker printed it, which an approval page's form signs;
	// present only on an actionable key.
	ScopeDigest string `json:"scope_digest,omitempty"`
}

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
	// The session this request names, read independently of each other (LEGION-587); see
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
	// "per-key" for a request the broker decides key by key, one the model judge was chosen for;
	// absent for a record decided whole.
	DecisionMode string `json:"decision_mode,omitempty"`
	// The named person's unresolved keys of a per-key request, each with its own decision; absent
	// for a record decided whole.
	Keys []KeyDecisionResp `json:"keys,omitempty"`
}

// PendingResponse is GET /v1/pending's answer.
type PendingResponse struct {
	// The undecided records the named person decides. With no ?state=, every record still
	// pending by what is stored, newest first, an overdue one included until the expiry sweep
	// ends it; with ?state=, the records of the states asked for, the pending ones first and the
	// expired ones nobody has dismissed after them, each newest first.
	Pending []PendingEntry `json:"pending"`
}

// DismissResponse is what POST /v1/credential-requests/{record}/dismiss answers: the record's one
// dismissal, the one this call made or, for a record dismissed already, the earlier one, whose
// values a second dismissal answers unchanged. A request the model judge decides key by key is
// dismissed key by key: its dismissal is of the keys the named person may decide, which takes it
// off that person's list and leaves it on a co-owner's, with just the co-owner's keys, until the
// co-owner dismisses it; where earlier dismissals had taken all of those keys, it is the latest.
type DismissResponse struct {
	// The dismissed record's id.
	RecordID string `json:"record_id"`
	// Who dismissed it: the canonical login of the person whose dismissal took it off every list
	// (of a per-key request, off the named person's list), or "broker" for a record that had
	// already left the lists, expired, when the broker began keeping dismissals (store migration
	// 0033).
	DismissedBy string `json:"dismissed_by"`
	// When it was dismissed.
	DismissedAt time.Time `json:"dismissed_at"`
}

// ApproverGrantResp is one grant in GET /v1/grants?approver=<login>: a live grant, on any session,
// whose recorded approver is the login or a group that lists the login; a per-key grant with a
// granted, unrevoked key whose approver is the login or a group that lists the login; or a live
// grant of a session that acts for the login now, automatic or approved. The list holds no other
// grant: a shared key, whose approver is "anyone", lists its per-key grant only to the person
// whose session holds it. It is not the set of grants the login may revoke by id: the revoke route
// decides that by its own rule.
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
	// "per-key" for a grant of a request the broker decided key by key; absent for every other.
	DecisionMode string `json:"decision_mode,omitempty"`
	// The keys of a per-key grant this caller may see, each with its own approver, actor, result
	// and controller; a key another owner decides is left out.
	Keys []KeyDecisionResp `json:"keys,omitempty"`
	// The granted keys of a per-key grant this caller may revoke as each key's approver. A revoke
	// still names only the approver; the broker computes the keys it ends.
	RevokeNames []string `json:"revoke_names,omitempty"`
	// True only for the operator's existing whole-grant revoke.
	RevokeWhole bool `json:"revoke_whole,omitempty"`
}

// ApproverGrantsResponse is GET /v1/grants's answer.
type ApproverGrantsResponse struct {
	// The named person's live grants, newest first: each one whose recorded approver is the person
	// or a group that lists them, each per-key grant with a granted, unrevoked key whose approver is
	// the person or one of their groups, and each one of a session that acts for them now.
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
	// of a Kubernetes ServiceAccount that BROKER_POD_OPERATORS maps to a person, and this is that
	// person as the setting maps the account now. Only that person lists and revokes the login.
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

// The states PersonSubjectRevokedResponse.State answers.
const (
	PersonSubjectRevoked    = "revoked"
	PersonSubjectSuperseded = "superseded"
)

// RecordSessionResp is a credential request's two possibly-differing session ids, read
// independently (LEGION-587): Enrollment is the id the requesting session's own enrollment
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

// KindPersonSignInApprove is a box sign-in's request for Dispatch's approve scope.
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
	// was never set (LEGION-587).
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
	// "per-key" for a request the broker decides key by key, one the model judge was chosen for;
	// absent for a record decided whole.
	DecisionMode string `json:"decision_mode,omitempty"`
	// The keys of a per-key request the caller may see, each with its own decision; absent for a
	// record decided whole.
	Keys []KeyDecisionResp `json:"keys,omitempty"`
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
