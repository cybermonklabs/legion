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

// A merged pull request that ranks first on the merging task's branch does not finish its merge
// while the applicable run still names an open pull request. The merger's run names #41, onto a
// non-default base, then ends; #42 merges onto the default base and wins the branch ranking.
// FillIdleClaimsAt must leave the merger owed its turn, as workflow.StepFinished does, and read
// the merge as finished only once #41 itself merges. Before the task has any run, the same branch
// rows keep the pre-run lookup and #42 finishes merging.
func TestTheIdleMergeGateReadsThePullRequestItsEndedMergerRunNames(t *testing.T) {
	t.Parallel()
	for _, ran := range []bool{false, true} {
		name := "before the first run"
		if ran {
			name = "the ended run names the open pull request"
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
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch,
				Number: 42, Base: issue.DefaultBranch, HeadSHA: "head-42", MergeSHA: "merge-42",
				State: PullRequestMerged, MergedAt: planGivenAt, Failing: []string{}}))
			ranked, err := records.MergePullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			if ranked == nil || ranked.Number != 42 || !MergedInMerging(ranked, phase.Merging) {
				t.Fatalf("the ranked merge row = %+v, want merged #42 onto the default base, the premise", ranked)
			}
			own, err := records.MergeRunPullRequestRow(ctx, tx, issue.Key)
			must(t, err)
			want := 42
			if ran {
				want = 41
			}
			if own == nil || own.Number != want {
				t.Fatalf("the run-owned merge row = %+v, want #%d (has an ended run: %t)", own, want, ran)
			}
			claims := []pods.IdleClaim{{Token: token, Role: claim.RoleMerger}}
			must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
			if claims[0].MergedInMerging != !ran {
				t.Fatalf("the merger's idle view has MergedInMerging %t, want %t (has an ended run: %t)",
					claims[0].MergedInMerging, !ran, ran)
			}
			if ran && claims[0].RowEntry != 1 {
				t.Fatalf("the merger's idle view reads entry %d, want entry 1 of the ended run", claims[0].RowEntry)
			}
			first.State, first.MergeSHA, first.MergedAt = PullRequestMerged, "merge-41", planGivenAt
			must(t, records.PutPullRequest(ctx, tx, first))
			must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
			if !claims[0].MergedInMerging {
				t.Fatal("the merger is still owed merging after its own pull request merged")
			}
		})
	}
}

// A merger of one task that merges by itself is owed its merge while its own pull request is open,
// whatever another task that merges by itself holds. LEGION-208's plan holds tasks a and b, which
// need nothing, so each merges by itself. a stands at its merge, its merger's run open on a's #41;
// b stands at its retro, and a person merged b's #42 there, so b, the last unfinished task in id
// order, is the task the issue-wide merge row names. The merger's idle view reads not merged in
// merging until #41 itself merges.
//
// The fault it catches is the merger's merge judged on the issue-wide merge row (its control:
// FillIdleClaimsAt reading MergeRunPullRequestRow for every claim, under which b's merged #42
// marks a's merger as owing nothing while #41 is open).
func TestTheIdleMergeGateOfOneTaskReadsItsOwnPullRequestBesideAnotherThatMerges(t *testing.T) {
	t.Parallel()
	ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
	issue := issueFixture(planIssue)
	issue.Phase = phase.Merging
	must(t, writeIssue(ctx, tx, records, issue))
	merge, retro := TaskPlace{Kind: PlaceMerge}, TaskPlace{Kind: PlaceRetro}
	putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
		ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
		[]PlanTask{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", Merges: true,
				State: TaskRunning, Place: merge},
			{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Build the gadget.", Merges: true,
				State: TaskRunning, Place: retro},
		}, nil)
	a := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
	b := taskOf(t, tx, issue.Key, issue.Generation, "b").ID
	branchA, err := records.AssignTaskBranch(ctx, tx, a)
	must(t, err)
	branchB, err := records.AssignTaskBranch(ctx, tx, b)
	must(t, err)
	ofA := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branchA, Number: 41, Base: issue.DefaultBranch,
		HeadSHA: "head-41", State: PullRequestOpen, Failing: []string{}}
	must(t, records.PutPullRequest(ctx, tx, ofA))
	must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branchB, Number: 42,
		Base: issue.DefaultBranch, HeadSHA: "head-42", MergeSHA: "merge-42", State: PullRequestMerged, MergedAt: planGivenAt,
		Failing: []string{}}))
	const token claim.Token = "legion-legion-legion-208-merger"
	start := runStart(merge.StepPlace("a"), token, planGivenAt)
	start.Entry = RunEntry{Entry: 1}
	_, err = records.StartRun(ctx, tx, a, merge, start)
	must(t, err)

	claims := []pods.IdleClaim{{Token: token, Role: claim.RoleMerger}}
	must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
	if claims[0].MergedInMerging {
		t.Fatalf("a's merger reads merged in merging while a's #%d is open, want not: b's merged #42 is another task's merge", ofA.Number)
	}
	ofA.State, ofA.MergeSHA, ofA.MergedAt = PullRequestMerged, "merge-41", planGivenAt
	must(t, records.PutPullRequest(ctx, tx, ofA))
	must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Merging, claims))
	if !claims[0].MergedInMerging {
		t.Fatalf("a's merger reads not merged in merging once a's #%d merged, want merged", ofA.Number)
	}
}

// A merger reads its merge finished at the phase its open run works, whatever phase the issue's
// tasks derive. LEGION-208's plan holds task a, at its merge with its merger's run open on a's
// #41, and task b, implementing at its step 1, so the issue stands in implementing. a's #41 then
// merges into another issue's branch, which moves nothing, so a stays at its merge with nothing
// left to merge: the merger's idle view reads merged in merging, so an overdue reminder holds no
// pod for it.
//
// The fault it catches is the merged state read at the issue's phase (its control:
// FillIdleClaimsAt passing the issue's phase to MergedInMerging for a claim whose run is open,
// under which a's merged #41 reads not merged beside b's implementing).
func TestTheIdleMergeGateReadsTheMergersOwnPhaseWhileAnotherTaskImplements(t *testing.T) {
	t.Parallel()
	ctx, tx, records := t.Context(), runFixtureTx(t), NewStore()
	issue := issueFixture(planIssue)
	issue.Phase = phase.Implementing
	must(t, writeIssue(ctx, tx, records, issue))
	merge := TaskPlace{Kind: PlaceMerge}
	putPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1,
		ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt},
		[]PlanTask{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", Merges: true,
				State: TaskRunning, Place: merge},
			{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Build the gadget.", Merges: true,
				State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
		}, nil)
	a := taskOf(t, tx, issue.Key, issue.Generation, "a").ID
	branch, err := records.AssignTaskBranch(ctx, tx, a)
	must(t, err)
	ofA := PullRequest{Issue: issue.Key, Repo: issue.Repo, Branch: branch, Number: 41, Base: "legion/LEGION-999",
		HeadSHA: "head-41", State: PullRequestOpen, Failing: []string{}}
	must(t, records.PutPullRequest(ctx, tx, ofA))
	const token claim.Token = "legion-legion-legion-208-merger"
	start := runStart(merge.StepPlace("a"), token, planGivenAt)
	start.Entry = RunEntry{Entry: 1}
	_, err = records.StartRun(ctx, tx, a, merge, start)
	must(t, err)

	claims := []pods.IdleClaim{{Token: token, Role: claim.RoleMerger}}
	must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Implementing, claims))
	if claims[0].WorkTask != "a" || claims[0].WorkPhase != phase.Merging {
		t.Fatalf("premise: the merger's claim reads %+v, want the work of a's merge", claims[0])
	}
	if claims[0].MergedInMerging {
		t.Fatalf("a's merger reads merged in merging while a's #%d is open, want not", ofA.Number)
	}
	ofA.State, ofA.MergeSHA, ofA.MergedAt, ofA.MergedIntoIssueBase = PullRequestMerged, "merge-41", planGivenAt, true
	must(t, records.PutPullRequest(ctx, tx, ofA))
	must(t, FillIdleClaimsAt(ctx, records, tx, issue, phase.Implementing, claims))
	if !claims[0].MergedInMerging {
		t.Fatalf("a's merger reads not merged in merging once a's #%d merged into another issue's branch, want merged: its run works a's merge, whatever b implements",
			ofA.Number)
	}
}
