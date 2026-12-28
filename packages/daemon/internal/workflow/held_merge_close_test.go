package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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

var stoppedBeforeItsFirstStep = planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
	state: record.TaskStopped}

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
		if _, err := records.AdvanceJoinAttempt(ctx, tx, waitChild, waitGeneration, "a"); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, waitChild, waitGeneration, "a", "joined-a", map[string]string{"b": "head-b"}); err != nil {
			return err
		}
		return nil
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
