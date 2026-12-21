package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func assertAwaitingTerminalRetro(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	got := issue(t, pool, key)
	if got.Phase != phase.AwaitingChildren || got.Hold != nil || got.ChildrenWait == nil ||
		got.ChildrenWait.Start != phase.Retro || got.ChildrenWait.Owner.Generation() != got.Generation {
		t.Fatalf("%s %s: phase %s, hold %+v, wait %+v; want its current task waiting at retro", key, why, got.Phase, got.Hold, got.ChildrenWait)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 0 {
		t.Fatalf("%s %s started retro %d times; want none yet", key, why, n)
	}
}

func assertRetroStarted(t *testing.T, pool *pgxpool.Pool, key, why string) {
	t.Helper()
	if got := issue(t, pool, key); got.Phase != phase.Retro || got.ChildrenWait != nil || got.Hold != nil {
		t.Fatalf("%s %s: phase %s, wait %+v, hold %+v; want its retro started", key, why, got.Phase, got.ChildrenWait, got.Hold)
	}
	if n := phaseStarts(t, pool, key, claim.RoleImplementer, phase.Retro); n != 1 {
		t.Fatalf("%s %s started its implementer in retro %d times; want once", key, why, n)
	}
}

func TestAParentHeldForItsChildrenIsReleasedWheneverNothingBeneathItIsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a reparent moves the last working descendant away", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		waitForWorkingChild(t, pool, inRetro)
		assertAwaitingTerminalRetro(t, pool, inRetro, "with its child beneath it")

		apply(t, pool, admission, "reparent", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "in_progress", Title: heldBeneath, Parent: finishedRoot, Rank: "C"}, engine)
		if got := issue(t, pool, heldBeneath); got.Parent == nil || *got.Parent != finishedRoot || !workflow.InWorkflow(got) {
			t.Fatalf("%s after reparenting = %#v; want it at work under %s", heldBeneath, got, finishedRoot)
		}
		assertRetroStarted(t, pool, inRetro, "after its child moved away")
	})

	t.Run("a child closes during linger", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		waitForWorkingChild(t, pool, inRetro)
		closeFinishingTree(t, pool, admission, engine)
		apply(t, pool, admission, "beneath-done", intake.DispatchIssue{Key: heldBeneath, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated",
			Status: "done", Title: heldBeneath, Parent: inRetro, Rank: "C"}, engine)
		if root := issue(t, pool, finishedRoot); !root.Lingers() || workflow.InWorkflow(issue(t, pool, heldBeneath)) {
			t.Fatalf("want the root lingering after the child leaves; root = %#v", root)
		}
		spPass(t, pool, admission)
		assertAwaitingTerminalRetro(t, pool, inRetro, "while its tree lingers")

		reopenFinishingTree(t, pool, admission, engine)
		if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
			t.Fatalf("the reopened root = %#v; want generation 2 without a linger", root)
		}
		spPass(t, pool, admission)
		assertRetroStarted(t, pool, inRetro, "once its tree runs again")
	})

	for _, paused := range []bool{false, true} {
		name := "handed over into its own tree"
		if paused {
			name += " while the project is paused"
		}
		t.Run(name, func(t *testing.T) {
			const root, parent, beneath = "LEGION-208", "LEGION-209", "LEGION-210"
			ctx := t.Context()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			until, started := fixedNow.Add(-time.Hour), fixedNow.Add(-2*time.Hour)
			rootKey, parentKey := root, parent
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				for _, put := range []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
						Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seedPut(ctx, tx, records, record.Issue{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
						Title: parent, Parent: &rootKey, Phase: phase.AwaitingChildren, ChildrenWait: &record.ChildrenWait{Start: phase.Retro, Since: started},
						Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1}),
					seedPut(ctx, tx, records, record.Issue{Key: beneath, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
						Title: beneath, Parent: &parentKey, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", LastDispatchSeq: 1}),
					records.PutHandover(ctx, tx, record.Handover{Issue: parent, Tree: root, Generation: 1}),
				} {
					if put != nil {
						t.Fatal(put)
					}
				}
			})
			var pause int64
			if paused {
				pause = pauseTestProject(t, pool, fixedNow)
			}
			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: parent, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
				Title: parent, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, admission.engine)
			if got := issue(t, pool, parent); got.Tree != parent || got.Generation != 2 {
				t.Fatalf("the carried parent = %#v; want its new tree at generation 2", got)
			}
			if got := issue(t, pool, beneath); got.Tree != root {
				t.Fatalf("%s joined tree %s; want it left in %s", beneath, got.Tree, root)
			}
			if paused {
				spPass(t, pool, admission)
				if starts := terminalWaitStarts(t, pool, parent); len(starts) != 0 || holdsSlot(t, pool, parent) {
					t.Fatalf("the paused carried task got starts %+v or a slot before its new tree could run", starts)
				}
				endTestPause(t, pool, pause, fixedNow.Add(time.Minute))
			}
			spPass(t, pool, admission)
			spPass(t, pool, admission)
			assertRetroStarted(t, pool, parent, "once the new tree runs")
		})
	}
}
