package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// twoTasksAtStep is the issue at step with two tasks of a plan of several running at once, each at
// its step 2 of a role the deployment defines: task a's checker, whose agent is check-a, and task
// b's critic, whose agent is crit-b. a's step comes first in task id order.
func twoTasksAtStep() Issue {
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	return Issue{Key: "LEGION-208", Project: "legion", Phase: phase.Step, Generation: 1, Running: []RunningStep{
		{Task: "a", Place: at, Role: "checker", Phase: phase.Step, Agent: "check-a", RunsAsAgent: "check-a"},
		{Task: "b", Place: at, Role: "critic", Phase: phase.Step, Agent: "crit-b", RunsAsAgent: "crit-b"},
	}}
}

// askedTaskPullRequests reads a's #42 and b's #45 through their stored task identities and assigned
// branches. Each holds the implementer's ask at step; the plan's needs make b merge iff bMerges.
func askedTaskPullRequests(t *testing.T, tx pgx.Tx, bMerges bool) (PullRequest, PullRequest) {
	t.Helper()
	ctx, records := t.Context(), NewStore()
	issue := issueFixture("LEGION-208")
	issue.Generation = 1
	must(t, writeIssue(ctx, tx, records, issue))
	version := 1
	if stored := readPlan(t, tx, issue.Key, issue.Generation); stored != nil {
		version = stored.Version.Version + 1
	}
	v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: version, ArtifactID: planAuthor,
		Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	tasks := []PlanTask{
		{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: version, State: TaskWaiting},
		{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: version, State: TaskWaiting},
	}
	merging := 0
	if bMerges {
		merging = 1
	}
	tasks[merging].Needs = []string{tasks[1-merging].Task}
	putPlan(t, tx, v, tasks, nil)
	var pulls [2]PullRequest
	for i, task := range tasks {
		id := taskOf(t, tx, issue.Key, issue.Generation, task.Task).ID
		branch, err := records.AssignTaskBranch(ctx, tx, id)
		must(t, err)
		pr := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Base: issue.DefaultBranch,
			State: PullRequestOpen, Number: 42 + 3*i, HeadSHA: "head-" + task.Task,
			MergeForward: &MergeForward{Head: "head-" + task.Task, Base: "main", Phase: phase.Step,
				Role: claim.RoleImplementer, Why: ConflictCheckNotGreen}}
		must(t, records.PutPullRequest(ctx, tx, pr))
		read, err := records.PullRequestOfTask(ctx, tx, id)
		must(t, err)
		if read == nil || read.Task != task.Task || read.Branch != branch {
			t.Fatalf("task %s's pull request = %+v, want its row on %s", task.Task, read, branch)
		}
		pulls[i] = *read
	}
	merge, err := records.MergePullRequestRow(ctx, tx, issue.Key)
	must(t, err)
	if merge == nil || merge.Number != pulls[merging].Number {
		t.Fatalf("the plan's merge pull request = %+v, want task %s's #%d", merge, tasks[merging].Task, pulls[merging].Number)
	}
	return pulls[0], pulls[1]
}

func TestAMergeForwardHoldOfOneTaskAtStepReachesThatTasksRoleAlone(t *testing.T) {
	t.Parallel()
	issue := twoTasksAtStep()
	tx := runFixtureTx(t)
	runs := []Run{
		storedReaderRun(t, tx, issue.Key, StepPlace{Task: "a", Kind: PlaceStep, Place: 2}, "checker", "legion-legion-legion-208-check-a", 1),
		storedReaderRun(t, tx, issue.Key, StepPlace{Task: "b", Kind: PlaceStep, Place: 2}, "critic", "legion-legion-legion-208-crit-b", 2),
	}
	a, b := askedTaskPullRequests(t, tx, false)
	aggregate := b
	aggregate.Task = ""
	for _, tc := range []struct {
		name  string
		pr    PullRequest
		role  claim.Role
		holds bool
	}{
		{"b's critic on b's pull request", b, "critic", true},
		{"a's checker on b's pull request", b, "checker", false},
		{"b's critic on a's pull request", a, "critic", false},
		{"the issue-wide aggregate's first role", aggregate, "checker", true},
	} {
		if got := MergeForwardHolds(&tc.pr, issue, runs, phase.Step, tc.role); got != tc.holds {
			t.Errorf("%s: the ask holds = %t, want %t", tc.name, got, tc.holds)
		}
	}
	if worker, told := MergeForwardWorker(MergeForwardLanded, issue, runs, "b", phase.Step); !told || worker != "critic" {
		t.Errorf("b's landed message goes to %q (told %t), want b's critic", worker, told)
	}
	if worker := issue.RunWorkerAt(runs, "", phase.Step); worker != "checker" {
		t.Errorf("the aggregate's first worker is %q, want checker", worker)
	}
	if worker := issue.RunWorkerAt(runs, "c", phase.Step); worker != "" {
		t.Errorf("task c, which runs no step, names worker %q", worker)
	}
}

// taskRowsStore is a Store whose Phases answers no row and whose TaskPullRequestRows answers prs,
// the rows of each task's pull request. Every other method is the embedded store's, nil here: a
// reader that calls one fails the test.
type taskRowsStore struct {
	phaseRowsStore
	prs []PullRequest
}

func (taskRowsStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) { return nil, nil }

func (s taskRowsStore) TaskPullRequestRows(context.Context, pgx.Tx, string) ([]PullRequest, error) {
	return s.prs, nil
}

// The idle view reads the hold of a merge forward for each claim on its own task: of the pod of
// the issue at step, where a's checker agent check-a and b's critic agent crit-b each run a step at step,
// the claim of crit-b is held by the ask on b's #45 and the claim of check-a is not, whether b's
// #45 is the pull request of the task that merges or not. Once the ask lands, crit-b is held no
// more. The reminder hold and the backstop of a released or pause-stopped worker read these facts
// (workflow's IdleRelease, internal/daemon's getsBackstop).
//
// The fault it catches is one pull request read for the whole pod. The control is FillIdleClaimsAt
// keeping pr = merge in its found-run branch instead of selecting the task pull request each run
// names (PullRequestOfRunIn): crit-b loses its hold. This fixture's MergeRunPullRequestRow returns
// nil in both rows, so that control cannot distinguish b merging from b not merging. Nor can
// merely using b's pull request hold check-a: MergeForwardHolds also checks the task's worker role.
func TestTheIdleHoldOfAMergeForwardReadsEachClaimsOwnTask(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	checkA, err := claim.AgentToken("legion", "LEGION-208", "check-a")
	if err != nil {
		t.Fatal(err)
	}
	critB, err := claim.AgentToken("legion", "LEGION-208", "crit-b")
	if err != nil {
		t.Fatal(err)
	}
	for _, merges := range []bool{false, true} {
		a, b := askedTaskPullRequests(t, tx, merges)
		a.MergeForward = nil
		first := storedReaderRun(t, tx, "LEGION-208", StepPlace{Task: "a", Kind: PlaceStep, Place: 2}, "checker", checkA, 1)
		second := storedReaderRun(t, tx, "LEGION-208", StepPlace{Task: "b", Kind: PlaceStep, Place: 2}, "critic", critB, 2)
		first.Branch, second.Branch = a.Branch, b.Branch
		first.PullRequest, second.PullRequest = &RunPullRequest{Repo: a.Repo, Number: a.Number}, &RunPullRequest{Repo: b.Repo, Number: b.Number}
		claims := []pods.IdleClaim{{Token: checkA, Role: "checker"}, {Token: critB, Role: "critic"}}
		records := taskRowsStore{phaseRowsStore: phaseRowsStore{runs: []Run{first, second}}, prs: []PullRequest{a, b}}
		if err := FillIdleClaimsAt(context.Background(), records, nil, twoTasksAtStep(), phase.Step, claims); err != nil {
			t.Fatalf("FillIdleClaims (b merges %t): %v", merges, err)
		}
		if claims[0].MergeForwardHeld || !claims[1].MergeForwardHeld {
			t.Errorf("b merges %t: check-a held %t and crit-b held %t, want only b's critic crit-b held by the ask on b's #45",
				merges, claims[0].MergeForwardHeld, claims[1].MergeForwardHeld)
		}

		landed := b
		landedAsk := *b.MergeForward
		landed.MergeForward = &landedAsk
		landed.HeadSHA, landed.MergeForward.Landed = "head-b2", "head-b2"
		claims = []pods.IdleClaim{{Token: checkA, Role: "checker"}, {Token: critB, Role: "critic"}}
		if err := FillIdleClaimsAt(context.Background(), taskRowsStore{phaseRowsStore: records.phaseRowsStore, prs: []PullRequest{a, landed}}, nil, twoTasksAtStep(), phase.Step, claims); err != nil {
			t.Fatalf("FillIdleClaims after the landing (b merges %t): %v", merges, err)
		}
		if claims[0].MergeForwardHeld || claims[1].MergeForwardHeld {
			t.Errorf("b merges %t: after the landing check-a held %t and crit-b held %t, want neither held",
				merges, claims[0].MergeForwardHeld, claims[1].MergeForwardHeld)
		}
	}
}

// The idle view reads whether the issue merged in merging off the own pull request of the merging
// task (Store.MergePullRequestRow), as the workflow's merge handler takes that pull request's merge
// as the task's, whatever an ended run of its merger names. The task's branch holds #41, onto a base
// other than the default; in "the merger's run ended on #41" the merger's run names #41 and ends,
// and in "before the first run" no run of the merge has started. #42 of the same branch then opens
// onto the default base and ranks first: while neither pull request has merged, the merger is still
// owed its merge (the control). Once #42 merges it is the task's merge in both rows, though the ended
// run names #41, still open; #41's later merge changes nothing of that. The fault it catches is the
// idle view reading the pull request the ended run names (Store.MergeRunPullRequestRow), which leaves
// the merger owed a merge the workflow already took.
func TestTheIdleMergeGateReadsTheMergingTasksOwnPullRequestAfterItsMergerRunEnded(t *testing.T) {
	t.Parallel()
	for _, ran := range []bool{false, true} {
		name := "before the first run"
		if ran {
			name = "the merger's run ended on #41"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
			issue := issueFixture(planIssue)
			issue.Phase = phase.Merging
			must(t, writeIssue(ctx, tx, records, issue))
			place := TaskPlace{Kind: PlaceMerge}
			putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
				ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
				[]PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
					BlockText: "Build the widget.", Merges: true, State: TaskRunning, Place: place}}, nil)
			task := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
			branch, err := records.AssignTaskBranch(ctx, tx, task)
			must(t, err)
			first := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Number: 41,
				Base: "feature/widget", HeadSHA: "head-41", State: PullRequestOpen, Failing: []string{}}
			must(t, records.PutPullRequest(ctx, tx, first))
			const token claim.Token = "legion-legion-legion-208-merger"
			if ran {
				start := runStart(place.StepPlace("a"), token, planGivenAt)
				start.Entry = RunEntry{Entry: 1}
				run, err := records.StartRun(ctx, tx, task, place, start)
				must(t, err)
				end(t, tx, run.Ref)
			}
			merged := func() bool {
				t.Helper()
				claims := []pods.IdleClaim{{Token: token, Role: claim.RoleMerger}}
				must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
				if ran && claims[0].RowEntry != 1 {
					t.Fatalf("the merger's idle view reads entry %d, want entry 1 of the ended run", claims[0].RowEntry)
				}
				return claims[0].MergedInMerging
			}
			second := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Number: 42, Base: issue.DefaultBranch,
				HeadSHA: "head-42", State: PullRequestOpen, Failing: []string{}}
			must(t, records.PutPullRequest(ctx, tx, second))
			if merged() {
				t.Fatal("the merger's idle view reads the issue merged in merging while neither #41 nor #42 has merged")
			}
			second.State, second.MergeSHA, second.MergedAt = PullRequestMerged, "merge-42", planGivenAt
			must(t, records.PutPullRequest(ctx, tx, second))
			ranked, err := records.MergePullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			if ranked == nil || ranked.Number != 42 || !MergedInMerging(ranked, phase.Merging) {
				t.Fatalf("the merging task's own pull request = %+v, want merged #42 onto the default base, the premise", ranked)
			}
			named, err := records.MergeRunPullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			if want := map[bool]int{false: 42, true: 41}[ran]; named == nil || named.Number != want {
				t.Fatalf("the pull request the merge's latest run names = %+v, want #%d (has an ended run: %t), the premise", named, want, ran)
			}
			if !merged() {
				t.Fatalf("the merger's idle view reads the issue still owed its merge after #42, the merging task's own, merged (has an ended run on #41: %t)", ran)
			}
			first.State, first.MergeSHA, first.MergedAt = PullRequestMerged, "merge-41", planGivenAt
			must(t, records.PutPullRequest(ctx, tx, first))
			if !merged() {
				t.Fatal("the merger's idle view reads the issue still owed its merge after #41 merged too")
			}
		})
	}
}
