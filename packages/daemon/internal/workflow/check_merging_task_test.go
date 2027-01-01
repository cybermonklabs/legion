package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func twoTestingTasks(t *testing.T) (*waitRig, claim.Token) {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	seedTreeLifecycle(t, rig.pool, waitRoot)
	tester2 := seedTwoTestingTasks(t, rig, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U",
		LastDispatchSeq: 1}, waitRootNumber, headOne)
	return rig, tester2
}

func twoTestingTasksUnder(t *testing.T) (*waitRig, claim.Token) {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	parent := waitRoot
	tester2 := seedTwoTestingTasks(t, rig, record.Issue{Key: waitChild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: waitChild, Parent: &parent, Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro",
		Rank: "V", LastDispatchSeq: 1}, waitChildNumber, headTwo)
	return rig, tester2
}

func seedTwoTestingTasks(t *testing.T, rig *waitRig, issue record.Issue, number int, head string) claim.Token {
	t.Helper()
	seedIssue(t, rig.pool, issue)
	seedPhase(t, rig.pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleMerger, Claim: "merger-of-" + claim.Token(issue.Key), HandoffCommit: head})
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: waitRepo, Number: number,
		Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: head, Failing: []string{}})
	seedTasks(t, rig.pool, issue.Key, issue.Generation,
		planTask{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester-2"}, needs: []string{"b"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskDone,
			place: stepPlace(2)})
	seedTaskBranch(t, rig.pool, issue.Key, "a", claim.IssueBranch(issue.Key))
	seedTaskBranch(t, rig.pool, issue.Key, "b", claim.IssueBranch(issue.Key)+".b")
	if seeded := rig.issue(issue.Key); seeded.Phase != phase.Merging {
		t.Fatalf("UNKNOWN: the seeded %s stands in %s, want merging: the case's premise", issue.Key, seeded.Phase)
	}
	tester2 := agentClaim(t, issue.Key, "tester-2")
	seedRunAt(t, rig.pool, issue.Key, issue.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, tester2,
		record.RunEntry{Entry: 2, Task: "Test a."}, waitMergedAt.Add(-2*time.Hour), false)
	seedRunAt(t, rig.pool, issue.Key, issue.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, wakeTokenOf(t, issue.Key, claim.RoleTester),
		record.RunEntry{Entry: 1, Task: "Test b."}, waitMergedAt.Add(-time.Hour), false)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, $3, $4, $5, $6, 'ses-tester-2', '/sessions/ses-tester-2.jsonl', 'ready', 0, 0, 0, 0)`,
		string(tester2), project, issue.Tree, issue.Key, string(claim.RoleTester), int64(issue.Generation)); err != nil {
		t.Fatalf("record the claim %s: %v", tester2, err)
	}
	return tester2
}

func lookStartsOn(t *testing.T, rig *waitRig, issue string, token claim.Token) {
	t.Helper()
	looks := rig.lookStarts(issue)
	if len(looks) == 0 {
		t.Fatalf("%s has no look start, want one on %s", issue, token)
	}
	if got, err := looks[len(looks)-1].ClaimOf("legion", issue); err != nil || got != token {
		t.Fatalf("the newest look of %s starts on %q (%v), want %s", issue, got, err, token)
	}
}

func openedOnTwoTasks(t *testing.T) (*waitRig, claim.Token) {
	t.Helper()
	rig, tester2 := twoTestingTasks(t)
	takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the stored merge opens its check = %+v, want it open at its first look", check)
	}
	return rig, tester2
}

func TestTheCheckOfAPlanOfTwoTestingTasksRunsOnTheMergingTasksTester(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	if check := rig.check(waitRoot); check.Task != "a" {
		t.Fatalf("the check names the task %q, want a, the task that merges", check.Task)
	}
	lookStartsOn(t, rig, waitRoot, tester2)
}

func TestOnlyTheFailureOfTheClaimTheLooksRunOnClosesTheCheck(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	own := failedClaim(waitRoot, claim.RoleTester)
	rig.fact(own)
	if check := rig.check(waitRoot); !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the failure of the tester's own claim = %+v, want it open at look 1", check)
	}
	numbered := failedClaim(waitRoot, claim.RoleTester)
	numbered.Claim = tester2
	rig.fact(numbered)
	if check := rig.check(waitRoot); check.LookOpen || check.Open() || check.Outcome != record.CheckNotRun || check.FailedLooks != 0 {
		t.Fatalf("the check after the failure of %s = %+v, want it closed as not run, with no failed look counted", tester2, check)
	}
}

func TestTheRetrosEndSparesTheClaimTheChecksLooksRunOn(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	mark := lastOutboxID(t, rig.pool)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := rig.engine.store.Issue(ctx, tx, waitRoot)
		if err != nil {
			return err
		}
		return rig.engine.stopIssueAfterRetro(ctx, tx, *issue, *issue, record.RunRetro{Agent: tester2, Outcome: record.RetroOutcomeStopped})
	})
	slot, _ := tester2.Slot()
	for _, row := range supervisesSince(t, rig.pool, waitRoot, mark) {
		if row.Op == "issue_close" && (row.Role == claim.Role(slot) || row.Claim == tester2) {
			t.Fatalf("the retro's end queued an issue_close of %s (claim %q): the check's looks run on %s", row.Role, row.Claim, tester2)
		}
	}
}

// A leave other than done keeps the issue's open check and spares the claim its looks run on. A done
// leave closes the check instead (closeCheckOfARunThatLeft).
func TestALeaveOtherThanDoneSparesTheClaimTheChecksLooksRunOn(t *testing.T) {
	t.Parallel()
	rig, tester2 := twoTestingTasksUnder(t)
	takeMergeAndOpenCheck(t, rig, waitChild, waitChildNumber, waitChildMerge, headTwo)
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitChild, Parent: waitRoot, Rank: "V",
		StatusChanged: true})
	if check := productionCheck(t, rig.pool, waitChild); check == nil || !check.Open() || check.Task != "a" {
		t.Fatalf("the check after the child's backlog = %+v, want it open on task a", check)
	}
	lookStartsOn(t, rig, waitChild, tester2)
	for _, op := range []string{"issue_close", "end_session"} {
		for _, row := range superviseRowsOf(t, rig.pool, waitChild, op) {
			if got, err := row.ClaimOf("legion", waitChild); err == nil && got == tester2 {
				t.Fatalf("the child's backlog queued a %s of %s, the claim the check's looks run on", op, tester2)
			}
		}
	}
}
