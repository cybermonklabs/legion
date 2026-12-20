// The step sites of a merge and of each way an issue leaves its run: a merge that lands in a
// closed or a held tree, a root's close, a leave, a person's move to done, a reentry and an
// adoption. The helpers they share with the other step sites' tests are step_sites_test.go's.
package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A root's close stops its tree and ends each member's step there, but not the merge of a member
// that awaits it: that merge lands later, and its move into verifying in the tree whose root closed
// ends the open record passed, the one end it gets.
func TestAClosedTreesMergeEndsTheMergeStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
	engine := stepEngine(nil)
	mergingChild(t, pool, engine)
	start, _ := runOf(stepWrites(t, pool, "LEGION-209"), "merge", 0)
	merge := start.ID
	if merge == "" {
		t.Fatalf("LEGION-209's merge wrote no start: %+v", stepWrites(t, pool, "LEGION-209"))
	}
	applyFacts(t, pool, engine)("root-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "done", Title: "root", Rank: "U"})
	for _, w := range stepWrites(t, pool, "LEGION-209") {
		if w.ID == merge && isEnd(w) {
			t.Fatalf("the root's close ended LEGION-209's merge %+v; a merge that awaits its landing stays open", w)
		}
	}
	seedChildPR(t, pool, record.PullRequestMerged)
	onStored(t, pool, engine, "LEGION-209", func(ctx context.Context, tx pgx.Tx, member record.Issue) error {
		pr, err := engine.store.PullRequestOnBranch(ctx, tx, "LEGION-209", claim.IssueBranch("LEGION-209"))
		if err != nil {
			return err
		}
		s, err := firstScope(ctx, tx, engine, member)
		if err != nil {
			return err
		}
		_, err = engine.closeMerged(ctx, tx, s, pr, pr)
		return err
	})
	var ends []record.StepRecord
	for _, w := range stepWrites(t, pool, "LEGION-209") {
		if w.ID == merge && isEnd(w) {
			ends = append(ends, w)
		}
	}
	if len(ends) != 1 {
		t.Fatalf("ends of LEGION-209's merge = %+v, want exactly one", ends)
	}
	assertEnd(t, ends[0], "merge", 0, 3, "passed", nil)
	if !ends[0].EndedAt.Equal(stepClock) || ends[0].Agent != treeRoleToken(t, "LEGION-209", claim.RoleMerger) {
		t.Fatalf("the merge's end = %+v, want it ended at the merge's %s by the merger", ends[0], stepClock)
	}
	if got := issueAt(t, pool, "LEGION-209"); got != phase.Verifying {
		t.Fatalf("LEGION-209 stands at %s, want verifying: its close waits for its checks", got)
	}
}

// A merge event closes a held merging phase too, both in a live tree and after its root parks.
// Calling closeMerged directly would miss the event handler's choice of which phases it closes.
func TestAMergeEventEndsAHeldMergeStep(t *testing.T) {
	t.Parallel()
	for _, parked := range []bool{false, true} {
		name := "live tree"
		if parked {
			name = "parked tree"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
			engine := stepEngine(nil)
			mergingChild(t, pool, engine)
			holdFrom(t, pool, "LEGION-209", phase.Merging)
			apply := applyFacts(t, pool, engine)
			if parked {
				apply("park-root", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
					Status: "backlog", Title: "root", Rank: "U"})
			}
			apply("merge-held", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, HeadSHA: "head-43", MergeSHA: "merge-43"})
			writes := stepWrites(t, pool, "LEGION-209")
			if len(writes) != 3 || !isStart(writes[1]) || writes[1].Kind != "merge" || writes[2].ID != writes[1].ID {
				t.Fatalf("held merge writes = %+v, want the retro's end, the merge's start and its matching end", writes)
			}
			assertEnd(t, writes[2], "merge", 0, 3, "passed", nil)
			if got := issueAt(t, pool, "LEGION-209"); got != phase.Verifying {
				t.Fatalf("merged held child stands at %s, want verifying: its close waits for its checks", got)
			}
		})
	}
}

// A root's close stops every member's running step, each keyed on the phase that member stands in,
// and the root's own: a member's run is over once its tree's root has left the workflow, unless it
// is a merge (runOverByStanding).
func TestARootsCloseEndsEachMembersStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
	stepChild(t, pool, "LEGION-209", phase.Testing, nil)
	stepChild(t, pool, "LEGION-210", phase.Held, &record.Hold{From: phase.Reviewing})
	applyFacts(t, pool, stepEngine(nil))("root-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "done", Title: "root", Rank: "U"})
	for _, want := range []struct {
		issue      string
		step       int
		generation uint64
	}{{"LEGION-208", 4, 1}, {"LEGION-209", 3, 3}, {"LEGION-210", 4, 3}} {
		writes := stepWrites(t, pool, want.issue)
		if len(writes) != 1 {
			t.Fatalf("step rows of %s = %+v, want one end", want.issue, writes)
		}
		assertEnd(t, writes[0], "step", want.step, want.generation, "stopped", nil)
	}
}

// A held issue's step runs through its hold, so the issue's leave ends the step of the phase the
// hold is from.
func TestAHeldIssueThatLeavesEndsItsHeldStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Held)
	root.Hold = &record.Hold{From: phase.Testing}
	seedAt(t, pool, root, phase.Held)
	applyFacts(t, pool, stepEngine(nil))("backlog", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "U"})
	writes := stepWrites(t, pool, "LEGION-208")
	if len(writes) != 1 {
		t.Fatalf("step rows = %+v, want one end", writes)
	}
	assertEnd(t, writes[0], "step", 3, 1, "stopped", nil)
}

// A person's move of a running issue out of the workflow stops its step, once.
func TestAPersonsMoveToDoneEndsTheRunningStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
	stepChild(t, pool, "LEGION-209", phase.Reviewing, nil)
	applyFacts(t, pool, stepEngine(nil))("child-done", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
		Status: "done", Title: "LEGION-209", Parent: "LEGION-208", Rank: "V"})
	writes := stepWrites(t, pool, "LEGION-209")
	if len(writes) != 1 {
		t.Fatalf("step rows = %+v, want one end", writes)
	}
	assertEnd(t, writes[0], "step", 4, 3, "stopped", nil)
}

// A tree the operator holds runs no phase of the workflow, so its root's departure writes no step
// record and counts no start, for the root or for its member, though the root's record carries a
// phase, as a root taken back with its run does while it waits for its slot. The same departure of
// a tree the workflow holds stops each one's step (leave, runOverByStanding). Each step started under the
// release before, which counted none of their starts, so the store holds no run of either.
func TestAnOperatorsTreeLeavesNoStepRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		operator bool
	}{{"the workflow's tree", false}, {"the operator's tree", true}} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
				Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
			seedAt(t, pool, root, phase.Implementing)
			stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			countedNone(t, pool, root.Key, "LEGION-209")
			if tc.operator {
				seedOperatorTree(t, pool, root.Tree)
			} else {
				seedTreeLifecycle(t, pool, root.Tree)
			}
			applyFacts(t, pool, stepEngine(nil))("backlog", intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
				Status: "backlog", Title: "root", Rank: "U"})
			var counted int
			if err := pool.QueryRow(t.Context(), `select count(*) from step_starts`).Scan(&counted); err != nil {
				t.Fatalf("count the step_starts rows: %v", err)
			}
			rootWrites, childWrites := stepWrites(t, pool, root.Key), stepWrites(t, pool, "LEGION-209")
			if tc.operator {
				if len(rootWrites) != 0 || len(childWrites) != 0 || counted != 0 {
					t.Fatalf("the operator's tree left with step rows %+v and %+v and %d step_starts rows, want none", rootWrites, childWrites, counted)
				}
				return
			}
			if len(rootWrites) != 1 || len(childWrites) != 1 || counted != 2 {
				t.Fatalf("the workflow's tree left with step rows %+v and %+v and %d step_starts rows, want one end each", rootWrites, childWrites, counted)
			}
			assertEnd(t, rootWrites[0], "step", 2, 2, "stopped", nil)
			assertEnd(t, childWrites[0], "step", 3, 3, "stopped", nil)
		})
	}
}

// A child set back to todo opens its next run; the step of the run it leaves is stopped, and the
// new run, at admitted, runs none yet.
func TestAReenteredChildEndsItsOldRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
	child.Status = "todo"
	engine := stepEngine(nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ReenterChild(ctx, tx, child, RecordedFact(child))
	})
	writes := stepWrites(t, pool, "LEGION-209")
	if len(writes) != 1 {
		t.Fatalf("step rows = %+v, want one end of the old run", writes)
	}
	assertEnd(t, writes[0], "step", 2, 3, "stopped", nil)
	if got := issueRecord(t, pool, "LEGION-209"); got == nil || got.Phase != phase.Admitted || got.Generation != 4 {
		t.Fatalf("LEGION-209 = %+v, want admitted at generation 4", got)
	}
}

// An adopted member takes its next generation in the tree it joins; the step of the run it leaves
// is stopped.
func TestAnAdoptedMemberEndsItsOldRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	member := record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-300", Project: "LEGION",
		Title: "queued", Phase: phase.Implementing, Generation: 2, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}
	seedAt(t, pool, member, phase.Implementing)
	engine := stepEngine(nil)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.moveIntoTree(ctx, tx, member, root, intake.AdoptedChild{})
	})
	writes := stepWrites(t, pool, "LEGION-300")
	if len(writes) != 1 {
		t.Fatalf("step rows = %+v, want one end of the old run", writes)
	}
	assertEnd(t, writes[0], "step", 2, 2, "stopped", nil)
}
