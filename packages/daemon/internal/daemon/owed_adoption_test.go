package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type leavesOnce struct {
	record.Store
	issue string
	left  bool
}

func (s *leavesOnce) LockCurrentIssue(ctx context.Context, tx pgx.Tx, copied record.Issue) (bool, error) {
	if copied.Key == s.issue && !s.left {
		s.left = true
		return false, nil
	}
	return s.Store.LockCurrentIssue(ctx, tx, copied)
}

const queuedUnderATree = "CAPTURE-7"

func runtimeThatLeavesAQueuedRoot(t *testing.T) (*workflowRuntime, *leavesOnce) {
	t.Helper()
	w, _, _ := writeBoard(t, "in_progress", 1, nil, nil)
	under := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: queuedUnderATree, Tree: queuedUnderATree, Parent: &under, Project: "CAPTURE", Title: queuedUnderATree,
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	beside := &leavesOnce{Store: w.records, issue: queuedUnderATree}
	w.admission = admit.New(beside, w.engine, 5, "CAPTURE", quietLogger())
	w.handlers = []intake.Handler{w.engine, w.admission}
	return w, beside
}

func applyOwed(t *testing.T, w *workflowRuntime, id string) {
	t.Helper()
	_, _, last := w.admission.OwedPasses()
	if _, err := w.applyOwedAdmissionPass(t.Context(), id, intake.OwedPass{Since: last.Began}); err != nil {
		t.Fatalf("apply the owed pass %s: %v", id, err)
	}
}

// Only a settlement of the retained trees adopts a queued root. A pass that settles none pays for no adoption that the last
// settlement left, and it opens no tree of that root's own.
func TestTheOwedPassAdoptsAQueuedRootThatItsSettlementLeft(t *testing.T) {
	t.Parallel()
	w, beside := runtimeThatLeavesAQueuedRoot(t)
	for _, step := range []struct {
		name    string
		apply   func()
		adopted bool
	}{
		{name: "the owed pass whose settlement left the root", apply: func() { applyOwed(t, w, "first") }},
		{name: "a pass that settles no trees", apply: func() {
			if _, err := w.applyAdmissionFact(t.Context(), "controller", "tick", intake.ControllerTick{}); err != nil {
				t.Fatalf("apply the tick: %v", err)
			}
		}},
		{name: "the next owed pass", apply: func() { applyOwed(t, w, "second") }, adopted: true},
	} {
		step.apply()
		if !beside.left {
			t.Fatalf("%s locked no row of %s", step.name, queuedUnderATree)
		}
		tree, status := queuedUnderATree, "todo"
		if step.adopted {
			tree, status = writeRoot, "in_progress"
		}
		got := readIssue(t, w.pool, queuedUnderATree)
		owed, paid, _ := w.admission.OwedPasses()
		if got.Tree != tree || got.Status != status || (owed > paid) == step.adopted {
			t.Fatalf("after %s: %s is %s in the tree of %s, with %d passes owed and %d paid; want it %s in the tree of %s, and a pass owed until it is adopted",
				step.name, queuedUnderATree, got.Status, got.Tree, owed, paid, status, tree)
		}
	}
}

func TestAnAdoptionStaysOwedNoLongerThanItsRootIsQueued(t *testing.T) {
	t.Parallel()
	w, beside := runtimeThatLeavesAQueuedRoot(t)
	applyOwed(t, w, "first")
	if owed, paid, _ := w.admission.OwedPasses(); !beside.left || owed <= paid {
		t.Fatalf("the settlement left the root: %t, with %d passes owed and %d paid; want it left and a pass owed", beside.left, owed, paid)
	}
	if _, err := w.pool.Exec(t.Context(), "update issues set status = 'backlog', dispatch_status = 'backlog', row_version = row_version + 1 where key = $1", queuedUnderATree); err != nil {
		t.Fatalf("take %s out of the line: %v", queuedUnderATree, err)
	}
	applyOwed(t, w, "second")
	if owed, paid, _ := w.admission.OwedPasses(); owed != paid {
		t.Fatalf("%d passes owed and %d paid after the root left the line, want none owed", owed, paid)
	}
}
