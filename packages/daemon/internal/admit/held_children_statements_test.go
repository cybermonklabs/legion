package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Every pass looks at every child a blocker holds: admission's promotion hands the workflow the
// project's records and the mirror rows, and the workflow judges the tree of each child nothing
// holds any longer (StartUnblockedChildren). That judgement reads what every one of those trees
// is: a project whose trees each hold such a child paid a root, a slot list, a record list and a
// design gate per tree, on every pass (the pass rule, Admission.Apply) of every consumer, the API
// and the boot's replay, under the one fact lock. It now reads the slots once and the gates of
// those trees once, whatever their number.
//
// Each tree here is a root of the waiting line that waits on an unfinished issue, so promotion
// starts nothing and writes nothing, and no tree holds an open gate, so no child starts: the
// statements counted are the judgement itself.
func TestAFactJudgesHeldChildrenWithAsManyStatementsWhateverNumberOfTreesHoldOne(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, trees int) int64 {
		t.Helper()
		pool := migratedPool(t)
		for i := range trees {
			root := fmt.Sprintf("LEGION-%d", 200+2*i)
			child := fmt.Sprintf("LEGION-%d", 201+2*i)
			seedWaiting(t, pool, root, fmt.Sprintf("A%04d", i))
			seedMirror(t, pool, root, "todo", "LEGION-UNFINISHED")
			putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: child, Tree: root, Parent: &root, Phase: phase.Admitted, Generation: 1,
				Status: "todo", Rank: fmt.Sprintf("B%04d", i), LastDispatchSeq: 1})
			// The child waits on nothing any longer, so each fact judges whether its tree starts it.
			seedMirror(t, pool, child, "todo")
		}
		counter := &statementCounter{}
		counted := countedPool(t, pool, counter)
		admission := newAdmission(t, 2*trees+2, slog.New(slog.NewTextHandler(io.Discard, nil)))
		handlers := []intake.Handler{blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission}
		fact := intake.DispatchArtifact{Key: fmt.Sprintf("LEGION-%d", 200), ArtifactID: "spec", Kind: intake.DispatchArtifactVersion, Version: 2}
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(counted), "dispatch", "a document version", fact, handlers...); err != nil {
			t.Fatalf("apply a fact with %d trees holding a child: %v", trees, err)
		}
		// The fact owes its pass (Apply's pass rule), which runs on the same counted pool, so the
		// count is the fact's and its owed pass's.
		settleOwedPasses(t, counted, admission)
		sent := counter.sent.Load()
		if sent == 0 {
			t.Fatalf("apply a fact with %d trees holding a child: the counting pool saw no statement", trees)
		}
		t.Logf("a fact with %d trees holding a child sent %d statements", trees, sent)
		// Nothing starts: no tree's design gate is open, so each child stays where it was, and
		// each root waits on its unfinished issue rather than taking a slot.
		if child := issue(t, pool, "LEGION-201"); child.Phase != phase.Admitted {
			t.Fatalf("the held child = %s, want it still admitted: its tree has no open gate", child.Phase)
		}
		assertSlots(t, pool, nil)
		return sent
	}

	const many = 20
	few, lots := run(t, 1), run(t, many)
	if lots != few {
		t.Errorf("a fact sent %d statements with %d trees holding a child, %d with 1; want as many", lots, many, few)
	}
}

// One judgement covers several trees, and each tree's own state decides its own children: the
// child of a live tree whose design gate is open starts, and the child of a live tree whose gate
// is closed waits for that gate, in the very same fact. The closed tree sorts first and holds the
// first slot, so a judgement that stops at the first tree or child it does not start leaves the
// open tree's child behind and fails here.
func TestOneFactStartsTheChildOfTheTreeWhoseGateIsOpenAndLeavesTheOtherHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	closed, open := "LEGION-300", "LEGION-400"
	closedChild, openChild := "LEGION-307", "LEGION-407"
	for _, tree := range []struct{ root, child string }{{closed, closedChild}, {open, openChild}} {
		root, child := tree.root, tree.child
		seedSlotted(t, pool, root, root)
		putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: testProject, Title: child, Tree: root, Parent: &root, Phase: phase.Admitted, Generation: 1,
			Status: "todo", Rank: root + "-B", LastDispatchSeq: 1})
		seedMirror(t, pool, child, "todo")
	}
	approved := 2
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutGate(context.Background(), tx, record.DesignGate{Issue: open, ArtifactID: "spec-open", LatestVersion: 2, ApprovedVersion: &approved}); err != nil {
			t.Fatalf("put the open gate: %v", err)
		}
		if err := records.PutGate(context.Background(), tx, record.DesignGate{Issue: closed, ArtifactID: "spec-closed", LatestVersion: 3, ApprovedVersion: &approved}); err != nil {
			t.Fatalf("put the closed gate: %v", err)
		}
	})

	admission := newAdmission(t, 4, slog.New(slog.NewTextHandler(io.Discard, nil)))
	fact := intake.DispatchArtifact{Key: open, ArtifactID: "spec-open", Kind: intake.DispatchArtifactVersion, Version: 2}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "a document version", fact,
		blockers.NewMirror(record.NewStore(), testProject), admission.engine, admission); err != nil {
		t.Fatalf("apply a fact with one open and one closed tree: %v", err)
	}

	if started := issue(t, pool, openChild); started.Phase != phase.Planning {
		t.Errorf("the child of the tree whose gate is open = %s, want it planning", started.Phase)
	}
	if held := issue(t, pool, closedChild); held.Phase != phase.Admitted {
		t.Errorf("the child of the tree whose gate is closed = %s, want it still admitted", held.Phase)
	}
}

// A pass reads nothing of its own for a parent whose saved retro an open Dispatch child still
// holds: the pass's facts say the child holds that start (record.LineFacts.TerminalChildWaits), so
// the pass keeps the child on the wait (workflow.Engine.KeepWaitChildren) and asks the engine
// nothing, as it already did for a saved review whose open children are inputs of its plan. The
// engine's reconcile of a retro's wait (workflow.Engine.ReconcileChildrenWait) reads the parent's
// plan, its pull request, its tree and its children, so a pass that called it for each such parent
// sent more statements for each one, on every pass.
//
// The saved review is the control, read beside the retro: the growth of a pass's statements from
// one waiting parent to several is the same for both starts, so a cost of each parent that both
// starts pay cancels out, and what is left is the retro's own.
func TestAPassReadsNoMoreForEachParentWaitingToStartItsRetroThanToStartItsReview(t *testing.T) {
	t.Parallel()
	const many = 6
	run := func(t *testing.T, start phase.Phase, parents int) int64 {
		t.Helper()
		pool := migratedPool(t)
		a := quiet(t, 1)
		task, reason := "", ""
		if start == phase.Reviewing {
			task, reason = "Review default work.", "unbound child is open"
		}
		for i := range parents {
			parent, child := fmt.Sprintf("LEGION-%d", 800+2*i), fmt.Sprintf("LEGION-%d", 801+2*i)
			spWaiting(t, pool, parent, start, task, reason, nil)
			seedPullRequest(t, pool, parent, 40+i, record.PullRequestOpen)
			spMirror(t, pool, child, "todo", parent, 1)
		}
		// The first pass keeps each child on its parent's wait; the counted one finds nothing new.
		spPass(t, pool, a)
		counter := &statementCounter{}
		spPass(t, countedPool(t, pool, counter), a)
		for i := range parents {
			parent := fmt.Sprintf("LEGION-%d", 800+2*i)
			if got := issue(t, pool, parent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != start {
				t.Fatalf("%s after the passes stands in %s with wait %+v, want it waiting on its open child to start %s", parent, got.Phase, got.ChildrenWait, start)
			}
		}
		sent := counter.sent.Load()
		if sent == 0 {
			t.Fatalf("a pass with %d parents whose saved %s waits: the counting pool saw no statement", parents, start)
		}
		t.Logf("a pass with %d parents whose saved %s waits on an open child sent %d statements", parents, start, sent)
		return sent
	}
	growth := map[phase.Phase]int64{}
	for _, start := range []phase.Phase{phase.Reviewing, phase.Retro} {
		growth[start] = run(t, start, many) - run(t, start, 1)
	}
	if growth[phase.Retro] != growth[phase.Reviewing] {
		t.Errorf("from 1 waiting parent to %d, a pass sent %d more statements where each waits to start its retro and %d more where each waits to start its review; want the same",
			many, growth[phase.Retro], growth[phase.Reviewing])
	}
}
