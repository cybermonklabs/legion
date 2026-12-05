package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The admission rule a merged issue waiting for the checks of its goal meets (Task 7 of the
// done-by-checks plan): the wait holds none of the cap's slots. The quiet tree whose root waits
// for its child in verifying is TestAQuietTreeWhoseRootWaitsForItsChildIsNoStall in
// tree_stalled_test.go.

// seedVerifyingRoot records key as a root whose pull request merged and whose close waits in
// verifying, with the merge snapshot on its row and the stored status of that wait.
func seedVerifyingRoot(t *testing.T, pool *pgxpool.Pool, key, rank string) record.Issue {
	t.Helper()
	issue := quietRootRecord(key, rank, phase.Verifying)
	issue.Status, issue.DispatchStatus = "testing", "testing"
	issue.Merge = record.Merge{Number: 42, Head: "head-42", SHA: "merge-42", Base: "main", Repo: "acme/widgets", MergedAt: fixedNow.Add(-2 * time.Hour)}
	putIssue(t, pool, issue)
	return issue
}

// An issue that waits in verifying holds none of the cap's slots, so the project's one slot is
// free for the next root: the waiting root keeps no row, and a second labelled root is admitted
// while the first still waits for its checks. The test reads the slot rows.
func TestAnIssueInVerifyingHoldsNoAdmissionSlot(t *testing.T) {
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const waiting, next = "LEGION-650", "LEGION-660"
	seedVerifyingRoot(t, pool, waiting, "A")
	seedLifecycle(t, pool, waiting)
	// The row the issue took when the daemon started it, which its merge left standing.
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
