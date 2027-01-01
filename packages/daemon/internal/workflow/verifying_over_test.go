package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	coreworkflow "github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func verifyingOverOf(t *testing.T, rig *waitRig, key string, generation uint64) []string {
	t.Helper()
	var named []string
	for _, task := range planOf(t, rig, key, generation).Tasks {
		if task.VerifyingOver {
			named = append(named, task.Task)
		}
	}
	return named
}

func TestTheMergeNamesTheTaskThatVerifies(t *testing.T) {
	t.Parallel()
	t.Run("the merge of the issue's pull request", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Implementing, "in_progress")
		rig.seedChild(waitChild, phase.Merging, "retro")
		approvedGate(t, rig, waitChild)
		takeMergeIssue(t, rig.pool, rig.engine, waitChild, waitRepo, waitChildNumber, waitChildMerge, headTwo)
		merging, ok := planOf(t, rig, waitChild, waitGeneration).MergingTask()
		got := verifyingOverOf(t, rig, waitChild, waitGeneration)
		if child := rig.issue(waitChild); child.Phase != phase.Verifying || !ok || !slices.Equal(got, []string{merging}) {
			t.Errorf("after its merge %s stands in %s and the record names %v as the task its verifying stands over; want verifying over %q alone",
				waitChild, child.Phase, got, merging)
		}
	})
	t.Run("the last task finishes after the issue's pull request merged", func(t *testing.T) {
		t.Parallel()
		rig := lastNonMergingTaskFinishedAfterMerge(t)
		if got := verifyingOverOf(t, rig, waitRoot, waitGeneration); !slices.Equal(got, []string{"a"}) {
			t.Errorf("after b finished the record names %v as the task the issue's verifying stands over; want a alone", got)
		}
	})
}

func lastNonMergingTaskFinishedAfterMerge(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	root := stepRootAt(t, rig.pool, waitRoot, phase.Testing, waitGeneration)
	mergePlace, testPlace := record.TaskPlace{Kind: record.PlaceMerge}, stepPlace(2)
	seedTasks(t, rig.pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
			needs: []string{"b"}, state: record.TaskRunning, place: mergePlace},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"},
			state: record.TaskRunning, place: testPlace})
	branch := claim.TaskBranchOfGive(root.Key, "a", 1)
	seedTaskBranch(t, rig.pool, root.Key, "a", branch)
	seedTaskBranch(t, rig.pool, root.Key, "b", claim.IssueBranch(root.Key))
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: root.Key, Repo: waitRepo, Number: waitRootNumber,
		Branch: branch, Base: "main", HeadSHA: headOne, MergeSHA: waitRootMerge, MergedAt: waitMergedAt, Failing: []string{}})
	merger, tester := wakeTokenOf(t, root.Key, claim.RoleMerger), wakeTokenOf(t, root.Key, claim.RoleTester)
	seedRunAt(t, rig.pool, root.Key, root.Generation, mergePlace.StepPlace("a"), merger, record.RunEntry{Entry: 1, Task: "Merge a."}, waitMergedAt, true)
	seedRunAt(t, rig.pool, root.Key, root.Generation, testPlace.StepPlace("b"), tester, record.RunEntry{Entry: 1, Task: "Test b."}, waitMergedAt, true)
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		return rig.engine.TakeMerge(ctx, tx, *issue, "a", waitRepo, waitRootNumber, false)
	})
	issueStandsIn(t, rig.pool, root.Key, phase.Testing)
	tasks := tasksOf(t, rig.pool, rig.engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, mergePlace)
	assertTask(t, tasks, "b", record.TaskRunning, testPlace)
	mustTake(t, "b's final test report", rig.fact(intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Task: "b",
		Role: claim.RoleTester, Claim: tester, Entry: 1, Verdict: "pass", Commit: headTwo, Summary: "Tests passed.",
		HandoffRecord: "b-tested", HandoffVersion: 1}))
	issueStandsIn(t, rig.pool, root.Key, phase.Verifying)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, root.Key), "b", record.TaskDone, testPlace)
	return rig
}

func nameLegacyVerifyingTask(t *testing.T, rig *waitRig) {
	t.Helper()
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.coreEvents.NameVerifyingTask(ctx, tx, waitChild)
	})
}

const verifyingOverVersion = 20261224115613

func asTheReleaseBefore(t *testing.T, rig *waitRig, dropped bool) {
	t.Helper()
	if !dropped {
		execSQL(t, rig.pool, "update plan_tasks set verifying_over = false where issue = $1", waitChild)
		return
	}
	chain, err := migrations.WaysBackAbove(verifyingOverVersion - 1)
	if err != nil {
		t.Fatalf("read the ways back: %v", err)
	}
	i := slices.IndexFunc(chain, func(m migrations.MigrationWayBack) bool { return m.Version == verifyingOverVersion })
	if i < 0 {
		t.Fatalf("no embedded migration %d with a way back", verifyingOverVersion)
	}
	if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "drop view retained_tasks"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, chain[i].Block); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, chain[i].SQL); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "create view retained_tasks as select tasks.*, (progress).* from plan_tasks tasks"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", verifyingOverVersion)
		return err
	}); err != nil {
		t.Fatalf("take %s back and apply it again: %v", chain[i].Name, err)
	}
}

// A plan version adds a new sink while the child verifies. Older rows can have no stored
// verifying task, so the loader must find it among the done tasks before starting new work.
func TestAVersionOverRowsTheReleaseBeforeWroteHolds(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{true, false} {
		name := "the migration over the rows of the release before"
		if !dropped {
			name = "rows an older daemon wrote after the migration"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := endedChildChange(t)
			asTheReleaseBefore(t, rig, dropped)
			if got := verifyingOverOf(t, rig, waitChild, changeGeneration); len(got) != 0 && !dropped {
				t.Fatalf("setup: the rows name %v, want none", got)
			}
			closeTree(t, rig)
			x := givenTask(t, "Do x.", "implementer")
			x.ID, x.Needs = "x", []string{"a"}
			updated := rig.fact(ownersPlan(t, waitChild, changeGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
			nameLegacyVerifyingTask(t, rig)
			waiting, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
			named := verifyingOverOf(t, rig, waitChild, changeGeneration)
			t.Logf("after version 2: refusal %+v; x %s at %+v; named %v", updated.Refusal, waiting.State, waiting.Place, named)
			if updated.Refusal != nil || waiting.State != record.TaskWaiting || waiting.Place.Started() || !slices.Equal(named, []string{"a"}) {
				t.Fatalf("version 2 over the rows of the release before = %+v, x %s at %+v, named %v; want it taken, x waiting at no act and a named",
					updated.Refusal, waiting.State, waiting.Place, named)
			}
			x = givenTask(t, "Do x well.", "implementer")
			x.ID, x.Needs = "x", []string{"a"}
			result := rig.fact(ownersPlan(t, waitChild, changeGeneration, 3, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
			after := rig.issue(waitChild)
			got, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
			joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
			if result.Refusal != nil || got.BlockText != "Do x well." {
				t.Fatalf("UNKNOWN: version 3 = %+v with x's text %q; want it taken and written", result.Refusal, got.BlockText)
			}
			if after.Phase != phase.Verifying || after.Generation != changeGeneration || got.State != record.TaskWaiting || got.Place.Started() ||
				len(joins) > 0 || starts > 0 {
				t.Errorf("version 3 left %s in %s at generation %d and x %s at %+v with %d joins and %d starts; want the child verifying and x waiting at no act, nothing started",
					waitChild, after.Phase, after.Generation, got.State, got.Place, len(joins), starts)
			}
		})
	}
}

// A later version still holds over older rows where the waiting sink has already moved.
func TestAVersionOverUnnamedRowsWhoseSinkMovedHolds(t *testing.T) {
	t.Parallel()
	rig := endedChildChange(t)
	closeTree(t, rig)
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	mustTake(t, "version 2", rig.fact(ownersPlan(t, waitChild, changeGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x)))
	asTheReleaseBefore(t, rig, false)
	if got := verifyingOverOf(t, rig, waitChild, changeGeneration); len(got) != 0 {
		t.Fatalf("setup: the rows name %v, want none", got)
	}
	x = givenTask(t, "Do x well.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	result := rig.fact(ownersPlan(t, waitChild, changeGeneration, 3, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x))
	nameLegacyVerifyingTask(t, rig)
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
	named := verifyingOverOf(t, rig, waitChild, changeGeneration)
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	t.Logf("after version 3: refusal %+v; %s in %s at generation %d; x %s at %+v; named %v; joins %d, starts %d", result.Refusal, waitChild,
		after.Phase, after.Generation, got.State, got.Place, named, len(joins), starts)
	if result.Refusal != nil || got.BlockText != "Do x well." {
		t.Fatalf("UNKNOWN: version 3 = %+v with x's text %q; want it taken and written", result.Refusal, got.BlockText)
	}
	if !slices.Equal(named, []string{"a"}) || after.Phase != phase.Verifying || after.Generation != changeGeneration ||
		got.State != record.TaskWaiting || got.Place.Started() || len(joins) > 0 || starts > 0 {
		t.Errorf("version 3 over the unnamed rows left %s in %s at generation %d, named %v, and x %s at %+v with %d joins and %d starts; want a named, the child verifying and x waiting at no act, nothing started",
			waitChild, after.Phase, after.Generation, named, got.State, got.Place, len(joins), starts)
	}
}

func TestNoTaskStartsOverUnnamedRowsWhoseSinkMoved(t *testing.T) {
	t.Parallel()
	rig := endedChildChange(t)
	closeTree(t, rig)
	x := givenTask(t, "Do x.", "implementer")
	x.ID, x.Needs = "x", []string{"a"}
	mustTake(t, "version 2", rig.fact(ownersPlan(t, waitChild, changeGeneration, 2, givenTask(t, "Fix the widget.", "implementer", "reviewer"), x)))
	asTheReleaseBefore(t, rig, false)
	if got := verifyingOverOf(t, rig, waitChild, changeGeneration); len(got) != 0 {
		t.Fatalf("setup: the rows name %v, want none", got)
	}
	var loadedA []coreworkflow.TaskState
	for _, task := range committedCoreState(t, rig.pool, rig.engine, waitChild).Tasks {
		if task.ID == "a" {
			loadedA = append(loadedA, task.State)
		}
	}
	if !slices.Equal(loadedA, []coreworkflow.TaskState{coreworkflow.TaskVerifying}) {
		t.Errorf("the workflow core loads a, the done task no other done task needs, as %v over the unnamed rows; want it once, verifying", loadedA)
	}
	issue := rig.issue(waitChild)
	if err := store.TransactScoped(rig.engine.OpenFact(t.Context()), testpg.ForProject(rig.pool), "the test's fact", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := rig.engine.StartReady(ctx, tx, issue, "a", claim.RoleReviewer); err != nil {
				return err
			}
			return rig.engine.SettleFact(ctx, tx)
		}); err != nil {
		t.Fatal(err)
	}
	after := rig.issue(waitChild)
	got, _ := planOf(t, rig, waitChild, changeGeneration).TaskOf("x")
	joins, starts := joinsAndStartsOn(t, rig, waitChild, "x")
	t.Logf("after StartReady: %s in %s at generation %d; x %s at %+v; joins %d, starts %d", waitChild, after.Phase, after.Generation,
		got.State, got.Place, len(joins), starts)
	if after.Phase != phase.Verifying || after.Generation != changeGeneration || got.State != record.TaskWaiting || got.Place.Started() ||
		len(joins) > 0 || starts > 0 {
		t.Errorf("StartReady over the unnamed rows left %s in %s at generation %d and x %s at %+v with %d joins and %d starts; want the child verifying and x waiting at no act, nothing started",
			waitChild, after.Phase, after.Generation, got.State, got.Place, len(joins), starts)
	}
}

// A tester the version adds attests what it joined: t, a review step needing a, where a was carried
// from the ended change done at an empty head and marked carried unmerged, attests nothing of a, and
// its coverage passes with no evidence. The control: a tester needing a merged implementer, a at h1
// and not marked, still attests a, and its coverage waits for a's evidence.
//
// The fault it catches is attested inputs that list the carried need, under which t waits for a pass
// on a's empty head that no evidence can give.
func TestATesterAVersionAddsAttestsWhatItJoined(t *testing.T) {
	t.Parallel()
	planWith := func(a record.PlanTask) *record.StoredPlan {
		return &record.StoredPlan{TaskAttestations: true,
			Tasks: []record.PlanTask{a, {Task: "t", Needs: []string{"a"}, State: record.TaskRunning}},
			Steps: map[string][]record.PlanStep{
				"a": {{Task: "a", Position: 1, Role: "implementer", Type: "implementation"}, {Task: "a", Position: 2, Role: "reviewer", Type: "review"}},
				"t": {{Task: "t", Position: 1, Role: "reviewer", Type: "review"}},
			}}
	}
	carried := planWith(record.PlanTask{Task: "a", State: record.TaskDone, EndedUnmerged: true})
	if got := carried.AttestedInputs("t", 1); len(got) != 0 || !attesterCovered(carried, "t", "t", nil, nil) {
		t.Fatalf("the tester over a carried unmerged a attests %v and is covered %t, want nothing attested and covered", got, attesterCovered(carried, "t", "t", nil, nil))
	}
	merged := planWith(record.PlanTask{Task: "a", State: record.TaskDone, PassedHead: "h1"})
	if got := merged.AttestedInputs("t", 1); len(got) != 1 || got[0] != "a" || attesterCovered(merged, "t", "t", nil, nil) {
		t.Fatalf("the tester over a merged a attests %v and is covered %t, want a attested and not covered with no evidence", got, attesterCovered(merged, "t", "t", nil, nil))
	}
}
