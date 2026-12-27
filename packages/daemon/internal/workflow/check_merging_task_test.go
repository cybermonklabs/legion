package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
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

func TestTheCheckOfAPlanOfTwoTestingTasksRunsOnTheMergingTasksTester(t *testing.T) {
	t.Parallel()
	rig, tester2 := openedOnTwoTasks(t)
	if check := rig.check(waitRoot); check.Task != "a" {
		t.Fatalf("the check names the task %q, want a, the task that merges", check.Task)
	}
	lookStartsOn(t, rig, waitRoot, tester2)
}

func TestTwoTaskMergesWithoutTestersStartOnDistinctClaims(t *testing.T) {
	t.Parallel()
	rig := newWaitRigOn(t, attestationPool(t), claim.RoleTester)
	root := stepRootIssue(t, rig.pool, waitRoot, phase.Merging, waitGeneration)
	place := record.TaskPlace{Kind: record.PlaceMerge}
	merges := []record.Merge{
		{Repo: waitRepo, Number: waitRootNumber, Base: "main", Head: headOne, SHA: waitRootMerge, MergedAt: waitMergedAt},
		{Repo: waitRepo, Number: waitChildNumber, Base: "main", Head: headTwo, SHA: waitLaterMerge, MergedAt: waitMergedAt.Add(time.Second)},
	}
	taskIDs := []string{"left", "right"}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		givenAt := waitMergedAt.Add(-time.Hour)
		version := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 1, ArtifactID: "separate-deliveries",
			Source: record.PlanSourceOwner, GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: givenAt}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, task := range taskIDs {
			tasks = append(tasks, record.PlanTask{Issue: root.Key, Generation: root.Generation, PlanVersion: 1, Task: task,
				BlockText: "Deliver " + task + ".", Merges: true, State: record.TaskRunning, Place: place})
			steps = append(steps,
				record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task, Position: 1,
					Role: "implementer", Agent: claim.Agent("implementer-" + task), Type: plan.TypeImplementation},
				record.PlanStep{Issue: root.Key, Generation: root.Generation, Task: task, Position: 2,
					Role: "reviewer", Agent: claim.Agent("reviewer-" + task), Type: plan.TypeReview})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, root.Key, root.Generation, 1, planRolesOf(root.Key, root.Generation, 1, steps, nil)); err != nil {
			return err
		}
		for i, merge := range merges {
			if err := records.SetPassedHead(ctx, tx, root.Key, root.Generation, taskIDs[i], merge.Head); err != nil {
				return err
			}
		}
		return records.MarkRunStarted(ctx, tx, root.Key, root.Generation, root.Tree, givenAt, true)
	})
	walksTodaysLine(t, rig.pool, root.Key, root.Generation)
	standAsRows(t, rig.pool, root.Key)

	branches := []string{claim.IssueBranch(root.Key), claim.TaskBranchOfGive(root.Key, taskIDs[1], 1)}
	for i, merge := range merges {
		task := taskIDs[i]
		seedTaskBranch(t, rig.pool, root.Key, task, branches[i])
		seedPR(t, rig.pool, record.PullRequest{Issue: root.Key, Task: task, Generation: int64(root.Generation), Repo: merge.Repo,
			Number: merge.Number, Branch: branches[i], Base: merge.Base, HeadSHA: merge.Head, State: record.PullRequestOpen, Failing: []string{}})
		merger := agentClaim(t, root.Key, claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber+i))
		seedPhase(t, rig.pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: merger, StepTask: task, HandoffCommit: merge.Head})
		seedRunAt(t, rig.pool, root.Key, root.Generation, place.StepPlace(task), merger,
			record.RunEntry{Entry: 1, Task: "Merge " + task + "."}, waitMergedAt.Add(-time.Minute), true)
	}
	for i, merge := range merges {
		mustSpend(t, taskIDs[i]+"'s pull request merge", rig.fact(intake.PullRequestMerged{
			Repo: merge.Repo, Number: merge.Number, HeadSHA: merge.Head, MergeSHA: merge.SHA, Base: merge.Base, MergedAt: merge.MergedAt,
		}))
	}
	rig.read(root.Key, answerOf(root.Key, nil, noResult("c-after", waitLaterMerge)))

	checks := checkOfEachMerge(t, rig.pool, root.Key, "both task deliveries and the Verification read", merges...)
	looks := rig.lookStarts(root.Key)
	if len(looks) != len(checks) {
		t.Fatalf("queued %d production look starts, want one for each of the %d merged tasks", len(looks), len(checks))
	}
	var workers [2]claim.Token
	for i, check := range checks {
		if check.Task != taskIDs[i] || check.Generation != root.Generation || !check.Open() || !check.LookOpen || check.Looks != 1 {
			t.Fatalf("the production check of %s = %+v, want its first look open in generation %d", taskIDs[i], check, root.Generation)
		}
		at := slices.IndexFunc(looks, func(start record.SuperviseRequest) bool {
			return start.CheckOpenedAt.Equal(check.OpenedAt) && start.CheckLook == check.Looks && start.Role == claim.RoleTester
		})
		if at < 0 {
			t.Fatalf("no tester start for the production check of task %s at merge %s", check.Task, check.MergeSHA)
		}
		workers[i] = startClaim(t, root.Key, looks[at])
	}
	if workers[0] == workers[1] {
		t.Fatalf("production checks of %s (%s) and %s (%s) both target tester claim %s, want distinct claims",
			checks[0].Task, checks[0].MergeSHA, checks[1].Task, checks[1].MergeSHA, workers[0])
	}

	first, second := checks[0], checks[1]
	failure := failedClaim(root.Key, claim.RoleTester)
	failure.OpenedAt = first.OpenedAt
	failure.Claim = workers[1]
	mustSpend(t, "the other tester's failure naming the first check", rig.fact(failure))
	if got := readNamedCheck(t, rig, first); !got.LookOpen || got.FailedLooks != 0 {
		t.Fatalf("the other tester's failure changed the first check to %+v", got)
	}
	failure.Claim = workers[0]
	mustSpend(t, "the first check's tester fails", rig.fact(failure))
	retry := readNamedCheck(t, rig, first)
	if retry.LookOpen || retry.FailedLooks != 1 || retry.WakeAt == nil {
		t.Fatalf("the first check after its own tester failed = %+v, want one failed look with a retry", retry)
	}
	rig.now = *retry.WakeAt
	mustSpend(t, "the first check's retry", rig.fact(intake.CheckWakeDue{Issue: root.Key, OpenedAt: first.OpenedAt, Look: 1, WakeAt: *retry.WakeAt}))
	retry = readNamedCheck(t, rig, first)
	looks = rig.lookStarts(root.Key)
	start := looks[len(looks)-1]
	if !retry.LookOpen || retry.Looks != 2 || !start.CheckOpenedAt.Equal(first.OpenedAt) || start.CheckLook != 2 ||
		startClaim(t, root.Key, start) != workers[0] {
		t.Fatalf("the first check's retry = %+v with start %+v, want look 2 on the same tester claim", retry, start)
	}

	mark := lastOutboxID(t, rig.pool)
	mustSpend(t, "the first check passes", rig.fact(intake.CheckReport{
		Issue: root.Key, OpenedAt: first.OpenedAt, Look: retry.Looks, Claim: workers[0], Verdict: "pass",
	}))
	var stopped []claim.Token
	for _, op := range supervisesSince(t, rig.pool, root.Key, mark) {
		if op.Op == "issue_close" && op.Role == claim.RoleTester {
			stopped = append(stopped, startClaim(t, root.Key, op))
		}
	}
	if len(stopped) != 1 || stopped[0] != workers[0] {
		t.Fatalf("the first check's pass closes tester claims %v, want only %s", stopped, workers[0])
	}
	if got := readNamedCheck(t, rig, second); !got.Open() || !got.LookOpen || got.Looks != 1 || got.FailedLooks != 0 {
		t.Fatalf("the first check's failure, retry and pass left the other check %+v, want its original open look", got)
	}
}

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
	for _, op := range []string{"issue_close", "end_session"} {
		for _, row := range superviseRowsOf(t, rig.pool, waitChild, op) {
			if got, err := row.ClaimOf("legion", waitChild); err == nil && got == tester2 {
				t.Fatalf("the child's close queued a %s of %s, the claim the check's looks run on", op, tester2)
			}
		}
	}
}
