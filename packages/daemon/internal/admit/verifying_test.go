package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedVerifyingRoot(t *testing.T, pool *pgxpool.Pool, key, rank string) record.Issue {
	t.Helper()
	issue := quietRootRecord(key, rank, phase.Verifying)
	issue.Status, issue.DispatchStatus = "testing", "testing"
	issue.Merge = record.Merge{Number: 42, Head: "head-42", SHA: "merge-42", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-2 * time.Hour)}
	putIssue(t, pool, issue)
	return issue
}

func TestARootThatWaitsForItsChecksIsNotReleasedAsUnslotted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	const waiting, changing, stopped = "LEGION-600", "LEGION-610", "LEGION-620"
	seedVerifyingRoot(t, pool, waiting, "A")

	change := quietRootRecord(changing, "B", phase.Implementing)
	change.Generation, change.NextChange, change.NextChanges = 2, 2, 1
	change.Merge = record.Merge{Number: 43, Head: "head-43", SHA: "merge-43", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-3 * time.Hour)}
	putIssue(t, pool, change)

	seedUnslottedRoot(t, pool, stopped, "C", phase.Implementing)
	closeLifecycle(t, pool, stopped)

	tick(t, pool, admission, "unslotted")

	for _, key := range []string{waiting, changing} {
		got := issue(t, pool, key)
		if !record.InWorkflow(got) {
			t.Errorf("%s stands at %s/%s after the pass, want it still in the workflow: its own checks close it", key, got.Phase, got.Status)
		}
	}
	if got := issue(t, pool, stopped); record.InWorkflow(got) {
		t.Fatalf("the control %s stands at %s/%s after the pass, want it released: nothing would ever start it", stopped, got.Phase, got.Status)
	}
}

func closeLifecycle(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `delete from tree_lifecycles where tree = $1`, key); err != nil {
			t.Fatalf("close the tree lifecycle of %s: %v", key, err)
		}
	})
}

func TestAnIssueInVerifyingHoldsNoAdmissionSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const waiting, next = "LEGION-650", "LEGION-660"
	seedVerifyingRoot(t, pool, waiting, "A")
	seedLifecycle(t, pool, waiting)
	takeSlot(t, pool, waiting)
	seedWaiting(t, pool, next, "B")
	seedMirror(t, pool, next, "todo")

	tick(t, pool, admission, "verifying-slot")

	if holdsSlot(t, pool, waiting) {
		t.Fatalf("%s holds one of the cap's slots while it waits in verifying, want none", waiting)
	}
	if !holdsSlot(t, pool, next) {
		t.Fatalf("%s holds no slot, want the one the project's cap offers: the waiting root holds none", next)
	}
	if got := issue(t, pool, waiting); got.Phase != phase.Verifying {
		t.Fatalf("%s stands at %s after the pass, want it still waiting in verifying", waiting, got.Phase)
	}
}
