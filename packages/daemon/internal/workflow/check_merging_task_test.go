package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoTestingTasks is a waitRig whose root, in a tree that runs, holds a plan of two
// tasks that each ran the tester, the project's production check (seedTwoTestingTasks), its #42
// being the pull request of the task that merges. It answers the rig and the claim of that task's
// tester.
func twoTestingTasks(t *testing.T) (*waitRig, claim.Token) {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	seedTreeLifecycle(t, rig.pool, waitRoot)
	tester2 := seedTwoTestingTasks(t, rig, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
		Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: waitGeneration, Status: "retro", DispatchStatus: "retro", Rank: "U",
		LastDispatchSeq: 1}, waitRootNumber, headOne)
	return rig, tester2
}

// twoTestingTasksUnder is twoTestingTasks for the child of the root, which stands in
// implementing on its default plan: the child's #43 is the pull request of its task that merges.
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

// seedTwoTestingTasks records issue, its merger's row and its open pull request number at head on
// its own branch, and a plan of two tasks that each ran the tester, as every plan of two tasks on
// the default steps does: a, `implementer tester` on the issue's own branch and needing b, is the
// task that merges, and stands at its merge; b, `implementer tester` on its own branch, is done.
// a's tester step ran on the numbered claim tester-2, b's on the tester's own claim, which started
// after a's, so the role's latest run is b's. The claims table holds tester-2, so a request for
// every claim of the issue reaches it. It answers tester-2.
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

// openedOnTwoTasks is twoTestingTasks merged, its close waiting in verifying, and its production
// check opened by the first read of its checks there. It fails the test unless the check opened.
func openedOnTwoTasks(t *testing.T) (*waitRig, claim.Token) {
	t.Helper()
	rig, tester2 := twoTestingTasks(t)
	rig.mergeRoot()
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	if check := productionCheck(t, rig.pool, waitRoot); check == nil || !check.Open() || !check.LookOpen {
		t.Fatalf("the check after the first read in verifying = %+v, want it open at its first look", check)
	}
	return rig, tester2
}

// lookStartsOn fails the test unless issue's newest look start names token.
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

// The production check of an issue whose plan has two tasks that each ran the tester opens, and
// it records the task whose merge it reads, the task that merges: its looks run on that task's
// tester, a's tester-2, though the role's latest run is b's. The fault: the check named no task,
// and the read of its worker refused, since two tasks have runs of the tester, so the read in
// verifying failed at each delivery and the check never opened (its control: openCheck recording
// no task, under which the read's fact fails).
func TestTheCheckOfAPlanOfTwoTestingTasksRunsOnTheMergingTasksTester(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	if check := rig.check(waitRoot); check.Task != "a" {
		t.Fatalf("the check names the task %q, want a, the task that merges", check.Task)
	}
	lookStartsOn(t, rig, waitRoot, tester2)
}

func TestAProductionCheckDoesNotBorrowAnUnfinishedTasksTester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state record.TaskState
		input []string
		wrote bool
		reuse bool
	}{
		{name: "another task still needs the shared key", state: record.TaskRunning},
		{name: "all tasks finished", state: record.TaskDone, reuse: true},
		{name: "authored work of a merged input", state: record.TaskDone, input: []string{"b"}, wrote: true},
		{name: "authored work of an unrelated task", state: record.TaskDone, wrote: true, reuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Implementing, "in_progress")
			seedTasks(t, rig.pool, waitRoot, waitGeneration,
				planTask{id: "a", steps: []string{"implementer", "tester:shared"}, agents: []claim.Agent{"implementer", "tester-2"},
					needs: tc.input, state: record.TaskDone, place: record.TaskPlace{Kind: record.PlaceMerge}},
				planTask{id: "b", steps: []string{"implementer:shared", "tester:shared"}, agents: []claim.Agent{"tester-2", "tester-2"},
					state: tc.state, place: stepPlace(1)})
			tester := agentClaim(t, waitRoot, "tester-2")
			seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, tester,
				record.RunEntry{Entry: 1, Task: "Test A."}, waitMergedAt.Add(-time.Hour), false)
			if tc.wrote {
				seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}, tester,
					record.RunEntry{Entry: 2, Task: "Implement B."}, waitMergedAt.Add(-2*time.Hour), false)
				if _, err := rig.pool.Exec(t.Context(), `update step_starts set start_commit = $1, end_commit = $2
					where issue = $3 and task = 'b' and kind = 'step' and place = 1`, headOne, headTwo, waitRoot); err != nil {
					t.Fatal(err)
				}
				seedRunAt(t, rig.pool, waitRoot, waitGeneration, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1},
					agentClaim(t, waitRoot, "implementer-2"), record.RunEntry{Entry: 3, Task: "Continue B."}, waitMergedAt.Add(-time.Hour), false)
			}
			issue := rig.issue(waitRoot)
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				return rig.engine.openTaskCheck(ctx, tx, issue, "a", record.Merge{Repo: waitRepo, Number: waitRootNumber, SHA: waitRootMerge}, false)
			})
			looks := rig.lookStarts(waitRoot)
			if len(looks) != 1 {
				t.Fatalf("started %d checking attempts, want one", len(looks))
			}
			got, err := looks[0].ClaimOf("legion", waitRoot)
			if err != nil || (got == tester) != tc.reuse {
				t.Fatalf("the look starts on %s (%v), reuse %s = %t, want %t", got, err, tester, got == tester, tc.reuse)
			}
			if recorded := rig.check(waitRoot).Worker; recorded != got {
				t.Fatalf("the stored check names %s, want the same claim as its look %s", recorded, got)
			}
		})
	}
}

// The failure of the claim a check's looks run on ends the open look, and the failure of another
// claim of the role does not. a's tester-2 runs the looks: the failure of the tester's own claim,
// b's, leaves the look open, and tester-2's failure ends it, a failed look. The fault: the failure
// was judged against the role's open run, else its own claim, so with no tester run open the
// tester's own claim's failure ended the look and tester-2's was not recognised (its control:
// claimFailed comparing the failed claim with the role's own token).
func TestOnlyTheFailureOfTheClaimTheLooksRunOnEndsALook(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	own := failedClaim(waitRoot, claim.RoleTester)
	rig.fact(own)
	if check := rig.check(waitRoot); !check.LookOpen || check.FailedLooks != 0 {
		t.Fatalf("the check after the failure of the tester's own claim = %+v, want look 1 open and no failed look", check)
	}
	numbered := failedClaim(waitRoot, claim.RoleTester)
	numbered.Claim = tester2
	rig.fact(numbered)
	if check := rig.check(waitRoot); check.LookOpen || check.FailedLooks != 1 {
		t.Fatalf("the check after the failure of %s = %+v, want look 1 ended, one failed look", tester2, check)
	}
}

// The end of the retro after the close spares the claim the open check's looks run on, the
// merging task's tester-2, which the check's close stops. The fault: the retro's end read the
// role's latest run of any task, b's, and closed tester-2 by its slot while the check still ran
// on it (its control: stopIssueAfterRetro reading the role's last run of any task over the issue's runs).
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

// A person's close of a merged child opens its check at the leave, which spares the claim the
// check's looks run on, the merging task's tester-2: no issue_close or suspend of the close stops
// it, and the first look starts on it. The fault: the leave spared the role's open run's claim,
// else its own, so with no tester run open it closed tester-2 (its control: the leave reading the
// spared claim from the role's open runs).
func TestTheLeaveSparesTheClaimTheChecksLooksRunOn(t *testing.T) {
	t.Parallel()
	rig, tester2 := twoTestingTasksUnder(t)
	rig.mergeChild()
	rig.stands(waitChild, phase.Verifying, "testing")
	rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild, Parent: waitRoot, Rank: "V"})
	if check := productionCheck(t, rig.pool, waitChild); check == nil || !check.Open() || check.Task != "a" {
		t.Fatalf("the check after the child's close = %+v, want it open on task a", check)
	}
	lookStartsOn(t, rig, waitChild, tester2)
	for _, op := range []string{"issue_close", "suspend"} {
		for _, row := range superviseRowsOf(t, rig.pool, waitChild, op) {
			if got, err := row.ClaimOf("legion", waitChild); err == nil && got == tester2 {
				t.Fatalf("the child's close queued a %s of %s, the claim the check's looks run on", op, tester2)
			}
		}
	}
}

func TestParkingAMergedChildSparesBothOpenCheckWorkers(t *testing.T) {
	t.Parallel()
	childLeaveSparesBothOpenCheckWorkers(t, "icebox", "suspend")
}

func TestClosingAMergedChildSparesBothOpenCheckWorkers(t *testing.T) {
	t.Parallel()
	childLeaveSparesBothOpenCheckWorkers(t, "done", "issue_close")
}

func childLeaveSparesBothOpenCheckWorkers(t *testing.T, status, op string) {
	t.Helper()
	rig, firstWorker := twoTestingTasksUnder(t)
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, passing("c-after", waitChildMerge)))
	if first := rig.check(waitChild); !first.Open() || first.Task != "a" {
		t.Fatalf("premise: a's production check did not open: %+v", first)
	}
	secondWorker := agentClaim(t, waitChild, "tester")
	child := rig.issue(waitChild)
	rig.now = rig.now.Add(time.Second)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(t.Context(), tx, record.ProductionCheck{
			Issue: waitChild, Project: child.Project, Tree: child.Tree, Repo: waitRepo, Number: 44, MergeSHA: waitLaterMerge,
			OpenedAt: rig.now, BoundAt: rig.now.Add(time.Hour), Role: claim.RoleTester, Task: "b",
			Generation: child.Generation, OpenedGeneration: child.Generation,
		})
	})
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.leave(ctx, tx, child, status, "the person")
	})
	for _, row := range superviseRowsOf(t, rig.pool, waitChild, op) {
		token, err := row.ClaimOf("legion", waitChild)
		if err != nil {
			t.Fatal(err)
		}
		if token == firstWorker || token == secondWorker {
			t.Fatalf("the child's %s queued %s for %s while its production check was open", status, op, token)
		}
	}
	if suspends := issueSuspensions(t, rig.pool, waitChild); len(suspends) != 0 {
		t.Fatalf("the child's %s suspended its pod while two production checks were open: %+v", status, suspends)
	}
}
