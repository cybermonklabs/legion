package audit

import (
	"fmt"
	"slices"
	"time"
)

// TokenLogin is the launcher_credential.token_login row of a token login that issued or moved
// launcher credential CredentialID: the service and subject it proved, the pod and the person it
// runs for when it names them, the key it signs with, and when the credential and the token
// expire. It names no enrollment, request or grant. Expires and TokenExpires are rendered by the
// database (Row.Times).
type TokenLogin struct {
	Actor            string `source:"broker"`
	CredentialID     string `source:"broker"`
	Service, Subject string `source:"broker"`
	// PodUID and Operator are left out of the detail when empty.
	PodUID        string `source:"broker"`
	Operator      string `source:"operator"`
	KeyThumbprint string `source:"broker"`
	Expires       time.Time
	TokenExpires  time.Time
}

func (e TokenLogin) Row() (Row, error) {
	detail := struct {
		CredentialID  string `json:"credential_id"`
		KeyThumbprint string `json:"key_thumbprint"`
		Operator      string `json:"operator,omitempty"`
		PodUID        string `json:"pod_uid,omitempty"`
		Service       string `json:"service"`
		Subject       string `json:"subject"`
	}{e.CredentialID, e.KeyThumbprint, e.Operator, e.PodUID, e.Service, e.Subject}
	return row(keys{kind: KindCredentialTokenLogin, actor: e.Actor}, []Kind{KindCredentialTokenLogin}, detail,
		Time{"expires_at", e.Expires}, Time{"token_expires_at", e.TokenExpires})
}

func (TokenLogin) forms() []Form {
	return forms("enroll.Service.IssueTokenLoginTx", []Kind{KindCredentialTokenLogin},
		"with pod_uid/operator", "without pod_uid/operator")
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

func (CredentialRetired) forms() []Form {
	return forms("enroll.Service.RetireCredential", []Kind{KindCredentialRetired}, "with service", "without service")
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

func (CredentialRevoked) forms() []Form {
	return forms("enroll.endCredential", []Kind{KindCredentialRevoked},
		"with service", "without service", "enrollments empty", "enrollments non-empty")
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

func (EnrollmentCreated) forms() []Form {
	return forms("enroll.Service.createAttempt", []Kind{KindEnrollmentCreated}, "with slot/claim", "without slot/claim")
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

func (EnrollmentAdopted) forms() []Form {
	return forms("enroll.auditAdoption", []Kind{KindEnrollmentAdopted},
		"rule session", "rule claim", "dormant true", "dormant false")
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

func (EnrollmentEnded) forms() []Form {
	carried := []Kind{KindEnrollmentRevoked, KindEnrollmentExpired}
	return slices.Concat(
		forms("enroll.endEnrollment, dormant branch", carried, "{reason, dormant:true}"),
		forms("enroll.endEnrollment, terminal branch", []Kind{KindEnrollmentRevoked, KindEnrollmentExpired, KindEnrollmentCarryExpired}, "{reason}"),
		forms("enroll.handOver", carried, "{reason, handed_to}"),
	)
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

func (GrantMoved) forms() []Form {
	return forms("enroll.moveHeld", []Kind{KindGrantMoved}, "{from,to}")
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

func (GrantEnded) forms() []Form {
	revoked := []Kind{KindGrantRevoked}
	return slices.Concat(
		forms("requests.withhold", revoked, "{withheld:[names]}"),
		forms("requests.Machine.endGrant", revoked, "{reason}, actor broker:release-recheck"),
		forms("requests.Machine.RevokeGrant", revoked, "{}"),
		forms("requests.Machine.revokeJudged", revoked, "{}", "{member_kind_unchecked}"),
		forms("requests.Machine.revokeJudged", []Kind{KindGrantRevoked, KindGrantWithheld}, "{withheld}", "{withheld, withheld_on}"),
	)
}

// GrantUsed is the grant.used row of one release of grant GrantID: the names it released and
// the reason of the grant's request, and either the session's own release (Session) or, when
// Session is nil, the airlock's. The reason, the call's reason and the command are a session's
// text, which the release's own Redactor made (NewRedactor), so the row and the release's line
// hold them redacted of every value that release handed out.
type GrantUsed struct {
	EnrollmentID string     `source:"broker"`
	RequestID    string     `source:"broker"`
	GrantID      string     `source:"broker"`
	Actor        string     `source:"broker"`
	Names        []string   `source:"broker"`
	Reason       CallerText `source:"session"`
	Session      *SessionRelease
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

func (e GrantUsed) Row() (Row, error) {
	var detail any
	if e.Session == nil {
		detail = struct {
			Airlock bool     `json:"airlock"`
			Names   []string `json:"names"`
			Reason  string   `json:"reason"`
		}{true, e.Names, e.Reason.String()}
	} else {
		detail = struct {
			CallReason string   `json:"call_reason,omitempty"`
			Command    []string `json:"command"`
			Names      []string `json:"names"`
			Reason     string   `json:"reason"`
		}{e.Session.CallReason.String(), e.Session.Command.Args(), e.Names, e.Reason.String()}
	}
	return row(keys{kind: KindGrantUsed, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindGrantUsed}, detail)
}

func (GrantUsed) forms() []Form {
	return forms("requests.Machine.auditGrantUsed", []Kind{KindGrantUsed},
		"session {names, reason, command}", "session with call_reason", "airlock {names, reason, airlock:true}")
}

// RequestCreated is the request.created row of request RequestID.
type RequestCreated struct {
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       RequestCreatedDetail
}

// RequestCreatedDetail is a request.created row's detail: the request's state, the names it asked
// for, and who asked, each of Person, Service and ProjectMissing left out when empty. Its fields
// are in the order of their keys, so its JSON is a grant-log line's raw detail as it always was.
type RequestCreatedDetail struct {
	Person         string   `json:"person,omitempty" source:"operator"`
	ProjectMissing []string `json:"project_missing,omitempty" source:"broker"`
	Secrets        []string `json:"secrets" source:"broker"`
	Service        string   `json:"service,omitempty" source:"broker"`
	State          string   `json:"state" source:"broker"`
}

func (e RequestCreated) Row() (Row, error) {
	return row(keys{kind: KindRequestCreated, enrollmentID: e.EnrollmentID, requestID: e.RequestID, actor: e.Actor},
		[]Kind{KindRequestCreated}, e.Detail)
}

func (RequestCreated) forms() []Form {
	return forms("requests.Machine.insertRequest", []Kind{KindRequestCreated},
		"state granted", "state pending", "state denied", "with person", "without person",
		"with service", "without service", "with project_missing", "without project_missing")
}

// RequestEnded is the request.cancelled, request.expired or request.denied row of a pending
// request store.EndPendingRequests ended.
type RequestEnded struct {
	Kind         Kind   `source:"broker"`
	EnrollmentID string `source:"broker"`
	RequestID    string `source:"broker"`
	Actor        string `source:"broker"`
	Detail       RequestEndDetail
}

// RequestEndDetail is an ended request's detail: why it ended, left out when empty, which leaves
// the empty object.
type RequestEndDetail struct {
	Reason string `json:"reason,omitempty" source:"broker"`
}

func (e RequestEnded) Row() (Row, error) {
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, requestID: e.RequestID, actor: e.Actor},
		[]Kind{KindRequestCancelled, KindRequestExpired, KindRequestDenied}, e.Detail)
}

func (RequestEnded) forms() []Form {
	const site = "store.EndPendingRequests via "
	cancelled := []Kind{KindRequestCancelled}
	return slices.Concat(
		forms(site+"requests.Machine.Cancel", cancelled, "{}"),
		forms(site+"requests.brokerMovedEnd", cancelled, "{reason: BrokerMovedDetail}"),
		forms(site+"enroll.endEnrollment", cancelled, "{reason: the requesting enrollment ended: …}"),
		forms(site+"requests.Machine.expirePending", []Kind{KindRequestExpired}, "{}"),
		forms(site+"requests.Machine.denyUndecidable", []Kind{KindRequestDenied}, "{}, actor broker:signin-off"),
	)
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

// RequestDecisionDetail is a decision's detail: the request's decision_detail, "" for none, and
// the record decided. Its fields are in the order of their keys, so its JSON is a grant-log line's
// raw detail as it always was. Detail is the broker's words, or, for a request the model judge
// refused, the judge's refusal, which a model wrote: the row holds it redacted (knownShapes).
type RequestDecisionDetail struct {
	Detail   string `json:"detail" source:"model"`
	RecordID string `json:"record_id" source:"broker"`
}

func (e RequestDecided) Row() (Row, error) {
	detail := e.Detail
	detail.Detail = knownShapes(detail.Detail)
	return row(keys{kind: e.Kind, enrollmentID: e.EnrollmentID, requestID: e.RequestID, grantID: e.GrantID, actor: e.Actor},
		[]Kind{KindRequestGranted, KindRequestDenied}, detail)
}

func (RequestDecided) forms() []Form {
	const site = "requests.Machine.applyDecisionAttempt"
	return slices.Concat(
		forms(site, []Kind{KindRequestGranted, KindRequestDenied}, "{detail, record_id}, actor human", "{detail, record_id}, actor judge"),
		forms(site, []Kind{KindRequestDenied}, "{detail, record_id}, actor broker:policy"),
	)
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

func (RequestJudged) forms() []Form {
	return slices.Concat(
		forms("requests.Machine.LogJudged", []Kind{KindRequestJudged},
			"applied absent", "applied true", "applied false", `applied "unknown"`, "with applied_unknown",
			"with not_applied", "with not_pending", "with error", "with raw_answer"),
		forms("requests.Machine.applyDecisionAttempt", []Kind{KindRequestJudged},
			"applied true, verdict granted", "applied false, verdict refused"),
	)
}
