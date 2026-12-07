package requests

import (
	"context"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// The stages of a decision attempt at which it calls Machine.DecisionHook.
const (
	// DecisionBeforeRequestLock is just before the attempt's transaction locks the request's row.
	DecisionBeforeRequestLock = "before the request lock"
	// DecisionRequestLocked is once the attempt holds the request's row lock, before it writes the
	// decision or its grant.
	DecisionRequestLocked = "request locked"
)

// legionEpochActor is who a raise of project's Legion epoch to epoch records as having revoked,
// ended and raised: legion-epoch:<project>/<epoch>, on each row it writes and each line it logs.
func legionEpochActor(project string, epoch int64) string {
	return "legion-epoch:" + epochfence.Epoch{Project: project, Value: epoch}.String()
}

// fenceAccount is the fence's account of a request whose enrollment a launcher login of subject
// made (epochfence.Account), "" for a subject that is no ServiceAccount and for none: a login a
// person approved, whose requests are served as before whatever epoch they carry.
func fenceAccount(subject string) string {
	account, _ := epochfence.Account(subject)
	return account
}

// storedEpoch is the Legion epoch a request row stores in legion_project and legion_epoch, nil for
// a row that stores none (both null, as the row's check holds them).
func storedEpoch(project *string, value *int64) *epochfence.Epoch {
	if project == nil || value == nil {
		return nil
	}
	return &epochfence.Epoch{Project: *project, Value: *value}
}

// epochColumns is e as a request row's legion_project and legion_epoch, both nil for none.
func epochColumns(e *epochfence.Epoch) (*string, *int64) {
	if e == nil {
		return nil, nil
	}
	return &e.Project, &e.Value
}

// sameEpoch reports whether two requests were made at one Legion epoch: both at none, or both at
// the same project and epoch. A live grant is handed back, and a pending request joined, only for
// a request of the same epoch (CreateWithEpoch), so no grant serves two epochs.
func sameEpoch(a, b *epochfence.Epoch) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// olderPendingRequests locks FOR UPDATE each pending request of a project at a lower epoch than $2
// that a session under the launcher login of the subject $3 made, the requests a raise ends. FOR
// UPDATE OF r locks the request rows alone: neither the enrollment nor the login is written.
const olderPendingRequests = `select r.id::text from requests r
	join enrollments e on e.id = r.enrollment_id
	join launcher_credentials c on c.id = e.launcher_credential_id
	where r.state = 'pending' and r.legion_project = $1 and r.legion_epoch < $2 and c.subject = $3
	order by r.id
	for update of r`

// olderLiveGrants is each live grant, not revoked and not expired, of a request of a project at a
// lower epoch than $2 that a session under the launcher login of the subject $3 made, the grants a
// raise revokes. It reads every grant of such a request, whether its enrollment is live or not: a
// dormant enrollment's grant is carried to the session's next enrollment (enroll.Service.adopt),
// so it is revoked too. The expiry is the column form, the one the broker's live grants are read
// by (grants_live_expiry, store/migrations/0057_grants_request_and_live_expiry.up.sql).
const olderLiveGrants = `select g.id::text from grants g
	join requests r on r.id = g.request_id
	join enrollments e on e.id = r.enrollment_id
	join launcher_credentials c on c.id = e.launcher_credential_id
	where g.revoked_at is null and (g.expires_at is null or g.expires_at > now())
		and r.legion_project = $1 and r.legion_epoch < $2 and c.subject = $3
	order by g.id`

// RevokeBelow is the revocation of a raise of account's Legion epoch for project to epoch, inside
// the raise's transaction tx (epochfence.Raise). It first locks FOR UPDATE and ends each pending
// request of a lower epoch of that account and project, and only then reads and revokes each live
// grant of a lower epoch of that account and project: the grants of requests approved before the
// raise, and a grant a decision made of a request it locked before the raise did. A decision that
// holds its request's lock first makes the raise wait on that row, and its grant has committed
// when the raise reads the grants; a decision that comes after finds its request ended. The
// account is the launcher login subject behind each request's enrollment (epochfence.Subject,
// Account's inverse), the one the request's writes are fenced by.
//
// A request is ended as a session's cancel ends one, request.cancelled
// (store.EndPendingRequests), and a grant revoked as a session's own revoke revokes one, a
// grant.revoked row with an empty detail (revokeGrantTx), each naming the actor
// legion-epoch:<project>/<epoch>. The answer's Log writes the grant-log line of each of those rows,
// as those writers write them, and is called once tx has committed.
func (m *Machine) RevokeBelow(ctx context.Context, tx pgx.Tx, account, project string, epoch int64) (epochfence.Revoked, error) {
	subject := epochfence.Subject(account)
	actor := legionEpochActor(project, epoch)
	rows, err := tx.Query(ctx, olderPendingRequests, project, epoch, subject)
	if err != nil {
		return epochfence.Revoked{}, err
	}
	pending, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return epochfence.Revoked{}, err
	}
	detail := "ended by the raise of project " + project + "'s Legion epoch to " + strconv.FormatInt(epoch, 10) + ", above the epoch it was made at"
	end := store.RequestEnd{State: "cancelled", Actor: actor, DecidedBy: &actor, Detail: detail, AuditDetail: map[string]any{"reason": detail}}
	var ended []store.EndedRequest
	if len(pending) > 0 {
		if ended, err = store.EndPendingRequests(ctx, tx, store.RequestsByIDs, pending, end); err != nil {
			return epochfence.Revoked{}, err
		}
	}
	rows, err = tx.Query(ctx, olderLiveGrants, project, epoch, subject)
	if err != nil {
		return epochfence.Revoked{}, err
	}
	live, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return epochfence.Revoked{}, err
	}
	type revokedGrant struct{ id, enrollmentID, requestID string }
	var revoked []revokedGrant
	for _, id := range live {
		enrollmentID, requestID, ok, err := revokeGrantTx(ctx, tx, id, actor, auditDetail{})
		if err != nil {
			return epochfence.Revoked{}, err
		}
		if ok {
			revoked = append(revoked, revokedGrant{id: id, enrollmentID: enrollmentID, requestID: requestID})
		}
	}
	out := epochfence.Revoked{Log: func() {
		for _, r := range ended {
			store.LogGrantEvent(m.logger(), endedRequestLogEvent(end, r.EnrollmentID, r.ID))
		}
		for _, g := range revoked {
			m.logGrantRow("grant.revoked", actor, enrollmentRow{ID: g.enrollmentID}, g.requestID, g.id, rawJSON(auditDetail{}))
		}
	}}
	for _, r := range ended {
		out.Requests = append(out.Requests, r.ID)
	}
	for _, g := range revoked {
		out.Grants = append(out.Grants, g.id)
	}
	return out, nil
}

// NoteRaised writes a raise's own audit row inside its transaction tx: legion_epoch.raised, as
// legion-epoch:<project>/<epoch>, naming no enrollment, request or grant, with the account, the
// project, the epoch the fence holds now and how many grants and requests RevokeBelow revoked and
// ended, whose own rows name each.
func (m *Machine) NoteRaised(ctx context.Context, tx pgx.Tx, account string, raised epochfence.Raised) error {
	return audit(ctx, tx, "legion_epoch.raised", "", "", nil, legionEpochActor(raised.Project, raised.Epoch), auditDetail{
		"account": account, "project": raised.Project, "epoch": raised.Epoch,
		"grants_revoked": len(raised.GrantsRevoked), "requests_ended": len(raised.RequestsEnded),
	})
}
