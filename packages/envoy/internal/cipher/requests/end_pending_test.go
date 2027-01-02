package requests

import (
	"context"
	"crypto/ecdsa"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
)

// enrollments is the enrollment service over st, as the broker wires it: each end of an
// enrollment cancels its pending requests through this package's PendingEnder.
func enrollments(t testing.TB, st *store.Store) *enroll.Service {
	t.Helper()
	svc, err := enroll.New(&enroll.Service{Store: st}, PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	return svc
}

// endedRow is what a request's end wrote: the request's state, who decided it and its detail, its
// request.<state> audit row's actor and reason, and its record's terminal event, its actor and
// its detail. A field the end did not write is "".
type endedRow struct {
	State, DecidedBy, Detail, AuditActor, AuditReason, Event, EventActor, EventDetail string
}

// TestTheEndOfAnEnrollmentEndsItsPendingRequestsInItsTransaction holds the PendingEnder an
// enrollment's end writes through: it ends the enrollment's pending requests in the caller's
// transaction and commits nothing. Ended in a transaction that rolls back, every request is still
// pending, with no audit row and no record event. Ended in one that commits, each of the
// enrollment's pending requests is cancelled: decided by
// the end's actor, with "the requesting enrollment ended: " and the reason as its detail, a
// request.cancelled audit row giving that detail as its reason, and its record's cancelled event
// with the same actor and detail. Another enrollment's pending request stays pending, and a second
// end finds nothing left to cancel.
func TestTheEndOfAnEnrollmentEndsItsPendingRequestsInItsTransaction(t *testing.T) {
	t.Parallel()
	m, ending, endingKey, _ := newFixture(t)
	ctx := context.Background()
	other, otherKey := newEnrollment(t, m.Store, "session", "box-b-"+t.Name(), new(fixtureOperator), nil)
	pending := func(enrollmentID string, key *ecdsa.PrivateKey, name string) string {
		t.Helper()
		r, err := m.Create(ctx, fixturePrincipal(t, m, enrollmentID), signRequest(t, m, key, "the end of an enrollment", name), "")
		if err != nil || r.State != "pending" || r.RecordID == nil {
			t.Fatalf("Create(%s) = %+v, %v; want it pending on a record", name, r, err)
		}
		return r.ID
	}
	ended := []string{pending(ending, endingKey, "DEEL_API_KEY"), pending(ending, endingKey, "SHARED_KEY")}
	kept := pending(other, otherKey, "DEEL_API_KEY")

	rowOf := func(requestID string) endedRow {
		t.Helper()
		var row endedRow
		if err := m.Store.Pool.QueryRow(ctx, `select r.state, coalesce(r.decided_by, ''), coalesce(r.decision_detail, ''),
				coalesce(a.actor, ''), coalesce(a.detail->>'reason', ''), coalesce(ev.event, ''), coalesce(ev.actor, ''), coalesce(ev.detail, '')
			from requests r
			left join audit a on a.request_id = r.id and a.kind = 'request.' || r.state
			left join credential_request_events ev on ev.record_id = r.record_id
			where r.id = $1`, requestID).Scan(&row.State, &row.DecidedBy, &row.Detail, &row.AuditActor, &row.AuditReason,
			&row.Event, &row.EventActor, &row.EventDetail); err != nil {
			t.Fatalf("read request %s: %v", requestID, err)
		}
		return row
	}
	end := func(commit bool) int {
		t.Helper()
		tx, err := m.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		cancelled, err := PendingEnder{}.EndPendingRequests(ctx, tx, ending, "broker", "its lease lapsed")
		if err != nil {
			t.Fatalf("EndPendingRequests: %v", err)
		}
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		}
		return cancelled
	}
	stillPending := endedRow{State: "pending"}

	if cancelled := end(false); cancelled != len(ended) {
		t.Fatalf("EndPendingRequests in the transaction that rolls back cancelled %d, want %d", cancelled, len(ended))
	}
	for _, id := range append(ended, kept) {
		if got := rowOf(id); got != stillPending {
			t.Fatalf("request %s after the end's transaction rolled back = %+v, want %+v", id, got, stillPending)
		}
	}

	if cancelled := end(true); cancelled != len(ended) {
		t.Fatalf("EndPendingRequests in the transaction that commits cancelled %d, want %d", cancelled, len(ended))
	}
	const detail = "the requesting enrollment ended: its lease lapsed"
	want := endedRow{State: "cancelled", DecidedBy: "broker", Detail: detail, AuditActor: "broker", AuditReason: detail,
		Event: "cancelled", EventActor: "broker", EventDetail: detail}
	for _, id := range ended {
		if got := rowOf(id); got != want {
			t.Fatalf("request %s after the end committed = %+v, want %+v", id, got, want)
		}
	}
	if got := rowOf(kept); got != stillPending {
		t.Fatalf("another enrollment's request after the end committed = %+v, want %+v", got, stillPending)
	}
	if cancelled := end(true); cancelled != 0 {
		t.Fatalf("a second end cancelled %d, want 0: nothing of the enrollment is pending", cancelled)
	}
}
