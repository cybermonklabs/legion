package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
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
	// AuditDetail is the audit row's detail, with policy_revision beside it where PolicyRevision
	// names one (auditRow); nil and no revision write {}, the column's default.
	AuditDetail map[string]any
	// PolicyRevision is the committed policy revision that ended the request: the one a denial of
	// the policy's was decided under, or the one that took the request's name away. It is the
	// request's policy_revision, and the policy_revision of its audit row's detail and of its
	// grant-log line. 0, for every other end, leaves the request's policy_revision as it was and
	// writes the field nowhere.
	PolicyRevision int64
}

// auditRow is the detail of the audit row EndPendingRequests writes for each request end ends:
// AuditDetail, with PolicyRevision beside it as policy_revision, the exact decimal string every
// decision's row carries, where end names a revision, and {}, the column's default, where neither
// holds anything. LogEvent logs the same object as the row's grant-log line's raw.
func (end RequestEnd) auditRow() map[string]any {
	switch {
	case end.PolicyRevision == 0 && end.AuditDetail == nil:
		return map[string]any{}
	case end.PolicyRevision == 0:
		return end.AuditDetail
	}
	row := make(map[string]any, len(end.AuditDetail)+1)
	maps.Copy(row, end.AuditDetail)
	row["policy_revision"] = policyrev.Head{Revision: end.PolicyRevision}.RevisionString()
	return row
}

// LogEvent is one request EndPendingRequests has just ended as end says, as its grant-log line: the
// transition that statement wrote, who it recorded as deciding it (nobody, for an expiry the broker
// made) and the detail it gave the request, which is also what the route reads back off the request
// row. It is built from the very end the statement was given, so the line and the row it stands for
// cannot drift. Its Raw is the audit row's detail, {} where the end gives none, never null.
func (end RequestEnd) LogEvent(enrollmentID, requestID string) GrantLogEvent {
	ev := GrantLogEvent{
		Kind: "request." + end.State, Actor: end.Actor, EnrollmentID: enrollmentID, RequestID: requestID,
		State: end.State, Detail: end.Detail,
	}
	if end.DecidedBy != nil {
		ev.DecidedBy = *end.DecidedBy
	}
	if end.PolicyRevision != 0 {
		ev.PolicyRevision = policyrev.Head{Revision: end.PolicyRevision}.RevisionString()
	}
	// A detail is strings, which always marshal; one that somehow did not is left out of the line,
	// since the row it stands for is already committed.
	ev.Raw, _ = json.Marshal(end.auditRow())
	return ev
}

// EndedRequest is one request EndPendingRequests ended.
type EndedRequest struct {
	ID           string
	EnrollmentID string
	RecordID     *string
}

// endPendingRequestsStatement is one statement: the request rows, their audit rows, and their
// records' events are written together or not at all.
const endPendingRequestsStatement = `with ended as (
	update requests set state=$2::text, decided_at=coalesce($3::timestamptz, now()), decided_by=$4::text, decision_detail=$5::text,
		policy_revision=coalesce(nullif($8::bigint, 0), policy_revision)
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

// EndPendingRequests moves the requests scope selects that are still pending to end.State inside
// tx, writing in the same statement each one's audit row and, for a request with a
// credential-request record, the record's terminal event. A request no longer pending is left as
// it is. It is how every writer but a decision of a person's or the judge's
// (requests.Machine.ApplyPageDecision and ApplyJudgeDecision, which write their own event) ends a
// pending request: the requesting session's cancel, the sweep's expiry and its denial of what a
// broker with BROKER_SIGNIN=off can never put to a person, Create's end of a request signed for
// another broker address, an enrollment's end (requests.PendingEnder), and a policy change that
// takes the request's name away (endUsesOf). Each writes the record's event with the request's
// transition, but no reader relies on that event being there, since a database can hold requests an
// older broker cancelled without one: requests.Machine's PendingForApprover and ReadRecord take an
// agent_secret record's state from its request row, and record.ChainVerifier releases only on the
// approved event a decision writes.
func EndPendingRequests(ctx context.Context, tx pgx.Tx, scope PendingScope, arg any, end RequestEnd) ([]EndedRequest, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(endPendingRequestsStatement, pendingScopeWhere[scope]),
		arg, end.State, end.DecidedAt, end.DecidedBy, end.Detail, end.Actor, end.auditRow(), end.PolicyRevision)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EndedRequest])
}

// EndGrants ends for good each of grantIDs that nobody has revoked yet, as actor, with one
// grant.revoked audit row of detail for each, in one statement of tx. It is how the policy ends a
// grant: a release that finds what was granted cannot come back (requests.Machine's endGrant), and
// a policy change that takes the grant's name away (endUsesOf). It answers the grant-log line of
// each grant it ended, for its caller to log once tx has committed. A grant another writer revoked
// first is left as it is, with no second audit row and no line.
func EndGrants(ctx context.Context, tx pgx.Tx, grantIDs []string, actor string, detail map[string]any) ([]GrantLogEvent, error) {
	raw, err := json.Marshal(detail)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `with ended as (
		update grants set revoked_at=now(), revoked_by=$2::text where id = any($1::uuid[]) and revoked_at is null
		returning id, enrollment_id, request_id
	), audited as (
		insert into audit (kind, enrollment_id, request_id, grant_id, actor, detail)
		select 'grant.revoked', enrollment_id, request_id, id, $2::text, $3::jsonb from ended
	)
	select id::text, enrollment_id::text, request_id::text from ended`, grantIDs, actor, raw)
	if err != nil {
		return nil, err
	}
	revision, _ := detail["policy_revision"].(string)
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (GrantLogEvent, error) {
		ev := GrantLogEvent{Kind: "grant.revoked", Actor: actor, PolicyRevision: revision, Raw: raw}
		return ev, row.Scan(&ev.GrantID, &ev.EnrollmentID, &ev.RequestID)
	})
}
