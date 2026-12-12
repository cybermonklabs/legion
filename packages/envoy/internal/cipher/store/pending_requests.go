package store

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// PendingScope selects the pending requests EndPendingRequests ends, by comparing one column with
// its argument.
type PendingScope int

const (
	// RequestByID is the one request whose id is the argument.
	RequestByID PendingScope = iota
	// RequestsOfEnrollment is every request of the enrollment whose id is the argument.
	RequestsOfEnrollment
	// RequestsPastDeadline is every request whose pending_expires_at is before the argument, a
	// time.Time.
	RequestsPastDeadline
	// RequestsByIDs is every request whose id is in the argument, a []string of request ids.
	RequestsByIDs
)

var pendingScopeWhere = [...]string{
	RequestByID:          "id = $1",
	RequestsOfEnrollment: "enrollment_id = $1",
	RequestsPastDeadline: "pending_expires_at < $1",
	RequestsByIDs:        "id = any($1::uuid[])",
}

// RequestEnd is how EndPendingRequests ends each request it selects.
type RequestEnd struct {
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
	// AuditReason is the reason the audit row's detail names; "" leaves the empty object.
	AuditReason string
}

// Audit is the audit row end writes for the request r it ended.
func (end RequestEnd) Audit(r EndedRequest) audit.RequestEnded {
	return audit.RequestEnded{
		Kind: audit.Kind("request." + end.State), EnrollmentID: r.EnrollmentID, RequestID: r.ID, Actor: end.Actor,
		Detail: audit.RequestEndDetail{Reason: end.AuditReason},
	}
}

// EndedRequest is one request EndPendingRequests ended.
type EndedRequest struct {
	ID           string
	EnrollmentID string
	RecordID     *string
}

// endPendingRequests is one statement: the request rows and their records' events are written
// together or not at all, and it answers the requests it ended, whose audit rows EndPendingRequests
// then appends in the same transaction.
const endPendingRequests = `with ended as (
	update requests set state=$2::text, decided_at=coalesce($3::timestamptz, now()), decided_by=$4::text, decision_detail=$5::text
	where state='pending' and %s
	returning id, enrollment_id, record_id
), recorded as (
	insert into credential_request_events (record_id, event, actor, detail)
	select record_id, $2::text, $6::text, $5::text from ended where record_id is not null
)
select id, enrollment_id, record_id from ended`

// EndPendingRequests moves the requests scope selects that are still pending to end.State inside
// tx, writing in the same statement, for a request with a credential-request record, the record's
// terminal event, and then, once that statement's rows are read and closed, each ended request's
// audit row (end.Audit) in tx. A request no longer pending is left as it is. It is how every
// writer but a decision (requests.Machine.ApplyPageDecision and ApplyJudgeDecision, which write
// their own event) ends a pending request: the requesting session's cancel, the sweeper's expiry
// and its denial of what a broker with BROKER_SIGNIN=off can never put to a person, and an
// enrollment's end. Each writes the record's event with the request's transition, but no reader
// relies on that event being there, since a database can hold requests an older broker cancelled
// without one: requests.Machine.PendingForApprover and ReadRecord take an agent_secret record's
// state from its request row, and record.ChainVerifier releases only on the approved event a
// decision writes.
func EndPendingRequests(ctx context.Context, tx pgx.Tx, scope PendingScope, arg any, end RequestEnd) ([]EndedRequest, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(endPendingRequests, pendingScopeWhere[scope]),
		arg, end.State, end.DecidedAt, end.DecidedBy, end.Detail, end.Actor)
	if err != nil {
		return nil, err
	}
	ended, err := pgx.CollectRows(rows, pgx.RowToStructByPos[EndedRequest])
	if err != nil {
		return nil, err
	}
	events := make([]audit.Event, len(ended))
	for i, r := range ended {
		events[i] = end.Audit(r)
	}
	if err := AppendAudit(ctx, tx, nil, events...); err != nil {
		return nil, err
	}
	return ended, nil
}
