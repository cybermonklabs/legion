package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	if pr := storedPullRequest(t, rig.pool, waitRepo, waitChildNumber); pr == nil || pr.Issue != waitChild || pr.Task != "a" {
		t.Fatalf("a's own pull request after the re-plan = %+v, want #%d: the fixture's premise", pr, waitChildNumber)
	}
	return rig
}

func mergeInRun(rig *waitRig) {
	rig.t.Helper()
	rig.fact(intake.PullRequestMerged{Repo: waitRepo, Number: waitChildNumber, MergeSHA: waitChildMerge, HeadSHA: headTwo, MergedAt: rig.now})
}

func requestHeldChildClose(rig *waitRig, architect string) {
	t := rig.t
	t.Helper()
	before := rig.issue(waitChild)
	if before.Hold == nil {
		t.Fatalf("%s has no hold before requesting its close", waitChild)
	}
	by, err := claim.NewToken("legion", architect, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	request := intake.CloseRoot{Issue: waitChild, By: by, Generation: before.Generation, Reason: "close the held child"}
	mustTake(t, "request the held child's verified close", rig.fact(request))
	want := record.CloseRequest(before.DispatchStatus, request.Message(), before.Generation)
	if got := queuedStatusRows(t, rig.pool, waitChild); len(got) != 1 || got[0] != want {
		t.Fatalf("%s's status rows = %+v, want only %+v", waitChild, got, want)
	}
	staysHeld(rig, before.Hold.From, before.Status, "the verified close request")
	if got := rig.issue(waitChild).Generation; got != before.Generation {
		t.Fatalf("the verified close request changed generation from %d to %d", before.Generation, got)
	}
}

func TestAWorkerCloseRequestLeavesAHeldMergedChildHeld(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	implementer, err := claim.NewToken("legion", waitChild, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', $2, $3, 'implementer', 1, 'session-implementer', '', 'working', 0, 0, 0, 0)`,
		string(implementer), waitRoot, waitChild); err != nil {
		t.Fatalf("seed the implementer claim of %s: %v", waitChild, err)
	}
	result := rig.fact(intake.CloseRoot{Issue: waitChild, By: implementer, Generation: waitGeneration, Reason: "close the held child"})
	want := intake.IssueOutsideTree(waitChild, implementer, "close_root")
	if result.Refusal == nil || result.Refusal.Code != want.Code {
		t.Fatalf("the worker's close request = %+v, want %s", result.Refusal, want.Code)
	}
	staysHeld(rig, phase.Admitted, "todo", "the worker's refused close request")
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	if got := queuedStatusRows(t, rig.pool, waitChild); len(got) != 0 {
		t.Fatalf("the refused worker request queued status rows %+v", got)
	}
}

func TestTheChildsOwnArchitectRequestsVerifiedCloseWithoutUnholdingIt(t *testing.T) {
	t.Parallel()
	rig := heldMergedChild(t, stoppedBeforeItsFirstStep)
	seedArchitectClaimIn(t, rig.pool, waitRoot, waitChild, waitGeneration, supervise.StateWorking)
	requestHeldChildClose(rig, waitChild)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
	rig.dispatchCloses(waitChild)
	if got := rig.issue(waitChild); record.InWorkflow(got) || got.DispatchStatus != record.DoneStatus {
		t.Fatalf("after Dispatch's close %s stands in %s at status %s, want it out of the workflow at done", waitChild, got.Phase, got.DispatchStatus)
	}
	if got := queuedStatusRows(t, rig.pool, waitChild); len(got) != 0 {
		t.Fatalf("Dispatch's close left status rows %+v", got)
	}
}

func TestAParentCloseRequestLeavesAHeldMergedChildHeldWhileAnotherTaskIsOpen(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		mustTake(t, "the owner's stop of b", rig.fact(ownersStop(t, rig.issue(waitChild), "b")))
	})
	mergeInRun(rig)
	requestHeldChildClose(rig, waitRoot)
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskStopped, stepPlace(1))
}

func TestAParentCloseRequestPreservesAnAttestedSiblingOfAHeldMergedChild(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, true)
	seedPR(t, rig.pool, ownPullRequestOfB(record.PullRequestMerged))
	rig.mergeChild()
	requestHeldChildClose(rig, waitRoot)
	assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "b", record.TaskPassed, stepPlace(1))
}

func TestAParentCloseRequestLeavesEveryHeldMergeForDispatch(t *testing.T) {
	t.Parallel()
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	for _, tc := range []struct {
		name     string
		settled  bool
		selected int
	}{
		{name: "both tasks merged"},
		{name: "one task already settled", settled: true},
		{name: "the current run selects an open pull request", selected: 46},
		{name: "the current run names the other task's pull request", selected: waitChildNumber},
		{name: "one merge predates this generation"},
		{name: "boot has not taken the links"},
		{name: "an unread link holds the close"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskStopped, place: stepPlace(1)}
			b := planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskStopped, place: stepPlace(1)}
			if tc.settled {
				a.state, a.place = record.TaskDone, merge
			}
			rig := heldChild(t, a, b)
			first := record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: waitChildNumber,
				Branch: claim.IssueBranch(waitChild), Base: "main", HeadSHA: headTwo, MergeSHA: waitChildMerge,
				MergedAt: waitMergedAt.Add(-time.Minute), Failing: []string{}}
			last := record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo, Number: 45,
				Branch: claim.IssueBranch(waitChild) + ".b", Base: "main", HeadSHA: "head-b", MergeSHA: "merge-45",
				MergedAt: waitMergedAt, MergedAsOwn: true, Failing: []string{}}
			if tc.settled {
				first.MergedAt, last.MergedAt = last.MergedAt, first.MergedAt
			}
			if tc.selected != 0 {
				seedRunAt(t, rig.pool, waitChild, waitGeneration, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
					agentClaim(t, waitChild, "implementer-2"), record.RunEntry{Entry: 1}, waitMergedAt.Add(-time.Hour), false)
				if tc.selected == 46 {
					seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: waitChild, Repo: waitRepo, Number: 46,
						Branch: last.Branch, Base: "main", HeadSHA: "head-b-open", Failing: []string{}})
				}
				execSQL(t, rig.pool, `update step_starts set pr_repo = $2, pr_number = $4 where issue = $1 and generation = $3 and task = 'b'`,
					waitChild, waitRepo, waitGeneration, tc.selected)
			}
			switch tc.name {
			case "one merge predates this generation":
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().MarkRunStarted(t.Context(), tx, waitChild, waitGeneration, waitRoot, waitMergedAt.Add(-time.Hour), false)
				})
				last.MergedAt = waitMergedAt.Add(-2 * time.Hour)
			case "boot has not taken the links":
				rig.engine.AwaitBoot("api", "held-child-boot")
			case "an unread link holds the close":
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, waitChild, []record.PullRequestLink{{Repo: deployLink.Repo, Number: deployLink.Number}})
				})
			}
			seedPR(t, rig.pool, first)
			seedPR(t, rig.pool, last)

			requestHeldChildClose(rig, waitRoot)
			tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
			assertTask(t, tasks, "a", a.state, a.place)
			assertTask(t, tasks, "b", b.state, b.place)
		})
	}
}

func TestAParentCloseRequestLeavesAHeldMergedChildHeldWhileAnotherTaskIsHeld(t *testing.T) {
	t.Parallel()
	rig := heldChildAfterReplan(t, func(rig *waitRig) {
		seedRecord(t, rig.pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, waitChild, waitGeneration, "b"), "")
		})
		standAsRows(t, rig.pool, waitChild)
	})
	mergeInRun(rig)
	requestHeldChildClose(rig, waitRoot)
	tasks := tasksOf(t, rig.pool, rig.engine, waitChild)
	assertTask(t, tasks, "a", record.TaskStopped, record.TaskPlace{})
	assertTask(t, tasks, "b", record.TaskHeld, stepPlace(1))
}

func TestAParentCloseRequestLeavesAHeldMergedChildHeldWhileAnotherTaskAwaitsItsAttestation(t *testing.T) {
	t.Parallel()
	rig := heldChildAwaitingAttestation(t, false)
	rig.mergeChild()
	requestHeldChildClose(rig, waitRoot)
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
