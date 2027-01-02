package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// GrantLogSession is the session an audit row was written under, read from the row's own
// enrollment: what a quarterly access review needs to say which agent session did the thing,
// rather than only which enrollment row it hung off. Every field is empty for a row that names
// no enrollment.
type GrantLogSession struct {
	// Kind is the enrollment's kind, session or pod.
	Kind string `json:"kind,omitzero"`
	// SessionID is the Envoy session the enrollment recorded, empty for an enrollment that names
	// none (a pod enrolled before its session had a name, say).
	SessionID string `json:"session_id,omitzero"`
	// RuntimeID is what the enrollment proved it runs on: the box's id for a session, the pod's
	// UID for a pod.
	RuntimeID string `json:"runtime_id,omitzero"`
}

// GrantLogSecret is one secret of a request and how that request's policy evaluation decided it
// (automatic, approval or deny). The review reads which names a session asked for and which of
// them a person had to answer for.
type GrantLogSecret struct {
	// Name is the secret's name as the session asked for it.
	Name string `json:"name"`
	// Decision is the request_secrets row's decision: automatic, approval or deny.
	Decision string `json:"decision"`
}

// GrantLogEvent is one row of the broker's audit table, joined to everything a quarterly access
// review has to read beside it: who the session was, who the broker verified it to be, what it
// asked for and who answered. The grant-log route's response is this shape — each event is this
// struct as its JSON tags name it, so the route adds no second vocabulary — and
// LogGrantEvent writes the same fields as one INFO line at the moment the broker decides.
//
// A field the row does not have is empty or zero: a row with no enrollment carries no person and
// no session, a row with no request carries no state, approver or secrets. Raw carries the row's
// own detail object whatever its kind, so an audit kind this type says nothing about is still
// readable by whoever reads the review.
//
// Most strings here are a name, a login, an id or a decision. The free text is not: Reason and
// Detail, and in Raw the reasons, the judge's answers and errors and a release's command. A
// session, a person or a model wrote them, and they can quote a credential. The grant-log route
// passes each one through the credential detector before it answers (requests.RedactedGrantLogEvent
// names the keys of Raw it reads) and says in Redacted whether it replaced anything. ReadGrantLog
// returns the rows as stored.
type GrantLogEvent struct {
	// ID is the audit row's own id, which is also the paging cursor: GrantLogQuery.After.
	ID int64 `json:"id,omitzero"`
	// At is when the row was written.
	At time.Time `json:"at,omitzero"`
	// Kind is the audit row's kind, request.created and grant.revoked among them.
	Kind string `json:"kind"`
	// Actor is who the broker recorded as having done it: session:<enrollment id>,
	// human:<login>, operator:<account>, launcher:<credential id>, or the broker itself.
	Actor string `json:"actor"`
	// EnrollmentID is the enrollment the row names, empty for a row that names none (every
	// launcher_credential.* kind).
	EnrollmentID string `json:"enrollment_id,omitzero"`
	// RequestID is the request the row names, empty for a row that names none (a grant.moved
	// row, and every enrollment and launcher-credential kind).
	RequestID string `json:"request_id,omitzero"`
	// GrantID is the grant the row names, empty for a row that names none.
	GrantID string `json:"grant_id,omitzero"`
	// Session is the enrollment's own identity: its kind, its session id and its runtime id.
	Session GrantLogSession `json:"session,omitzero"`
	// Person is the operator the enrollment was made for (enrollments.operator): the person of a
	// person's machine session, box or sign-in session, and the person of a pod whose login
	// BROKER_POD_OPERATORS mapped to that person. It is empty for any other pod and for a machine's
	// own session. It reads the enrollment's row and not the person the policy reads now, so it
	// keeps naming that person after the setting drops the pod's account or maps it to another
	// person.
	Person string `json:"person,omitzero"`
	// Service is the service the broker VERIFIED for the request, read from the request's own
	// request.created audit row: the service account the enrollment proved still named this
	// service when the request was decided. It is what the policy decided under, except for a
	// google-session secret's list (GoogleSessionService).
	Service string `json:"service,omitzero"`
	// GoogleSessionService is the service the session's verified runtime proved, read from the
	// same row, for a request that names a google-session secret, whatever was decided; empty for
	// every other request. A session on a VM listed for a service proves it although its person
	// acts for no service, so this can be set beside Person while Service is empty. Where the
	// request was granted and the secret has a list that names neither that person nor a group of
	// theirs, it is what admitted them.
	GoogleSessionService string `json:"google_session_service,omitzero"`
	// ClaimedService is the service the enrollment's launcher credential claims
	// (launcher_credentials.service), which the policy does NOT trust: a credential may name a
	// service whose account no longer proves it, and then Service is empty while this is not.
	// The review reads the pair to see a claim the broker refused.
	ClaimedService string `json:"claimed_service,omitzero"`
	// Secrets are the request's secrets and each one's decision, in name order; empty for a row
	// that names no request.
	Secrets []GrantLogSecret `json:"secrets,omitzero"`
	// State is the request's state now: pending, granted, denied, cancelled or expired.
	State string `json:"state,omitzero"`
	// Approver is the login the request's record allows to decide it (requests.allowed_approver),
	// or record.AnyoneApprover for a shared secret; empty when the policy decided the request
	// itself.
	Approver string `json:"approver,omitzero"`
	// DecidedBy is who the request records as having decided it: the approving login, the broker
	// for an expiry, requests.PolicyDeniedActor for a denial the policy made under an approval.
	DecidedBy string `json:"decided_by,omitzero"`
	// LifetimeSeconds is how long the request's grant lasts; zero when the request records none,
	// which is a grant that lasts until its session ends.
	LifetimeSeconds int `json:"lifetime_seconds,omitzero"`
	// Reason is the reason the session signed into its request object, the sentence a person
	// reads on the approval page. The grant-log route replaces each credential in it with
	// [redacted].
	Reason string `json:"reason,omitzero"`
	// Detail is the request's decision_detail: why it was denied, or why an approval granted
	// nothing. The grant-log route replaces each credential in it with [redacted].
	Detail string `json:"detail,omitzero"`
	// PolicyRevision is this audit event's complete policy revision, an exact decimal string.
	// It comes from the event, not the request's original decision: a release may use a newer one.
	PolicyRevision string `json:"policy_revision,omitzero"`
	// Raw is the audit row's own detail object, so a kind this type says nothing about is still
	// readable. The grant-log route answers it as stored where no free-text key in it holds a
	// credential. Otherwise it answers the object with each credential replaced with [redacted],
	// encoded again, with the keys of each object in sorted order.
	Raw json.RawMessage `json:"raw,omitzero"`
	// Redacted is true where this read of the grant log hid text: it replaced a credential in
	// Reason, in Detail or in a free-text key of Raw. It is false where the read replaced nothing,
	// which includes a text the write already replaced (a call's reason, which a release redacts
	// before it records it), so false does not say the stored row holds no [redacted]. The
	// route's response always has it. LogGrantEvent does not write it: that line is written when
	// the broker decides and passes through no detector, so false there would claim a check that
	// never ran.
	Redacted bool `json:"redacted"`
}

type GrantLogQuery struct {
	Since, Until time.Time
	After        int64
	Limit        int
}

var ErrGrantLogLimit = errors.New("store: the grant log is read a page at a time: Limit must be positive")

const MaxGrantLogPage = 1000

const readGrantLog = `select a.id, a.at, a.kind, a.actor,
		coalesce(a.enrollment_id::text, ''), coalesce(a.request_id::text, ''), coalesce(a.grant_id::text, ''),
		coalesce(e.kind, ''), coalesce(e.session_id, ''), coalesce(e.runtime_id, ''),
		coalesce(e.operator, ''), coalesce(c.service, ''), coalesce(created.detail->>'service', ''),
		coalesce(created.detail->>'google_session_service', ''),
		coalesce(r.state, ''), coalesce(r.allowed_approver, ''), coalesce(r.decided_by, ''),
		coalesce(r.lifetime_seconds, 0), coalesce(r.reason, ''), coalesce(r.decision_detail, ''),
		s.secrets, a.detail, coalesce(a.detail->>'policy_revision','')
	from audit a
	left join enrollments e on e.id = a.enrollment_id
	left join launcher_credentials c on c.id = e.launcher_credential_id
	left join requests r on r.id = a.request_id
	left join lateral (
		select jsonb_agg(jsonb_build_object('name', rs.name, 'decision', rs.decision) order by rs.name) as secrets
		from request_secrets rs where rs.request_id = a.request_id
	) s on true
	left join lateral (
		select ca.detail from audit ca where ca.request_id = a.request_id and ca.kind = 'request.created' order by ca.id limit 1
	) created on true
	where a.at >= $1 and a.at < $2 and a.id > $3
	order by a.id
	limit $4`

func ReadGrantLog(ctx context.Context, pool *pgxpool.Pool, q GrantLogQuery) ([]GrantLogEvent, error) {
	if q.Limit <= 0 {
		return nil, fmt.Errorf("%w: %d", ErrGrantLogLimit, q.Limit)
	}
	rows, err := pool.Query(ctx, readGrantLog, q.Since, q.Until, q.After, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]GrantLogEvent, 0, min(q.Limit, MaxGrantLogPage))
	for rows.Next() {
		var ev GrantLogEvent
		var secrets, raw []byte
		if err := rows.Scan(&ev.ID, &ev.At, &ev.Kind, &ev.Actor,
			&ev.EnrollmentID, &ev.RequestID, &ev.GrantID,
			&ev.Session.Kind, &ev.Session.SessionID, &ev.Session.RuntimeID,
			&ev.Person, &ev.ClaimedService, &ev.Service, &ev.GoogleSessionService,
			&ev.State, &ev.Approver, &ev.DecidedBy, &ev.LifetimeSeconds, &ev.Reason, &ev.Detail,
			&secrets, &raw, &ev.PolicyRevision); err != nil {
			return nil, err
		}
		if len(secrets) > 0 {
			if err := json.Unmarshal(secrets, &ev.Secrets); err != nil {
				return nil, err
			}
		}
		ev.Raw = json.RawMessage(raw)
		events = append(events, ev)
	}
	return events, rows.Err()
}

const GrantLogMessage = "broker: grant log"

func LogGrantEvent(log *slog.Logger, ev GrantLogEvent) {
	attrs := make([]any, 0, 20)
	add := func(key string, value any) { attrs = append(attrs, slog.Any(key, value)) }
	text := func(key, value string) {
		if value != "" {
			attrs = append(attrs, slog.String(key, value))
		}
	}
	if ev.ID != 0 {
		add("id", ev.ID)
	}
	if !ev.At.IsZero() {
		add("at", ev.At)
	}
	text("kind", ev.Kind)
	text("actor", ev.Actor)
	text("enrollment_id", ev.EnrollmentID)
	text("request_id", ev.RequestID)
	text("grant_id", ev.GrantID)
	if ev.Session != (GrantLogSession{}) {
		add("session", ev.Session)
	}
	text("person", ev.Person)
	text("service", ev.Service)
	text("google_session_service", ev.GoogleSessionService)
	text("claimed_service", ev.ClaimedService)
	if len(ev.Secrets) > 0 {
		add("secrets", ev.Secrets)
	}
	text("state", ev.State)
	text("approver", ev.Approver)
	text("decided_by", ev.DecidedBy)
	if ev.LifetimeSeconds != 0 {
		add("lifetime_seconds", ev.LifetimeSeconds)
	}
	text("reason", ev.Reason)
	text("detail", ev.Detail)
	text("policy_revision", ev.PolicyRevision)
	text("raw", string(ev.Raw))
	log.Info(GrantLogMessage, attrs...)
}
