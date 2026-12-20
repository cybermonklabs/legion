package requests

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/store"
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
	// AuditReason is the reason the audit row's detail names; "" leaves it out, and with no
	// PolicyRevision either the row's detail is the empty object (auditRow).
	AuditReason string
	// PolicyRevision is the committed policy revision a decision of the policy's ended the request
	// under, the revision of the set its fence held to the head (denyUndecidable): the request's
	// policy_revision, and the policy_revision of its audit row's detail and of its grant-log line.
	// 0, for every end that is no such decision, leaves the request's policy_revision as it was
	// and writes the field nowhere.
	PolicyRevision int64
}

// auditRow is the audit row endPendingRequests appends for r, a request end ended: its kind is
// request.<State>, and its detail names AuditReason and, where end names a revision, PolicyRevision
// as policy_revision, the exact decimal string every decision's row carries (revisionText).
// endedRequestLogEvent logs the same row's detail as its grant-log line's raw.
func (end requestEnd) auditRow(r endedRequest) audit.RequestEnded {
	return audit.RequestEnded{
		Kind: audit.Kind("request." + end.State), EnrollmentID: r.EnrollmentID, RequestID: r.ID, Actor: end.Actor,
		Detail: audit.RequestEndDetail{PolicyRevision: revisionText(end.PolicyRevision), Reason: end.AuditReason},
	}
}

// endedRequest is one request endPendingRequests ended.
type endedRequest struct {
	ID           string
	EnrollmentID string
	RecordID     *string
}

// endPendingRequestsStatement is one statement: the request rows and their records' events are
// written together or not at all, and it answers the requests it ended, whose audit rows
// endPendingRequests then appends in the same transaction (store.AppendAudit).
const endPendingRequestsStatement = `with ended as (
	update requests set state=$2::text, decided_at=coalesce($3::timestamptz, now()), decided_by=$4::text, decision_detail=$5::text,
		policy_revision=coalesce($7::bigint, policy_revision)
	where state='pending' and %s
	returning id, enrollment_id, record_id
), recorded as (
	insert into credential_request_events (record_id, event, actor, detail)
	select record_id, $2::text, $6::text, $5::text from ended where record_id is not null
)
select id, enrollment_id, record_id from ended`

// endPendingRequests moves the requests scope selects that are still pending to end.State inside
// tx, writing in the same statement, for a request with a credential-request record, the record's
// terminal event, and then, once that statement's rows are read and closed, each ended request's
// audit row (requestEnd.auditRow) in tx. A request no longer pending is left as it is. It is how
// every writer but a decision of a person's or the judge's (Machine.ApplyPageDecision and
// ApplyJudgeDecision, which write their own event) ends a pending request: the requesting
// session's cancel (Cancel), the sweep's expiry and its denial of what a broker with
// BROKER_SIGNIN=off can never put to a person (expirePending, and denyUndecidable in a fenced
// transaction, naming its revision), Create's end of a request signed for another broker address
// (endSignedForAnotherBroker), and an enrollment's end (PendingEnder). Each writes the record's
// event with the request's transition, but no reader relies on that event being there, since a
// database can hold requests an older broker cancelled without one: Machine.PendingForApprover
// and ReadRecord take an agent_secret record's state from its request row, and
// record.ChainVerifier releases only on the approved event a decision writes.
func endPendingRequests(ctx context.Context, tx pgx.Tx, scope pendingScope, arg any, end requestEnd) ([]endedRequest, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(endPendingRequestsStatement, pendingScopeWhere[scope]),
		arg, end.State, end.DecidedAt, end.DecidedBy, end.Detail, end.Actor, nullable(end.PolicyRevision))
	if err != nil {
		return nil, err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowToStructByPos[endedRequest])
	if err != nil {
		return nil, err
	}
	events := make([]audit.Event, len(ended))
	for i, r := range ended {
		events[i] = end.auditRow(r)
	}
	if err := store.AppendAudit(ctx, tx, events...); err != nil {
		return nil, err
	}
	return ended, nil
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
// its audit row also gives as its reason (requestEnd.AuditReason). It answers how many it cancelled, and commits nothing.
func (PendingEnder) EndPendingRequests(ctx context.Context, tx pgx.Tx, enrollmentID, actor, reason string) (int, error) {
	detail := enrollmentEndedDetail + reason
	ended, err := endPendingRequests(ctx, tx, requestsOfEnrollment, enrollmentID, requestEnd{
		State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: detail, AuditReason: detail,
	})
	return len(ended), err
}
