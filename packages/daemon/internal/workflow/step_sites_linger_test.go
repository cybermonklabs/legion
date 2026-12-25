package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMergeEventEndsAHeldMergeStep(t *testing.T) {
	t.Parallel()
	for _, lingering := range []bool{false, true} {
		name := "live tree"
		if lingering {
			name = "lingering tree"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Reviewing), phase.Reviewing)
			engine := stepEngine(nil)
			mergingChild(t, pool, engine)
			holdFrom(t, pool, "LEGION-209", phase.Merging)
			apply := applyFacts(t, pool, engine)
			if lingering {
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

func TestALingeringRootEndsEachMembersStep(t *testing.T) {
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
