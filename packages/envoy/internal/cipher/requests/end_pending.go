package requests

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
)

// pendingScope selects the pending requests endPendingRequests ends, by comparing one column with
// its argument.
type pendingScope int

const (
	// requestByID is the one request whose id is the argument.
	requestByID pendingScope = iota
	// requestsOfEnrollment is every request of the enrollment whose id is the argument.
	requestsOfEnrollment
	// requestsPastDeadline is every request whose pending_expires_at is before the argument, a
	// time.Time.
	requestsPastDeadline
	// requestsByIDs is every request whose id is in the argument, a []string of request ids.
	requestsByIDs
)

var pendingScopeWhere = [...]string{
	requestByID:          "id = $1",
	requestsOfEnrollment: "enrollment_id = $1",
	requestsPastDeadline: "pending_expires_at < $1",
	requestsByIDs:        "id = any($1::uuid[])",
}

// requestEnd is how endPendingRequests ends each request it selects.
type requestEnd struct {
	// State is "cancelled", "expired" or "denied": the request's new state, its record's event,
	// and its audit row's kind, request.<State>.
	State string
	// Actor names who ended the request, on its audit row and its record's event.
	Actor string
	// DecidedBy is the request's decided_by; nil leaves it null.
	DecidedBy *string
	// DecidedAt is the request's decided_at; nil is Postgres's now().
	DecidedAt *time.Time
	// Detail is the request's decision_detail and its record event's detail.
	Detail string
	// AuditDetail is the audit row's detail, with policy_revision beside it where PolicyRevision
	// names one (auditRow); nil and no revision write {}, the column's default.
	AuditDetail map[string]any
	// PolicyRevision is the committed policy revision a decision of the policy's ended the request
	// under, the revision of the set its fence held to the head (denyUndecidable): the request's
	// policy_revision, and the policy_revision of its audit row's detail and of its grant-log line.
	// 0, for every end that is no such decision, leaves the request's policy_revision as it was
	// and writes the field nowhere.
	PolicyRevision int64
}

// auditRow is the detail of the audit row endPendingRequests writes for each request end ends:
// AuditDetail, with PolicyRevision beside it as policy_revision, the exact decimal string every
// decision's row carries (revisionText), where end names a revision, and {}, the column's default,
// where neither holds anything. endedRequestLogEvent logs the same object as the row's grant-log
// line's raw.
func (end requestEnd) auditRow() auditDetail {
	revision := revisionText(end.PolicyRevision)
	switch {
	case revision == "" && end.AuditDetail == nil:
		return auditDetail{}
	case revision == "":
		return end.AuditDetail
	}
	row := make(auditDetail, len(end.AuditDetail)+1)
	maps.Copy(row, end.AuditDetail)
	row["policy_revision"] = revision
	return row
}

// endedRequest is one request endPendingRequests ended.
type endedRequest struct {
	ID           string
	EnrollmentID string
	RecordID     *string
}

// endPendingRequestsStatement is one statement: the request rows, their audit rows, and their
// records' events are written together or not at all.
const endPendingRequestsStatement = `with ended as (
	update requests set state=$2::text, decided_at=coalesce($3::timestamptz, now()), decided_by=$4::text, decision_detail=$5::text,
		policy_revision=coalesce($8::bigint, policy_revision)
	where state='pending' and %s
	returning id, enrollment_id, record_id
), audited as (
	insert into audit (kind, enrollment_id, request_id, actor, detail)
	select 'request.' || $2::text, enrollment_id, id, $6::text, $7::jsonb from ended
), recorded as (
	insert into credential_request_events (record_id, event, actor, detail)
	select record_id, $2::text, $6::text, $5::text from ended where record_id is not null
)
select id, enrollment_id, record_id from ended`

// endedRequestWakesQuery answers, for each request of $1 that is owed a receipt, the session it
// goes to: its session as the broker holds it everywhere (storedRequestSession), which is the
// session its enrollment records, whatever the request named, and for an enrollment that records
// none, as a person's sign-in on a machine records none, the session the request named when it
// was made. A request with neither is owed none. Neither is a request of a revoked enrollment,
// unless the enrollment ended dormant, as carriesForItsSession in package enroll reads it: a box
// whose lease lapsed leaves its pending request standing for its session, which still hears of
// the request's end.
//
// It must be a statement of its own, after endPendingRequestsStatement in the same READ COMMITTED
// transaction. An adoption moves a box's requests, overdue ones too, to the enrollment that
// replaces it in one transaction, so that statement can wait on a request the adoption holds and
// end it under the adopting enrollment; a join in that statement reads its first snapshot, which
// does not hold that enrollment, and would find no session. This statement takes a snapshot of its
// own, which does.
var endedRequestWakesQuery = `select r.id::text, ` + storedRequestSession + `
	from requests r join enrollments e on e.id = r.enrollment_id
		and (e.revoked_at is null or e.dormant_since is not null)
	where r.id = any($1::uuid[]) and ` + storedRequestSession + ` is not null`

// endedRequestWake is one receipt an ended request is owed: the request and the session it goes to.
type endedRequestWake struct {
	RequestID string
	SessionID string
}

// endedRequestWakes reads, in tx, the receipt each of ended is owed (endedRequestWakesQuery); a
// request owed none has no row.
func endedRequestWakes(ctx context.Context, tx pgx.Tx, ended []endedRequest) ([]endedRequestWake, error) {
	if len(ended) == 0 {
		return nil, nil
	}
	ids := make([]string, len(ended))
	for i, r := range ended {
		ids[i] = r.ID
	}
	rows, err := tx.Query(ctx, endedRequestWakesQuery, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[endedRequestWake])
}

// endPendingRequests moves the requests scope selects that are still pending to end.State inside
// tx, writing in the same statement each one's audit row and, for a request with a
// credential-request record, the record's terminal event. A request no longer pending is left as
// it is. It is how every writer but a decision of a person's or the judge's
// (Machine.ApplyPageDecision and ApplyJudgeDecision, which write their own event) ends a pending
// request: the requesting session's cancel (Cancel), the sweep's expiry and its denial of what a
// broker with BROKER_SIGNIN=off can never put to a person (ExpirePending, and denyUndecidable in a
// fenced transaction, naming its revision), Create's end of a request signed for another broker
// address (endSignedForAnotherBroker), and an enrollment's end (PendingEnder). Each writes the
// record's event with the request's transition, but no reader relies on that event being there,
// since a database can hold requests an older broker cancelled without one:
// Machine.PendingForApprover and ReadRecord take an agent_secret record's state from its request
// row, and record.ChainVerifier releases only on the approved event a decision writes.
func endPendingRequests(ctx context.Context, tx pgx.Tx, scope pendingScope, arg any, end requestEnd) ([]endedRequest, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(endPendingRequestsStatement, pendingScopeWhere[scope]),
		arg, end.State, end.DecidedAt, end.DecidedBy, end.Detail, end.Actor, end.auditRow(), nullable(end.PolicyRevision))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[endedRequest])
}

// PendingEnder is the enroll.PendingEnder an enroll.Service ends an enrollment's pending requests
// through (enroll.New): the requests package is the one writer of the record tables, and package
// enroll, which it imports, cannot write them itself. cmd/cipherd wires it. It holds nothing, and
// it runs in the transaction of the enrollment's end, so the requests end with the enrollment or
// not at all.
type PendingEnder struct{}

var _ enroll.PendingEnder = PendingEnder{}

// enrollmentEndedDetail opens the detail of each request an enrollment's end cancels, before the
// reason the enrollment ended: the request's decision_detail, its record's cancelled event's
// detail, and the reason of its request.cancelled audit row.
const enrollmentEndedDetail = "the requesting enrollment ended: "

// EndPendingRequests cancels, in tx, every request still pending under enrollmentID
// (endPendingRequests): actor decided it, and its detail is enrollmentEndedDetail and reason, which
// its audit row also gives under "reason". It answers how many it cancelled, and commits nothing.
func (PendingEnder) EndPendingRequests(ctx context.Context, tx pgx.Tx, enrollmentID, actor, reason string) (int, error) {
	detail := enrollmentEndedDetail + reason
	ended, err := endPendingRequests(ctx, tx, requestsOfEnrollment, enrollmentID, requestEnd{
		State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: detail, AuditDetail: map[string]any{"reason": detail},
	})
	return len(ended), err
}
