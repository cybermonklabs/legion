package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// GrantLogSession is the session an audit row was written under, read from the row's own
// enrollment: what a quarterly access review needs to say which agent session did the thing,
// rather than only which enrollment row it hung off. Every field is empty for a row that names
// no enrollment.
type GrantLogSession struct {
	// Kind is the enrollment's kind, session or pod.
	Kind string `json:"kind,omitzero" source:"broker"`
	// SessionID is the Envoy session the enrollment recorded, empty for an enrollment that names
	// none (a pod enrolled before its session had a name, say).
	SessionID string `json:"session_id,omitzero" source:"operator"`
	// RuntimeID is what the enrollment proved it runs on: the box's id for a session, the pod's
	// UID for a pod.
	RuntimeID string `json:"runtime_id,omitzero" source:"operator"`
}

// GrantLogSecret is one secret of a request and how that request's policy evaluation decided it
// (automatic, approval or deny). The review reads which names a session asked for and which of
// them a person had to answer for.
type GrantLogSecret struct {
	// Name is the secret's name as the session asked for it, one the policy serves.
	Name string `json:"name" source:"broker"`
	// Decision is the request_secrets row's decision: automatic, approval or deny.
	Decision string `json:"decision" source:"broker"`
}

// GrantLogEvent is one row of the broker's audit table with the facts frozen for it, everything a
// quarterly access review has to read beside the row: who the session was, who the broker
// verified it to be, what it asked for and who answered, as they stood when the facts were
// frozen. A row the broker appends freezes them in its own transaction (the row's facts column,
// audit.Facts); a row an older broker wrote with none has them frozen once afterwards by the
// expansion's backfill (BackfillAuditFacts), and FactsFrozenAt says when. No enrollment, request
// or launcher credential is read as it is now, so a later change to those rows changes no event.
// The grant-log route's response is this shape — each event is this struct as its JSON tags name
// it, so the route adds no second vocabulary — and LogGrantEvent writes the same fields as one
// INFO line at the moment the broker decides.
//
// A field the row does not have is empty or zero: a row with no enrollment carries no person and
// no session, a row with no request carries no state, approver or secrets. Raw carries the row's
// own detail object whatever its kind, so an audit kind this type says nothing about is still
// readable by whoever reads the review.
//
// Each text field declares who wrote it in a source tag (package audit's redact.go names the
// four). The reason a session signed, the decision's detail, which the model judge may have
// written, and Raw, which can hold a session's and a model's text, are answered and logged as a
// record projection holds them (projected): redacted of every credential of a known shape, Raw by
// its kind's shape (audit.ProjectDetail). The rows they are read from are left as they are.
type GrantLogEvent struct {
	// ID is the audit row's own id, which is also the paging cursor: GrantLogQuery.After.
	ID int64 `json:"id,omitzero"`
	// At is when the row was written.
	At time.Time `json:"at,omitzero"`
	// Kind is the audit row's kind, request.created and grant.revoked among them.
	Kind string `json:"kind" source:"broker"`
	// Actor is who the broker recorded as having done it: session:<enrollment id>,
	// human:<login>, launcher:<credential id>, or the broker itself.
	Actor string `json:"actor" source:"broker"`
	// EnrollmentID is the enrollment the row names, empty for a row that names none (every
	// launcher_credential.* kind).
	EnrollmentID string `json:"enrollment_id,omitzero" source:"broker"`
	// RequestID is the request the row names, empty for a row that names none (a grant.moved
	// row, and every enrollment and launcher-credential kind).
	RequestID string `json:"request_id,omitzero" source:"broker"`
	// GrantID is the grant the row names, empty for a row that names none.
	GrantID string `json:"grant_id,omitzero" source:"broker"`
	// SourceGeneration is the audit generation the row belongs to (audit.source_generation):
	// ids repeat across generations, so the generation and the id together name the row.
	SourceGeneration string `json:"source_generation,omitzero" source:"broker"`
	// Session is the enrollment's own identity: its kind, its session id and its runtime id.
	Session GrantLogSession `json:"session,omitzero"`
	// Person is the operator the enrollment was made for (enrollments.operator): the person of a
	// person's machine session, box or sign-in session, and the person of a pod whose login
	// BROKER_POD_OPERATORS mapped to that person. It is empty for any other pod and for a machine's
	// own session. It is frozen from the enrollment's row and not the person the policy reads
	// now, so it keeps naming that person after the setting drops the pod's account or maps it to
	// another person.
	Person string `json:"person,omitzero" source:"operator"`
	// Service is the service the broker VERIFIED for the request, frozen from the request's own
	// request.created audit row: the service account the enrollment proved still named this
	// service when the request was decided. It is what the policy decided under.
	Service string `json:"service,omitzero" source:"broker"`
	// ClaimedService is the service the enrollment's launcher credential claims
	// (launcher_credentials.service), which the policy does NOT trust: a credential may name a
	// service whose account no longer proves it, and then Service is empty while this is not.
	// The review reads the pair to see a claim the broker refused.
	ClaimedService string `json:"claimed_service,omitzero" source:"operator"`
	// Secrets are the request's secrets and each one's decision, in name order; empty for a row
	// that names no request.
	Secrets []GrantLogSecret `json:"secrets,omitzero"`
	// State is the request's state when the row's facts were frozen: pending, granted, denied,
	// cancelled or expired.
	State string `json:"state,omitzero" source:"broker"`
	// Approver is the login the request's record allows to decide it (requests.allowed_approver),
	// or record.AnyoneApprover for a shared secret; empty when the policy decided the request
	// itself.
	Approver string `json:"approver,omitzero" source:"operator"`
	// DecidedBy is who the request records as having decided it: the approving login, the broker
	// for an expiry, requests.PolicyDeniedActor for a denial the policy made under an approval.
	DecidedBy string `json:"decided_by,omitzero" source:"operator"`
	// LifetimeSeconds is how long the request's grant lasts; zero when the request records none,
	// which is a grant that lasts until its session ends.
	LifetimeSeconds int `json:"lifetime_seconds,omitzero"`
	// Reason is the reason the session signed into its request object, the sentence a person
	// reads on the approval page, answered and logged redacted (projected); the request keeps it
	// as signed.
	Reason string `json:"reason,omitzero" source:"session"`
	// Detail is the request's decision_detail: why it was denied, or why an approval granted
	// nothing. The model judge's refusal is its model's words, so it is answered and logged
	// redacted (projected).
	Detail string `json:"detail,omitzero" source:"model"`
	// FactsFrozenAt is when the expansion's backfill froze the facts of a row an older broker
	// wrote with none (audit_facts_backfill.frozen_at), and zero for a row that holds facts of its
	// own, frozen in the transaction that appended it.
	FactsFrozenAt time.Time `json:"facts_frozen_at,omitzero"`
	// Raw is the audit row's own detail object, projected by its kind (audit.ProjectDetail), so a
	// kind this type says nothing about is still readable and no text a session or a model wrote
	// passes through unredacted, whenever its row was written.
	Raw json.RawMessage `json:"raw,omitzero" source:"session"`
}

// GrantLogQuery is one page of the grant log: the closed period to read, where to resume and how
// many rows to answer.
type GrantLogQuery struct {
	// Since and Until bound the period, half-open: at >= Since and at < Until. A review reads a
	// closed quarter, so the period's end is never now.
	Since, Until time.Time
	// After resumes after the audit row of that id; zero starts at the period's first row.
	After int64
	// Limit bounds the page and is required: it must be positive, and ReadGrantLog refuses
	// anything else (ErrGrantLogLimit) rather than reading a whole quarter into memory for a
	// caller that forgot to say how much of it it wanted.
	Limit int
}

// ErrGrantLogLimit is ReadGrantLog's refusal of a GrantLogQuery whose Limit is zero or less: the
// page's size is required, so that no caller reads a whole period's audit rows by leaving it
// out.
var ErrGrantLogLimit = errors.New("store: the grant log is read a page at a time: Limit must be positive")

// ErrAuditFactsMissing refuses a grant-log page containing a row with SQL NULL facts and no
// matching one-time backfill. ReadGrantLog names that row's generation and id, returns no events
// and never reconstructs its facts from live rows.
var ErrAuditFactsMissing = errors.New("store: an audit row has no frozen facts")

// MaxGrantLogPage is the largest page the grant log is read in: the route holds every larger
// limit at it (api's grantLogLimit is this constant), and ReadGrantLog sizes its slice for it
// before it has read a row. The limit itself stays the caller's — it is what the SQL's `limit $4`
// holds the read to, so what a query answers is what it always answered — and only the
// allocation is capped, because Limit arrives unchecked and a caller asking for a billion rows
// of a period holding five would otherwise have the store reserve a billion GrantLogEvents. So
// every page a caller can really ask for is allocated once and grows no further; a limit above
// this one reads its rows through append, which is the cheaper of the two mistakes.
const MaxGrantLogPage = 1000

// readGrantLog is the one SQL read behind the grant log, a legacy page: the period's rows past a
// numeric id cursor, at most the limit of them, answered in id order. Its materialized page
// subquery applies both bounds of the period and `id > after`, orders, and takes the limit, all
// before the backfill join, so the join reads the page's own rows and no others.
//
// The page's order is that of the one btree_gist index audit_legacy_id_gist, on (at, id,
// (id >> 32), (id & 4294967295::bigint)): the distance of the id's high 32 bits from the
// cursor's, then the distance of its low 32 bits from zero. A GiST scan of that index answers it
// with no sort, held by its index conditions to the period and to the ids past the cursor. For
// every id past the cursor the high half is at least the cursor's, so the first distance grows
// with the high half and, where it is equal, the low half decides: the order is the ids' own.
// The plain `id <-> after` would ask the same of one key, but btree_gist computes a GiST distance
// in float8, whose 53 bits cannot tell some ids above 2^53 apart: the scan ties them and may
// answer the larger first, so a page could end on the larger id and the next page's cursor pass
// over the smaller. Each half is below 2^32, so each of the two distances is exact. The page's
// rows are then answered in id order whatever plan read them.
//
// Audit ids come from a bigserial when a row is inserted, so id order is the order the rows took
// their ids, which is neither the order their transactions committed in nor, between
// transactions, the order of their at.
//
// Each row supplies its own facts, including an explicit empty object or JSON null. Only SQL
// NULL facts read the one-time backfill, joined by generation, id and at so the same read works
// on the partitioned source. No live identity or state table participates in this read.
const readGrantLog = `with page as materialized (
		select id, at, kind, actor, enrollment_id, request_id, grant_id, source_generation, facts, detail
		from audit
		where at >= $1 and at < $2 and id > $3::bigint
		order by (id >> 32) <-> ($3::bigint >> 32), (id & 4294967295::bigint) <-> 0::bigint
		limit $4
	)
	select a.id, a.at, a.kind, a.actor,
		coalesce(a.enrollment_id::text, ''), coalesce(a.request_id::text, ''), coalesce(a.grant_id::text, ''),
		a.source_generation::text, coalesce(a.facts, b.facts), b.frozen_at,
		a.facts is null and b.audit_id is null, a.detail
	from page a
	left join lateral (
		select b.facts, b.frozen_at, b.audit_id
		from audit_facts_backfill b
		where a.facts is null
			and (b.source_generation, b.audit_id, b.at) = (a.source_generation, a.id, a.at)
		offset 0
	) b on true
	order by a.id`

// ReadGrantLog answers the audit rows of q's period in id order with their frozen facts, from
// each row's own facts column or its one-time legacy backfill. It reads no live identity or state
// table. A selected row with missing facts fails the whole page with ErrAuditFactsMissing, naming
// only its generation and id. It is the one read behind the grant-log route; readGrantLog says
// how it selects and orders a page, and why. Each event is answered as a record projection holds
// it (projected): a row's detail that is no JSON fails the read, naming the row, rather than being
// answered unredacted.
//
// A page holds at most q.Limit rows; the caller reads the next page with After set to the last
// row's ID, and has read the period whole when a page comes back short. A limit of zero or less
// is refused (ErrGrantLogLimit): a quarter's audit rows are more than one answer should hold, so
// the size of the page is the caller's to state and not this read's to guess.
//
// It holds a work connection (WorkPool) only while it reads the page's rows: it scans every row,
// closes the rows, which gives the connection back to the pool, and only then projects each
// event. The projection parses and writes each row's detail whole, so it is most of the page's
// work for a row of megabytes, and a page that projects with no connection held leaves that
// connection to the audit exporter meanwhile. The answer and its order are those of projecting
// each row as it is read. The grant-log route bounds how many pages of one process read at once
// (api.GrantLogPageBound, at most WorkPoolSize-1), so pages never hold every work connection.
func ReadGrantLog(ctx context.Context, st *Store, q GrantLogQuery) ([]GrantLogEvent, error) {
	if q.Limit <= 0 {
		return nil, fmt.Errorf("%w: %d", ErrGrantLogLimit, q.Limit)
	}
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := pool.Query(ctx, readGrantLog, q.Since, q.Until, q.After, q.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	// A page the SQL's limit allows is read into one allocation, up to the cap above.
	events := make([]GrantLogEvent, 0, min(q.Limit, MaxGrantLogPage))
	for rows.Next() {
		var ev GrantLogEvent
		var facts, raw []byte
		var frozenAt pgtype.Timestamptz
		var missing bool
		if err := rows.Scan(&ev.ID, &ev.At, &ev.Kind, &ev.Actor,
			&ev.EnrollmentID, &ev.RequestID, &ev.GrantID, &ev.SourceGeneration,
			&facts, &frozenAt, &missing, &raw); err != nil {
			return nil, err
		}
		if missing {
			return nil, fmt.Errorf("%w: %s/%d", ErrAuditFactsMissing, ev.SourceGeneration, ev.ID)
		}
		// The facts decode as audit.Facts, so a key that is no fact is ignored as before, but the
		// secrets decode straight into the event's own type: the outer field hides the embedded one
		// for the same key, and the slice is decoded once and never copied.
		var f struct {
			audit.Facts
			Secrets []GrantLogSecret `json:"secrets,omitzero"`
		}
		if err := json.Unmarshal(facts, &f); err != nil {
			return nil, err
		}
		ev.Session, ev.Person, ev.Service, ev.ClaimedService = GrantLogSession(f.Session), f.Person, f.Service, f.ClaimedService
		ev.Secrets, ev.State, ev.Approver, ev.DecidedBy = f.Secrets, f.State, f.Approver, f.DecidedBy
		ev.LifetimeSeconds, ev.Reason, ev.Detail = f.LifetimeSeconds, f.Reason, f.Detail
		if frozenAt.Valid {
			ev.FactsFrozenAt = frozenAt.Time
		}
		ev.Raw = json.RawMessage(raw)
		events = append(events, ev)
	}
	// Every row is read: closing the rows gives the work connection back before any projection.
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range events {
		if events[i], err = events[i].projected(); err != nil {
			return nil, fmt.Errorf("store: the grant log's audit row %d: %w", events[i].ID, err)
		}
	}
	return events, nil
}

// projected is ev as a record projection answers and logs it: the reason the session signed and
// the decision's detail, which the model judge may have written, each redacted of every
// credential of a known shape, and Raw projected by its kind (audit.ProjectDetail), in a copy.
// Raw is nil, and the error says why, where the detail is no JSON and so no part of it can be told
// safe.
func (ev GrantLogEvent) projected() (GrantLogEvent, error) {
	var known audit.Redactor
	ev.Reason, ev.Detail = known.Text(ev.Reason).String(), known.Text(ev.Detail).String()
	raw, err := audit.ProjectDetail(audit.Kind(ev.Kind), ev.Raw)
	ev.Raw = raw
	return ev, err
}

// GrantLogMessage opens the one line the broker logs, at INFO, for each request decision and each
// grant end (LogGrantEvent). A deployment's log pipeline can collect it and keep it, so that the
// decisions of a period can be read without the database. The operate guide documents its text,
// so the text changes only with that guide, as policy.RefusedMessage's and
// requests.MintFailedMessage's do. No broker metric counts the line, and no alert this repository
// describes reads it: a person reads a period's decisions from the log.
const GrantLogMessage = "broker: grant log"

// LogGrantEvent writes ev on log as the broker's one grant-log line: the event's own fields, each
// as its own attribute of its own, and a field the event does not hold left out, so the line names
// what the writer had in hand and claims nothing else. log is the logger the line is written to,
// and the line goes there and nowhere else. It is the only writer of that line, as ReadGrantLog is
// the only reader of the rows behind it, which is what lets one test pin the two constructions
// against each other.
//
// The line holds ev as ReadGrantLog answers it (projected): the reason a session signed, the
// decision's detail and the row's detail redacted of every credential of a known shape, each
// detail by its kind's shape. A detail that is no JSON is left out of the line, as a detail that
// does not marshal is left out by the request machine that hands it here, rather than failing a
// call whose transaction already committed; the audit row is the record.
//
// A line is lost if the process dies between the transaction's commit and this call. That is the
// right way round: the audit row is the record the review reads, and the line is the copy the log
// pipeline keeps.
func LogGrantEvent(log *slog.Logger, ev GrantLogEvent) {
	ev, _ = ev.projected()
	attrs := make([]any, 0, 21)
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
	text("source_generation", ev.SourceGeneration)
	if ev.Session != (GrantLogSession{}) {
		add("session", ev.Session)
	}
	text("person", ev.Person)
	text("service", ev.Service)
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
	if !ev.FactsFrozenAt.IsZero() {
		add("facts_frozen_at", ev.FactsFrozenAt)
	}
	text("raw", string(ev.Raw))
	log.Info(GrantLogMessage, attrs...)
}
