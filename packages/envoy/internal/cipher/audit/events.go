package audit

import (
	"fmt"
	"time"
)

// TokenLogin is the launcher_credential.token_login row of a token login that issued or moved
// launcher credential CredentialID: the service and subject it proved, the pod and the person it
// runs for when it names them, the issuer whose token it verified when it names one, the key it
// signs with, and when the credential and the token expire. It names no enrollment, request or
// grant. Expires and TokenExpires are rendered by the database (Row.Times).
type TokenLogin struct {
	Actor            string `source:"broker"`
	CredentialID     string `source:"broker"`
	Service, Subject string `source:"broker"`
	// PodUID, Operator and Issuer are left out of the detail when empty.
	PodUID   string `source:"broker"`
	Operator string `source:"operator"`
	// Issuer is the URL of the BROKER_K8S_OIDC_ISSUER issuer that signed a Kubernetes
	// ServiceAccount's token: the broker's own answer to which of the issuers it trusts verified
	// that token (enroll.Service.IssuerURL), never text the caller sent. A machine's login and a
	// person's sign-in name none.
	Issuer        string `source:"broker"`
	KeyThumbprint string `source:"broker"`
	Expires       time.Time
	TokenExpires  time.Time
}

func (e TokenLogin) Row() (Row, error) {
	detail := struct {
		CredentialID  string `json:"credential_id"`
		Issuer        string `json:"issuer,omitempty"`
		KeyThumbprint string `json:"key_thumbprint"`
		Operator      string `json:"operator,omitempty"`
		PodUID        string `json:"pod_uid,omitempty"`
		Service       string `json:"service"`
		Subject       string `json:"subject"`
	}{e.CredentialID, e.Issuer, e.KeyThumbprint, e.Operator, e.PodUID, e.Service, e.Subject}
	return row(keys{kind: KindCredentialTokenLogin, actor: e.Actor}, []Kind{KindCredentialTokenLogin}, detail,
		Time{"expires_at", e.Expires}, Time{"token_expires_at", e.TokenExpires})
}

// CredentialRetired is the launcher_credential.retired row of an operator's retire of launcher
// credential CredentialID. A nil Service leaves service out of the detail.
type CredentialRetired struct {
	Actor        string  `source:"broker"`
	CredentialID string  `source:"broker"`
	Host         string  `source:"operator"`
	Service      *string `source:"operator"`
}

func (e CredentialRetired) Row() (Row, error) {
	detail := struct {
		CredentialID string  `json:"credential_id"`
		Host         string  `json:"host"`
		Service      *string `json:"service,omitempty"`
	}{e.CredentialID, e.Host, e.Service}
	return row(keys{kind: KindCredentialRetired, actor: e.Actor}, []Kind{KindCredentialRetired}, detail)
}

// CredentialRevoked is the launcher_credential.revoked row of a revoke of launcher credential
// CredentialID, naming the enrollments the revoke ended, an empty array for none. A nil Service
// leaves service out of the detail.
type CredentialRevoked struct {
	Actor        string   `source:"broker"`
	CredentialID string   `source:"broker"`
	Host         string   `source:"operator"`
	Service      *string  `source:"operator"`
	Enrollments  []string `source:"broker"`
}

func (e CredentialRevoked) Row() (Row, error) {
	enrollments := e.Enrollments
	if enrollments == nil {
		enrollments = []string{}
	}
	detail := struct {
		CredentialID string   `json:"credential_id"`
		Enrollments  []string `json:"enrollments"`
		Host         string   `json:"host"`
		Service      *string  `json:"service,omitempty"`
	}{e.CredentialID, enrollments, e.Host, e.Service}
	return row(keys{kind: KindCredentialRevoked, actor: e.Actor}, []Kind{KindCredentialRevoked}, detail)
}

// EnrollmentCreated is the enrollment.created row of enrollment EnrollmentID: its kind, runtime
// and key, and the slot and claim it names, each left out of the detail when empty.
type EnrollmentCreated struct {
	EnrollmentID   string `source:"broker"`
	Actor          string `source:"broker"`
	EnrollmentKind string `source:"broker"`
	RuntimeID      string `source:"operator"`
	Thumbprint     string `source:"operator"`
	Slot, Claim    string `source:"operator"`
}

func (e EnrollmentCreated) Row() (Row, error) {
	detail := struct {
		Claim      string `json:"claim,omitempty"`
		Kind       string `json:"kind"`
		RuntimeID  string `json:"runtime_id"`
		Slot       string `json:"slot,omitempty"`
		Thumbprint string `json:"thumbprint"`
	}{e.Claim, e.EnrollmentKind, e.RuntimeID, e.Slot, e.Thumbprint}
	return row(keys{kind: KindEnrollmentCreated, enrollmentID: e.EnrollmentID, actor: e.Actor}, []Kind{KindEnrollmentCreated}, detail)
}

// AdoptionRule is the rule an adoption moved by.
type AdoptionRule string

const (
	// RuleSession is an adoption of an enrollment of the same session.
	RuleSession AdoptionRule = "session"
	// RuleClaim is an adoption of a pod of the same claim, adopt's or a hand-over's.
	RuleClaim AdoptionRule = "claim"
)

// EnrollmentAdopted is the enrollment.adopted row on enrollment EnrollmentID, which took what
// enrollment From held: whether From was dormant, the rule it moved by, and how many grants,
// requests and withheld names moved.
type EnrollmentAdopted struct {
	EnrollmentID                      string `source:"broker"`
	Actor                             string `source:"broker"`
	From                              string `source:"broker"`
	Dormant                           bool
	Rule                              AdoptionRule `source:"broker"`
	Grants, Requests, WithheldSecrets int64
}

func (e EnrollmentAdopted) Row() (Row, error) {
	if e.Rule != RuleSession && e.Rule != RuleClaim {
		return Row{}, fmt.Errorf("audit: adoption rule %q is neither %q nor %q", e.Rule, RuleSession, RuleClaim)
	}
	detail := struct {
		Dormant         bool         `json:"dormant"`
		From            string       `json:"from"`
		Grants          int64        `json:"grants"`
		Requests        int64        `json:"requests"`
		Rule            AdoptionRule `json:"rule"`
		To              string       `json:"to"`
		WithheldSecrets int64        `json:"withheld_secrets"`
	}{e.Dormant, e.From, e.Grants, e.Requests, e.Rule, e.EnrollmentID, e.WithheldSecrets}
	return row(keys{kind: KindEnrollmentAdopted, enrollmentID: e.EnrollmentID, actor: e.Actor}, []Kind{KindEnrollmentAdopted}, detail)
}

// EnrollmentEnded is the end row of enrollment EnrollmentID, of kind enrollment.revoked,
// enrollment.expired or enrollment.carry_expired, with why it ended. An end that left the
// enrollment dormant says dormant true; one that handed what it held to a live pod of its claim
// names that pod (HandedTo); a terminal end says neither.
type EnrollmentEnded struct {
	Kind         Kind   `source:"broker"`
	EnrollmentID string `source:"broker"`
	Actor        string `source:"broker"`
	Reason       string `source:"broker"`
	Dormant      bool
	HandedTo     string `source:"broker"`
}

func (e EnrollmentEnded) Row() (Row, error) {
	if e.Dormant && e.HandedTo != "" {
		return Row{}, fmt.Errorf("audit: an end of enrollment %s both left it dormant and handed it to %s", e.EnrollmentID, e.HandedTo)
	}
	detail := struct {
		Dormant  bool   `json:"dormant,omitempty"`
		HandedTo string `json:"handed_to,omitempty"`
		Reason   string `json:"reason"`
	}{e.Dormant, e.HandedTo, e.Reason}
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, actor: e.Actor},
		[]Kind{KindEnrollmentRevoked, KindEnrollmentExpired, KindEnrollmentCarryExpired}, detail)
}

// GrantMoved is the grant.moved row of grant GrantID, moved from enrollment From onto enrollment
// To, which the row names as its enrollment.
type GrantMoved struct {
	GrantID  string `source:"broker"`
	Actor    string `source:"broker"`
	From, To string `source:"broker"`
}

func (e GrantMoved) Row() (Row, error) {
	detail := struct {
		From string `json:"from"`
		To   string `json:"to"`
	}{e.From, e.To}
	return row(keys{kind: KindGrantMoved, enrollmentID: e.To, grantID: e.GrantID, actor: e.Actor}, []Kind{KindGrantMoved}, detail)
}

// GrantEnded is a grant.revoked row, of a grant that ended, or a grant.withheld row, of an
// operator's revoke that found the grant already ended and withheld names all the same.
type GrantEnded struct {
	Kind         Kind   `source:"broker"`
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	GrantID      string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       GrantEndDetail
}

// GrantEndDetail is a grant end's detail. Reason is written exactly when it is set, an empty
// string included; every other field is left out when empty. Its fields are in the order of their
// keys, so its JSON is a grant-log line's raw detail as it always was.
type GrantEndDetail struct {
	// MemberKindUnchecked is a grant its approver ended while Dispatch could not say whether
	// that person is a restricted member.
	MemberKindUnchecked bool `json:"member_kind_unchecked,omitempty"`
	// Reason is why the broker itself ended the grant; nil for an end of anyone else's.
	Reason *string `json:"reason,omitempty" source:"broker"`
	// Withheld are the names the end withheld from the session, sorted, and WithheldOn the
	// session's other enrollments it withheld them on.
	Withheld   []string `json:"withheld,omitempty" source:"broker"`
	WithheldOn []string `json:"withheld_on,omitempty" source:"broker"`
}

func (e GrantEnded) Row() (Row, error) {
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindGrantRevoked, KindGrantWithheld}, e.Detail)
}

// GrantUsed is the grant.used row of one release of grant GrantID: the names it released and
// the reason of the grant's request, and either the session's own release (Session) or, when
// Session is nil, the airlock's, with the committed policy revision the release ran under. The
// reason, the call's reason and the command are a session's text, which the release's own
// Redactor made (NewRedactor), so the row and the release's line hold them redacted of every
// value that release handed out.
type GrantUsed struct {
	EnrollmentID string     `source:"broker"`
	RequestID    string     `source:"broker"`
	GrantID      string     `source:"broker"`
	Actor        string     `source:"broker"`
	Names        []string   `source:"broker"`
	Reason       CallerText `source:"session"`
	Session      *SessionRelease
	// PolicyRevision is the committed policy revision the release ran under, an exact decimal
	// string, left out of the detail and the line when empty: a release under no revision.
	PolicyRevision string `source:"broker"`
	// Incarnation names the airlock process that made the release, absent for a session release.
	Incarnation string `source:"broker"`
	// Values records the store's version of each released stored value, sorted by name.
	Values []ReleasedValue `source:"broker"`
	// Redactor is that release's own, which made Reason and Session's text. It is a redaction
	// input alone: no row, line or facts object holds it, and FreezeFacts redacts the row's frozen
	// reason and detail with it. The zero Redactor redacts the credentials of a known shape alone.
	Redactor Redactor
}

// SessionRelease is what a session's own release adds to its grant.used row: the reason its call
// gave, left out when empty, and the command it starts.
type SessionRelease struct {
	CallReason CallerText `source:"session"`
	Command    Command    `source:"session"`
}

// grantUsedField is one key and value of a release's own fields, which its grant.used row's
// detail and its ReleasedMessage line both hold.
type grantUsedField struct {
	key   string
	value any
}

// fields are the release's own fields in the order its line writes them: names and reason, then
// airlock=true for the proxy's release, or call_reason where it is set and command for the
// session's, then policy_revision, incarnation and values, each where it is set. Row and Attrs
// both write exactly these, so a field added here reaches both, redacted alike.
func (e GrantUsed) fields() []grantUsedField {
	fields := make([]grantUsedField, 2, 7)
	fields[0] = grantUsedField{"names", e.Names}
	fields[1] = grantUsedField{"reason", e.Reason.String()}
	if e.Session == nil {
		fields = append(fields, grantUsedField{"airlock", true})
	} else {
		if callReason := e.Session.CallReason.String(); callReason != "" {
			fields = append(fields, grantUsedField{"call_reason", callReason})
		}
		fields = append(fields, grantUsedField{"command", e.Session.Command.Args()})
	}
	if e.PolicyRevision != "" {
		fields = append(fields, grantUsedField{"policy_revision", e.PolicyRevision})
	}
	if e.Incarnation != "" {
		fields = append(fields, grantUsedField{"incarnation", e.Incarnation})
	}
	if len(e.Values) > 0 {
		fields = append(fields, grantUsedField{"values", e.Values})
	}
	return fields
}

// Row writes the fields as a map, whose JSON holds its keys sorted, as every grant.used row's
// detail holds them.
func (e GrantUsed) Row() (Row, error) {
	fields := e.fields()
	detail := make(map[string]any, len(fields))
	for _, field := range fields {
		detail[field.key] = field.value
	}
	return row(keys{kind: KindGrantUsed, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindGrantUsed}, detail)
}

// Attrs is the release's ReleasedMessage line (requests.ReleasedMessage) as slog takes it: grant,
// request and enrollment, then the release's fields in their order.
func (e GrantUsed) Attrs() []any {
	fields := e.fields()
	attrs := make([]any, 0, 6+2*len(fields))
	attrs = append(attrs, "grant", e.GrantID, "request", e.RequestID, "enrollment", e.EnrollmentID)
	for _, field := range fields {
		attrs = append(attrs, field.key, field.value)
	}
	return attrs
}

// RequestCreated is the request.created row of request RequestID.
type RequestCreated struct {
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       RequestCreatedDetail
}

// RequestCreatedDetail is a request.created row's detail: the request's state, the names it asked
// for, and who asked, each of Person, Service and ProjectMissing left out when empty; the request's
// scope and the facts the model judge's checks read of it when it was made, always written: its
// target as record.Target.String spells it ("" for none), its target's locations in the broker's
// canonical form (record.Target.Locations, [] for none), its github_app narrowing (null for none)
// and the projects its credential names ([] for none); the committed policy revision it was
// decided under, left out for none; and, for a pending request, the deadline its row holds. Its
// fields are in the order of their keys, so its JSON is a grant-log line's raw detail as it always
// was.
type RequestCreatedDetail struct {
	GitHubNarrowing  *GitHubNarrowing `json:"github_narrowing"`
	PendingExpiresAt time.Time        `json:"pending_expires_at,omitzero"`
	Person           string           `json:"person,omitempty" source:"operator"`
	PolicyRevision   string           `json:"policy_revision,omitempty" source:"broker"`
	ProjectMissing   []string         `json:"project_missing,omitempty" source:"broker"`
	Projects         []string         `json:"projects" source:"operator"`
	Secrets          []string         `json:"secrets" source:"broker"`
	Service          string           `json:"service,omitempty" source:"broker"`
	State            string           `json:"state" source:"broker"`
	Target           string           `json:"target" source:"broker"`
	TargetLocations  []string         `json:"target_locations" source:"broker"`
}

// GitHubNarrowing is the github_app field an earlier agent-secrets made a request with, as the
// broker read it into its canonical form (requests.GitHubAppNarrowing): the account lowercased,
// its repositories sorted and each once, null for none. Its fields are in the order a released
// client sends them, which the request.created detail has always written.
type GitHubNarrowing struct {
	Owner        string   `json:"owner" source:"broker"`
	Repositories []string `json:"repositories" source:"broker"`
	ReadOnly     bool     `json:"read_only"`
}

func (e RequestCreated) Row() (Row, error) {
	return row(keys{kind: KindRequestCreated, enrollmentID: e.EnrollmentID, requestID: e.RequestID, actor: e.Actor},
		[]Kind{KindRequestCreated}, e.Detail)
}

// RequestEnded is the request.cancelled, request.expired or request.denied row of a pending
// request the requests package's endPendingRequests ended.
type RequestEnded struct {
	Kind         Kind   `source:"broker"`
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       RequestEndDetail
}

// RequestEndDetail is an ended request's detail: the committed policy revision a policy decision
// ended it under and why it ended, each left out when empty, which leaves the empty object.
type RequestEndDetail struct {
	PolicyRevision string `json:"policy_revision,omitempty" source:"broker"`
	Reason         string `json:"reason,omitempty" source:"broker"`
}

func (e RequestEnded) Row() (Row, error) {
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, requestID: e.RequestID, actor: e.Actor},
		[]Kind{KindRequestCancelled, KindRequestExpired, KindRequestDenied}, e.Detail)
}

// RequestDecided is the request.granted or request.denied row of a decision on request
// RequestID, naming the grant it made, if any.
type RequestDecided struct {
	Kind         Kind   `source:"broker"`
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	GrantID      string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       RequestDecisionDetail
}

// RequestDecisionDetail is a decision's detail: the request's decision_detail, "" for none, the
// record decided, the scope digest the decision transaction computed and bound the decider to,
// and the committed policy revision it decided under, left out for none. Its fields are in the
// order of their keys, so its JSON is a grant-log line's raw detail as it always was. Detail is
// the broker's words, or, for a request the model judge refused, the judge's refusal, which a
// model wrote: the row holds it redacted (knownShapes).
// A posted verdict's grant also records JudgeEvidence from the decision's fenced state.
type RequestDecisionDetail struct {
	Detail         string         `json:"detail" source:"model"`
	JudgeEvidence  *GrantEvidence `json:"judge_evidence,omitempty"`
	PolicyRevision string         `json:"policy_revision,omitempty" source:"broker"`
	RecordID       string         `json:"record_id" source:"broker"`
	ScopeDigest    string         `json:"scope_digest" source:"broker"`
}

func (e RequestDecided) Row() (Row, error) {
	detail := e.Detail
	detail.Detail = knownShapes(detail.Detail)
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindRequestGranted, KindRequestDenied}, detail)
}

// RequestJudged is the request.judged row of the model judge's verdict on request RequestID,
// naming the grant the verdict's decision made, if any.
type RequestJudged struct {
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	GrantID      string `source:"broker"`
	Actor        string `source:"broker"`
	Judged       Judged
}

// Row holds the verdict's text a model wrote redacted (Judged.redacted).
func (e RequestJudged) Row() (Row, error) {
	return row(keys{kind: KindRequestJudged, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindRequestJudged}, e.Judged.redacted())
}

// PolicyChanged is the policy.changed row of one secret Name whose audited policy fields differ
// between committed policy revision Revision and the revision before it (store's
// CommitPolicyRevision): each field that changed, with its value in each revision, null on the
// side where the name was not served. It names no enrollment, request or grant.
type PolicyChanged struct {
	Actor    string `source:"broker"`
	Revision string `source:"broker"`
	Name     string `source:"broker"`
	Changes  PolicyFieldChanges
}

// PolicyFieldChanges are the audited fields of a name that changed between two revisions, each
// left out where it did not. Its fields are in the order of their keys.
type PolicyFieldChanges struct {
	Judge      *PolicyJudgeChange `json:"judge,omitempty"`
	MaxGrant   *PolicyTextChange  `json:"max-grant,omitempty"`
	Owner      *PolicyTextChange  `json:"owner,omitempty"`
	Requesters *PolicyTextChange  `json:"requesters,omitempty"`
	Tier       *PolicyTextChange  `json:"tier,omitempty"`
}

// PolicyTextChange is one text field's value before and after a change, nil (null) on the side
// where the name was not served. An operator's tags on the secret wrote both.
type PolicyTextChange struct {
	Old *string `json:"old" source:"operator"`
	New *string `json:"new" source:"operator"`
}

// PolicyJudgeChange is a name's judge seconds before and after a change, nil (null) on the side
// where the name was not served.
type PolicyJudgeChange struct {
	Old *uint32 `json:"old"`
	New *uint32 `json:"new"`
}

func (e PolicyChanged) Row() (Row, error) {
	detail := struct {
		Revision string             `json:"policy_revision"`
		Name     string             `json:"name"`
		Changes  PolicyFieldChanges `json:"changes"`
	}{e.Revision, e.Name, e.Changes}
	return row(keys{kind: KindPolicyChanged, actor: e.Actor}, []Kind{KindPolicyChanged}, detail)
}
