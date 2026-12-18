<<<<<<< A
package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// nextChangeClaim and nextChangeTask are the implementer of the rig's issue and its task of the
// next change, written before the change's start at the branch was sent.
var (
	nextChangeClaim = supervise.Claim{Token: "legion-LEGION-208-implementer", Issue: "LEGION-208", Role: claim.RoleImplementer}
	nextChangeTask  = supervise.Delivery{ID: "outbox:7", Phase: phase.Implementing, Generation: 3, Entry: 2,
		StartAt: supervise.StartAt{StartAt: runtime.StartAt{Bookmark: "legion/LEGION-208", Base: "main"}}}
)

// The supervisor's two hooks of the issue's mark that a role read a generation's start of the
// working copy at the branch (supervise's Deps.BranchStarted and Deps.MarkBranchStarted) read and
// raise issues.branch_started_generation. The write raises the mark to the task's generation, is
// durable once it answers nil and answers an error where it cannot commit, and never lowers the
// mark, so a late write of an earlier generation leaves the newer one. The read answers true for a
// task of a generation at or below the mark and false above it, so the send carries the start only
// for a generation whose start no role has read yet. A claim of the controller, and one of no
// issue, read no mark and write none.
func TestTheBranchStartHooksReadAndRaiseTheIssuesMark(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 4, Status: "in_progress", Rank: "U"})
	w := &workflowRuntime{pool: pool, records: records, log: quietLogger()}
	ctx := context.Background()

	of := func(generation uint64) supervise.Delivery {
		d := nextChangeTask
		d.Generation = generation
		return d
	}
	stored := func() uint64 {
		t.Helper()
		var mark int64
		if err := pool.QueryRow(ctx, "select branch_started_generation from issues where key = $1", "LEGION-208").Scan(&mark); err != nil {
			t.Fatalf("read the branch start mark of LEGION-208: %v", err)
		}
		return uint64(mark)
	}
	stands := func(c supervise.Claim, generation uint64) bool {
		t.Helper()
		started, err := w.branchStarted(ctx, c, of(generation))
		if err != nil {
			t.Fatalf("branchStarted at generation %d: %v", generation, err)
		}
		return started
	}
	mark := func(c supervise.Claim, generation uint64) {
		t.Helper()
		if err := w.markBranchStarted(ctx, c, of(generation)); err != nil {
			t.Fatalf("markBranchStarted at generation %d: %v", generation, err)
		}
	}

	if stands(nextChangeClaim, 1) {
		t.Fatal("branchStarted answered true for an issue no start marked, want false")
	}

	ended, cancel := context.WithCancel(ctx)
	cancel()
	if err := w.markBranchStarted(ended, nextChangeClaim, of(3)); err == nil {
		t.Fatal("markBranchStarted answered nil for a mark whose write could not commit, want its error")
	}
	if got := stored(); got != 0 {
		t.Fatalf("the issue holds the mark of generation %d after a write that could not commit, want 0", got)
	}

	mark(nextChangeClaim, 3)
	if got := stored(); got != 3 {
		t.Fatalf("the issue holds the mark of generation %d once markBranchStarted of generation 3 answered nil, want 3", got)
	}
	for generation, want := range map[uint64]bool{2: true, 3: true, 4: false} {
		if got := stands(nextChangeClaim, generation); got != want {
			t.Fatalf("branchStarted at generation %d under the mark of 3 = %t, want %t", generation, got, want)
		}
	}

	mark(nextChangeClaim, 2)
	if got := stored(); got != 3 {
		t.Fatalf("the issue holds the mark of generation %d after a late mark of generation 2, want 3: the mark is never lowered", got)
	}
	mark(nextChangeClaim, 4)
	if got := stored(); got != 4 {
		t.Fatalf("the issue holds the mark of generation %d after a mark of generation 4, want it raised to 4", got)
	}
	if !stands(nextChangeClaim, 4) {
		t.Fatal("branchStarted at generation 4 under the mark of 4 = false, want true")
	}

	controller := supervise.Claim{Token: "legion-LEGION-controller", Issue: "LEGION-208", Role: claim.RoleController}
	unissued := supervise.Claim{Token: "legion-LEGION-208-implementer", Role: claim.RoleImplementer}
	for _, c := range []supervise.Claim{controller, unissued} {
		mark(c, 9)
		if got := stored(); got != 4 {
			t.Fatalf("the issue holds the mark of generation %d after %s's mark of generation 9, want 4: it writes none", got, c.Token)
		}
		if stands(c, 2) {
			t.Fatalf("branchStarted for %s answered true, want false: it reads no mark", c.Token)
		}
	}
}
=======
>>>>>>> A-target
