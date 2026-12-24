package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func recordedPullRequestOf(t *testing.T, pool *pgxpool.Pool, key, task string) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		records := record.NewStore()
		issue, err := records.Issue(t.Context(), tx, key)
		if err != nil {
			return err
		}
		pr, err = records.PullRequestOfTask(t.Context(), tx, storedTaskID(t, tx, records, key, issue.Generation, task))
		return err
	})
	return pr
}

func heldChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	return heldChildIn(newWaitRig(t, ""), tasks...)
}

func heldChildIn(rig *waitRig, tasks ...planTask) *waitRig {
	t := rig.t
	t.Helper()
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	seedIssue(t, rig.pool, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: waitChild, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped},
		Generation: waitGeneration, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1})
	seedTasks(t, rig.pool, waitChild, waitGeneration, tasks...)
	merges, first := claim.IssueBranch(waitChild), true
	for _, task := range tasks {
		if !task.place.Started() {
			continue
		}
		branch := claim.IssueBranch(waitChild)
		if !first {
			branch += "." + task.id
		}
		first = false
		seedTaskBranch(t, rig.pool, waitChild, task.id, branch)
		if task.id == "a" {
			merges = branch
		}
	}
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
		Branch: merges, Base: "main", HeadSHA: headTwo, Failing: []string{}})
	seedArchitectClaim(t, rig.pool, waitRoot)
	return rig
}

func heldMergedChild(t *testing.T, tasks ...planTask) *waitRig {
	t.Helper()
	rig := heldChild(t, tasks...)
	rig.mergeChild()
	return rig
}

func heldChildAfterReplan(t *testing.T, leaveB func(rig *waitRig)) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedArchitectClaim(t, rig.pool, waitRoot)
	a := givenTask(t, "Build the widget.", "implementer", "tester")
	mustTake(t, "version 1", rig.fact(ownersPlan(t, waitChild, waitGeneration, 1, a)))
	firstStep(t, rig.pool, rig.engine, waitChild)
	rig.fact(intake.PullRequestOpened{Repo: waitRepo, Number: waitChildNumber, Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo,
		UpdatedAt: rig.now})
	mustTake(t, "the owner's stop of a", rig.fact(ownersStop(t, rig.issue(waitChild), "a")))
	a.Needs = []string{"b"}
	b := givenTask(t, "Build the part.", "implementer", "tester")
	b.ID = "b"
	mustTake(t, "version 2", rig.fact(ownersPlan(t, waitChild, waitGeneration, 2, a, b)))
	leaveB(rig)
	mustTake(t, "the owner's stop of a where it waits", rig.fact(ownersStop(t, rig.issue(waitChild), "a")))
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	if a, b := tasks["a"], tasks["b"]; a.Branch != claim.IssueBranch(waitChild) || b.Branch != claim.IssueBranch(waitChild)+".b" {
		t.Fatalf("after the re-plan a holds %q and b %q, want a on %s and b on its own branch: the fixture's premise", a.Branch, b.Branch,
			claim.IssueBranch(waitChild))
	}
	if pr := recordedPullRequestOf(t, rig.pool, waitChild, "a"); pr == nil || pr.Number != waitChildNumber {
		t.Fatalf("a's own pull request after the re-plan = %+v, want #%d: the fixture's premise", pr, waitChildNumber)
	}
	return rig
}

func mergeInRun(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: rig.now})
}

var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

func TestARepeatedMergeLeavesTheHeldChangeThatFollowsItOpen(t *testing.T) {
	t.Parallel()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	child.NextChangeFollows, child.NextChangeFollowsRepo = waitChildNumber, waitRepo
	seedIssue(t, rig.pool, child)
	var carried int64
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		carried, err = record.NewStore().PutDefect(t.Context(), tx, record.Defect{Issue: waitChild, Generation: waitGeneration - 1,
			Kind: record.DefectKindDefect, Text: "The page is blank after a save.", Role: claim.RoleArchitect, Head: headTwo, ReportedAt: rig.now,
			CarriedBy: waitGeneration})
		return err
	})
	rig.mergeChild()
	if got := rig.issue(waitChild); got.Generation != waitGeneration || got.NextChange != waitGeneration {
		t.Fatalf("%s stands at generation %d with change %d open, want %d with change %d still open: the change merged nothing of its own",
			waitChild, got.Generation, got.NextChange, waitGeneration, waitGeneration)
	}
	if rows := rig.defectRows(waitChild); len(rows) != 1 || rows[0].id != carried || rows[0].carriedBy != waitGeneration || rows[0].merged ||
		rows[0].withdrawn {
		t.Fatalf("the reasons of %s = %+v, want defect %d carried by change %d and not merged", waitChild, rows, carried, waitGeneration)
	}
	if ended := rig.stored(waitChild).Ended; ended != nil {
		t.Fatalf("the stored wait's end = %+v, want none: change %d merged nothing of its own", ended, waitGeneration)
	}
	staysHeld(rig, phase.Admitted, "todo", "the repeated merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
}

func TestAMergedChildWaitsForItsChecksThenCloses(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	rig.entryStands(waitChild, waitChildNumber, waitChildMerge, headTwo)
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-child", waitChildMerge)))
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.statusWrites(waitChild, "done"); got != 0 {
		t.Fatalf("%s's done status writes = %d, want none while a check has no pass", waitChild, got)
	}
	if stored := rig.stored(waitChild); len(stored.Checks) != 1 || stored.Checks[0].ID != "c-child" || stored.Checks[0].Reason != dispatch.PassStandsReasonNoResult {
		t.Fatalf("%s's stored wait's checks = %+v, want c-child with no result", waitChild, stored.Checks)
	}
	document, err := record.CloseWaitDocument(rig.issue(waitChild))
	if err != nil {
		t.Fatalf("render %s's close-wait.md: %v", waitChild, err)
	}
	if !strings.Contains(document, "`c-child`") {
		t.Fatalf("%s's close-wait.md names no c-child:\n%s", waitChild, document)
	}
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	closedOnChecks(t, rig, waitChild)
}

func staysHeld(rig *waitRig, from phase.Phase, status, after string) {
	rig.t.Helper()
	rig.stands(waitChild, phase.Held, status)
	if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != from || hold.Reason != record.HoldTaskStopped {
		rig.t.Fatalf("%s's hold after %s = %+v, want it held from %s for its stopped task", waitChild, after, hold, from)
	}
	for _, kind := range []string{"close_wait_publish", "close_read"} {
		if got := rig.rows(waitChild, kind); got != 0 {
			rig.t.Fatalf("%s's %s rows after %s = %d, want none", waitChild, kind, after, got)
		}
	}
	if got := rig.statusWrites(waitChild, "testing"); got != 0 {
		rig.t.Fatalf("%s's testing status writes after %s = %d, want none", waitChild, after, got)
	}
}

func TestAMergeAloneLeavesAChildHeldWithItsTaskStoppedWhereItStands(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	staysHeld(rig, phase.Admitted, "todo", "its merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if got := noticesOfKind(t, rig.pool, waitChild, "pr-merged"); len(got) != 1 {
		t.Fatalf("pr-merged notices on %s = %+v, want one", waitChild, got)
	}
}

func TestAMergeLeavesAHeldChildHeldWhileAnotherTaskIsStopped(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
}

func TestAMergeLeavesAHeldChildHeldBesideATaskThatStandsAsMerged(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the merge")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

func TestAMergeLeavesAHeldChildHeldWhileAnotherTaskIsHeld(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "b"), "")
		})
		standAsRows(t, rig.pool, waitChild)
	})
	mergeInRun(rig)
	staysHeld(rig, phase.Admitted, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
}

func TestAMergeLeavesAHeldChildHeldWhileAnotherTaskAwaitsItsAttestation(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	staysHeld(rig, phase.Implementing, PhaseStatus(phase.Implementing), "the merge")
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskPassed, stepPlace(1))
}

func heldChildAwaitingAttestation(t *testing.T, bOpened bool) *waitRig {
	t.Helper()
	pool := attestationPool(t)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), true)
	})
	needed := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskPassed, place: stepPlace(1)}
	merges := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"}, state: record.TaskRunning,
		place: stepPlace(1)}
	rig := heldChildIn(newWaitRigOn(t, pool, ""), needed, merges)
	assertAttestationRun(t, pool, waitChild, waitGeneration)
	ran := waitMergedAt.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if _, err := records.WaitForJoin(ctx, tx, waitChild, waitGeneration, "a", ran); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "a", "joined-a", map[string]string{"b": "head-b"}); err != nil {
			return err
		}
		if err := records.SetJoinResult(ctx, tx, waitChild, waitGeneration, "a", nil, false); err != nil {
			return err
		}
		return records.SetStepWait(ctx, tx, waitChild, waitGeneration, "a", record.StepWaitNone, nil)
	})
	child := rig.issue(waitChild)
	child.Status, child.DispatchStatus = PhaseStatus(phase.Implementing), PhaseStatus(phase.Implementing)
	seedIssue(t, pool, child)
	if bOpened {
		seedPR(t, pool, ownPullRequestOfB(record.PullRequestOpen))
	}
	for _, task := range []planTask{needed, merges} {
		seedRunAt(t, pool, waitChild, waitGeneration, record.StepPlace{Task: task.id, Kind: record.PlaceStep, Place: 1},
			agentClaim(t, waitChild, task.agents[0]), record.RunEntry{Entry: 1}, ran, false)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.StopTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "a"), "the owner stopped it")
	})
	standAsRows(t, pool, waitChild)
	return rig
}

func ownPullRequestOfB(state record.PullRequestState) record.PullRequest {
	return record.PullRequest{State: state, Issue: waitChild, Repo: waitRepo, Number: 45, Branch: claim.IssueBranch(waitChild), Base: "main",
		HeadSHA: "head-b", Failing: []string{}}
}
