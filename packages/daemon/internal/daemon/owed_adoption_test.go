package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	w, client, _ := writeBoard(t, "in_progress", 1, nil, nil)
	under := writeRoot
	client.issues = map[string]dispatch.Issue{
		writeRoot:        observedUnder(writeRoot, "in_progress", "", 1, true),
		queuedUnderATree: observedUnder(queuedUnderATree, "todo", under, 1, true),
	}
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: queuedUnderATree, Tree: queuedUnderATree, Parent: &under, Project: "CAPTURE", Title: queuedUnderATree,
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, w.pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutRankState(ctx, tx, "CAPTURE", record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: catchUpClock()}})
	})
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
		want := queuedUnderATree
		if step.adopted {
			want = writeRoot
		}
		got := readIssue(t, w.pool, queuedUnderATree)
		var ownTrees int
		if err := w.pool.QueryRow(t.Context(), "select count(*) from tree_lifecycles where tree = $1", queuedUnderATree).Scan(&ownTrees); err != nil {
			t.Fatalf("count the trees of %s: %v", queuedUnderATree, err)
		}
		owed, paid, _ := w.admission.OwedPasses()
		if got.Tree != want || ownTrees != 0 || (owed > paid) == step.adopted {
			t.Fatalf("after %s: %s is %s under %s and opened %d trees of its own, with %d passes owed and %d paid; want it under %s with no tree of its own, and a pass owed until it is adopted",
				step.name, queuedUnderATree, got.Status, got.Tree, ownTrees, owed, paid, want)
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
