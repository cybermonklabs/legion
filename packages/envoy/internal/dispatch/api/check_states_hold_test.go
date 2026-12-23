package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/poolguard"
)

// settlerApplication names the pool of the check states settler a test holds a lock against.
const settlerApplication = "check-states-settler"

// settlerHoldCase is a database of its own holding issue HOLD-1, the open pull request
// acme/widgets#7 at head-7 attributed to it, and a due mark of its check states, with a settler
// whose every connection shows settlerApplication.
func settlerHoldCase(t *testing.T) (*store.Store, *checkStatesSettler, string) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "HOLD", "A settle beside a held lock", "A spec\n").Key
	for _, statement := range []string{
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
			values ('acme/widgets', 7, 'head-7', 'feature', 'main', 'open', $1, now(), now())`,
		`select check_states_owe($1)`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, issue); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	named := storetest.InvocationStore(t, database, settlerApplication)
	return database, &checkStatesSettler{pool: named.Pool, events: events.NewBroker(), schedule: checkStatesTestSchedule}, issue
}

// ownerHold holds issue's owner lock, as every writer of the issue holds it, in a transaction of
// the holder's, taken with store.LockOwner so the test needs none of the code it judges.
func ownerHold(issue string) storetest.InvocationHold {
	return storetest.InvocationHold{
		Hold: func(ctx context.Context, conn *pgx.Conn) error {
			tx, err := conn.Begin(ctx)
			if err != nil {
				return err
			}
			return store.LockOwner(ctx, tx, store.IssueOwner(issue))
		},
		Release: `rollback`,
	}
}

// headRowHold holds acme/widgets#7's head row, as a head write, the merge window's park or a CI
// expiry stamp holds it.
var headRowHold = storetest.InvocationRows(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`)

// dueMarksOfIssue is issue's due marks and the most failures they count, read on database's own pool.
func dueMarksOfIssue(t *testing.T, database *store.Store, issue string) ([]int64, int64) {
	t.Helper()
	marks, failures, err := dueMarksOf(t.Context(), database.Pool, issue)
	if err != nil || len(marks) == 0 {
		t.Fatalf("issue %s's due marks: %v, %v; want at least one", issue, marks, err)
	}
	return marks, failures
}

// requireMarksSettled fails t unless none of marks is left.
func requireMarksSettled(t *testing.T, database *store.Store, marks []int64) {
	t.Helper()
	var left int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from check_states_owed where id = any($1)`, marks).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the settled marks %v: %d left, %v; want none", marks, left, err)
	}
}

// The settler's publication, beside a writer that holds the issue's owner lock for 6 s, waits for
// it before its transaction begins (Verification v30, a moved lock wait's head test): from before
// the wait until the settle commits, every transaction of the settler ends within 5 s, its bounded
// tries included; no transaction that waited is the one that deletes the marks; that one began
// after the holder let go; and the marks it read are deleted.
func TestTheCheckStatesPublicationWaitsForTheOwnerLockBeforeItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, settler, issue := settlerHoldCase(t)
	marks, failures := dueMarksOfIssue(t, database, issue)
	storetest.RecordInvocationWrites(t, database, "check_states_owed")
	err, invocation := storetest.WitnessInvocation(t, database, settlerApplication, ownerHold(issue), func(ctx context.Context) error {
		_, err := settler.publish(poolguard.WithTransactionTracking(ctx), issue, marks, failures, checkStatesComputed{})
		return err
	})
	if err != nil {
		t.Fatalf("publish: %v", err)
	}
	invocation.RequireMovedWait(t)
	requireMarksSettled(t, database, marks)
}

// The settler's publication whose context ends while it waits behind the issue's owner lock
// answers the cancellation, leaves no transaction open and no lock held, and a settle once the
// holder let go deletes the marks.
func TestTheCheckStatesPublicationCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, settler, issue := settlerHoldCase(t)
	marks, failures := dueMarksOfIssue(t, database, issue)
	storetest.CancelledInvocation(t, database, settlerApplication, ownerHold(issue), func(ctx context.Context) error {
		_, err := settler.publish(poolguard.WithTransactionTracking(ctx), issue, marks, failures, checkStatesComputed{})
		return err
	})
	if _, err := settler.publish(poolguard.WithTransactionTracking(t.Context()), issue, marks, failures, checkStatesComputed{}); err != nil {
		t.Fatalf("publish once the holder let go: %v", err)
	}
	requireMarksSettled(t, database, marks)
}

// expiryAt is a compute whose CI record of acme/widgets#7 at head-7 leaves the bucket at expires.
func expiryAt(expires time.Time) checkStatesComputed {
	return checkStatesComputed{expiries: []checkStateExpiry{{repo: "acme/widgets", head: "head-7",
		byPR: map[checkStatePRRow]prExpiry{{repo: "acme/widgets", number: 7}: {earliest: expires, latest: expires}}}}}
}

// requireExpiry fails t unless acme/widgets#7's row keeps expires as when its CI record expires.
func requireExpiry(t *testing.T, database *store.Store, expires time.Time) {
	t.Helper()
	var kept time.Time
	if err := database.Pool.QueryRow(t.Context(), `select ci_record_expires_at from pull_request_heads
		where repo = 'acme/widgets' and number = 7`).Scan(&kept); err != nil || !kept.Equal(expires) {
		t.Fatalf("acme/widgets#7 keeps its CI record's expiry at %v (%v), want %v", kept, err, expires)
	}
}

// The settler's write of when a head's CI record expires, beside a transaction that holds the
// head's row for 6 s, waits for the row outside the write's transaction: every transaction of it
// ends within 5 s, its bounded tries included; no transaction that waited is the one that writes
// the row; that one began after the holder let go; and the row keeps the expiry.
func TestTheCheckStatesExpiryWriteWaitsForTheHeadRowOutsideItsTransaction(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, settler, _ := settlerHoldCase(t)
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	storetest.RecordInvocationWrites(t, database, "pull_request_heads")
	err, invocation := storetest.WitnessInvocation(t, database, settlerApplication, headRowHold, func(ctx context.Context) error {
		computed := expiryAt(expires)
		return settler.recordCIExpiry(poolguard.WithTransactionTracking(ctx), &computed)
	})
	if err != nil {
		t.Fatalf("recordCIExpiry: %v", err)
	}
	invocation.RequireMovedWait(t)
	requireExpiry(t, database, expires)
}

// The settler's write of a CI record's expiry whose context ends while it waits behind the head's
// row answers the cancellation and leaves no transaction open and no lock held; the write once the
// holder let go keeps the expiry.
func TestTheCheckStatesExpiryWriteCancelledInItsWaitLeavesNothing(t *testing.T) {
	// Not parallel: the witness's samplers judge gaps of 100 ms between their reads, which the
	// package's tests beside it could stretch.
	database, settler, _ := settlerHoldCase(t)
	expires := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	storetest.CancelledInvocation(t, database, settlerApplication, headRowHold, func(ctx context.Context) error {
		computed := expiryAt(expires)
		return settler.recordCIExpiry(poolguard.WithTransactionTracking(ctx), &computed)
	})
	computed := expiryAt(expires)
	if err := settler.recordCIExpiry(poolguard.WithTransactionTracking(t.Context()), &computed); err != nil {
		t.Fatalf("recordCIExpiry once the holder let go: %v", err)
	}
	requireExpiry(t, database, expires)
}
