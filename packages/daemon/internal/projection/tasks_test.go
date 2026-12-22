package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// workflowCoreJudge is the workflow core's judge of the review rounds records holds, as the daemon
// hands it to the state (workflow.Engine.RoundsWaitOnMergeState, over the core a test's engine
// builds, workflowtest.Core).
func workflowCoreJudge(records record.Store) RoundJudge {
	return workflow.New(records, workflow.Config{Project: "LEGION"}, nil, workflowtest.Core)
}

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestTheStateServesEachTaskOfAnIssue(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-208", "acme/widgets"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	branches := map[string]string{}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := record.Issue{
			Key: key, Tree: key, Project: "LEGION", Title: "Serve each task", Generation: 1,
			Status: "in_progress", Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
		}
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-208", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect", GivenAt: now}
		tasks := []record.PlanTask{
			{Task: "a", State: record.TaskDone, Place: stepAt(2), Counts: record.ReturnCounts{Pass: 1}},
			{Task: "b", State: record.TaskRunning, Place: stepAt(2), Counts: record.ReturnCounts{Pass: 3}},
			{Task: "c", State: record.TaskWaiting, Needs: []string{"a", "b"}},
			{Task: "d", State: record.TaskRunning, Place: stepAt(1)},
			{Task: "h", State: record.TaskRunning, Place: stepAt(1)},
			{Task: "m", State: record.TaskRunning, Place: stepAt(1), Needs: []string{"c", "d", "h", "x", "y"}, Merges: true},
			{Task: "x", State: record.TaskRunning, Place: stepAt(1)},
			{Task: "y", State: record.TaskRunning, Place: stepAt(1)},
		}
		var steps []record.PlanStep
		for i := range tasks {
			r := &tasks[i]
			r.Issue, r.Generation, r.PlanVersion, r.BlockText = key, 1, 1, "Do "+r.Task+"."
			agent := claim.Agent("implementer-" + r.Task)
			agentKey := ""
			if r.Task == "x" || r.Task == "y" {
				agent, agentKey = "k", "k"
			}
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: r.Task, Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: agentKey, Agent: agent},
				record.PlanStep{Issue: key, Generation: 1, Task: r.Task, Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: claim.Agent("reviewer-" + r.Task)})
		}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version, tasks, steps))
		for _, id := range []string{"b", "d", "h", "m", "x", "y"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, id))
			mustTaskWrite(t, err)
			if want := "legion/" + key + "." + id; branch != want {
				t.Fatalf("task %s assigned %q, want %q", id, branch, want)
			}
			branches[id] = branch
		}
		mustTaskWrite(t, records.HoldTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "h"), record.HoldEscalated))
		mustTaskWrite(t, records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "m"), "its owner stopped it"))
		_, err := records.WaitForJoin(ctx, tx, key, 1, "d", now)
		mustTaskWrite(t, err)
		mustTaskWrite(t, records.SetStepWait(ctx, tx, key, 1, "x", record.StepWaitAgent, &now))
		reviewed := openTaskPullRequest(key, branches["b"], "main", 42, "hb", record.MergeStateBlocked)
		reviewed.Approval = &record.Approval{Yes: true, Head: reviewed.HeadSHA}
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, reviewed))
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branches["m"], "main", 40, "hm", record.MergeStateClean)))
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer-b",
			StepTask: "b", StepPlace: 2, Entry: 1, HandoffCommit: "hb", Verdict: "pass", CompletedAt: now,
			Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: "hb", Entry: 1}}))
		// The newer reviewing step's decision belongs to m, not to b's pull request.
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer-m",
			Decision: &record.ReviewDecision{State: "changes_requested", Body: "fix it", Head: "hm"}, StepTask: "m", StepPlace: 2, Entry: 2}))
		for i, task := range []string{"b", "m"} {
			run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), stepAt(2), record.RunStart{
				Claim: claim.Token("legion-legion-legion-208-reviewer-" + task), StartedAt: now,
				Entry: record.RunEntry{Entry: int64(i + 1)},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task, Step: 2, Kind: record.PlaceStep, Role: "reviewer",
						Agent: "legion-legion-legion-208-reviewer-" + task, Generation: 1, StartedAt: &now}
				},
			})
			mustTaskWrite(t, err)
			if task == "m" {
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				mustTaskWrite(t, err)
			}
		}
		_, err = recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour), Rounds: workflowCoreJudge(records)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	merge := &api.PullRequestView{Repo: repo, Number: 40, Head: "hm", State: "open", MergeState: "clean", ReviewDecision: "changes_requested"}
	none := []string{}
	want := []api.TaskView{
		{ID: "a", State: "done", Needs: none, Kind: "step", Phase: "done", Branch: "legion/LEGION-208", Position: 2,
			Counts: api.TaskCountsView{Pass: 1}},
		{ID: "b", State: "running", Needs: none, Kind: "step", Phase: "reviewing", Branch: branches["b"], Position: 2, Role: "reviewer", Agent: "reviewer-b",
			Claim: "legion-legion-legion-208-reviewer-b", PhaseEntry: 1, PhaseEntryRole: claim.RoleReviewer,
			PullRequest: &api.PullRequestView{Repo: repo, Number: 42, Head: "hb", State: "open", MergeState: "blocked", ReviewDecision: "approved"},
			MergeWait:   &api.MergeWaitView{WaitsOn: "hb", MergeState: "blocked"}, Counts: api.TaskCountsView{Pass: 3}},
		{ID: "c", State: "waiting", Needs: []string{"a", "b"}},
		{ID: "d", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["d"], Position: 1,
			Role: "implementer", Agent: "implementer-d", Claim: "legion-legion-legion-208-implementer-d", Wait: "join"},
		{ID: "h", State: "held", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["h"], Position: 1,
			Role: "implementer", Agent: "implementer-h", Claim: "legion-legion-legion-208-implementer-h", HoldReason: "escalated"},
		{ID: "m", State: "stopped", Needs: []string{"c", "d", "h", "x", "y"}, Kind: "step", Phase: "implementing", Branch: branches["m"], Position: 1,
			Role: "implementer", Agent: "implementer-m", Claim: "legion-legion-legion-208-implementer-m", StoppedReason: "its owner stopped it", PullRequest: merge},
		{ID: "x", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["x"], Position: 1,
			Role: "implementer", Agent: "k", Claim: "legion-legion-legion-208-k", Wait: "agent", WaitsFor: &api.AgentStepView{Agent: "k", Task: "y", Position: 1}},
		{ID: "y", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["y"], Position: 1, Role: "implementer", Agent: "k",
			Claim: "legion-legion-legion-208-k", PhaseEntryRole: claim.RoleImplementer},
	}
	view := state.Issues[key]
	if !reflect.DeepEqual(view.Tasks, want) {
		gotJSON, _ := json.Marshal(view.Tasks)
		wantJSON, _ := json.Marshal(want)
		t.Fatalf("%s serves tasks\n%s\nwant\n%s", key, gotJSON, wantJSON)
	}
	if !reflect.DeepEqual(view.PullRequest, merge) || view.MergeWait != nil {
		t.Fatalf("%s serves pull request %+v and merge wait %+v, want %+v and no wait", key, view.PullRequest, view.MergeWait, merge)
	}
}

// A passed task whose rejoin the verifying of the merging task holds is served with that reason:
// its wait is the verifying and waitsFor names the merging task m, so a read of the state shows what
// holds it. The fault it catches is a view that serves a passed task's wait as none.
func TestTheStateNamesTheVerifyingAPassedTaskWaitsFor(t *testing.T) {
	t.Parallel()
	const key, repo = "LEGION-209", "acme/widgets"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Wait for the verifying", Generation: 1,
			Status: "in_progress", Repo: repo, DefaultBranch: "main", GitHubRepo: repo}
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-209-architect", GivenAt: now}
		tasks := []record.PlanTask{
			{Task: "m", State: record.TaskDone, Place: stepAt(1), Needs: []string{"t"}, Merges: true},
			{Task: "t", State: record.TaskPassed, Place: stepAt(1), Needs: []string{"x"}},
			{Task: "x", State: record.TaskDone, Place: stepAt(1)},
		}
		var steps []record.PlanStep
		for i := range tasks {
			r := &tasks[i]
			r.Issue, r.Generation, r.PlanVersion, r.BlockText = key, 1, 1, "Do "+r.Task+"."
			role, stepType := "implementer", plan.TypeImplementation
			if r.Task == "t" {
				role, stepType = "reviewer", plan.TypeReview
			}
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: r.Task, Position: 1, Role: role, Type: stepType,
				Agent: claim.Agent(role + "-" + r.Task)})
		}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version, tasks, steps))
		mustTaskWrite(t, records.SetStepWait(ctx, tx, key, 1, "t", record.StepWait("verifying"), &now))
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, view := range state.Issues[key].Tasks {
		if view.ID != "t" {
			continue
		}
		if view.State != "passed" || view.Wait != "verifying" || view.WaitsFor == nil || *view.WaitsFor != (api.AgentStepView{Task: "m"}) {
			gotJSON, _ := json.Marshal(view)
			t.Fatalf("t serves %s, want passed, waiting for the verifying of m", gotJSON)
		}
		return
	}
	t.Fatalf("%s serves no task t: %+v", key, state.Issues[key].Tasks)
}

// Each task names the claim that works its current step (api.TaskView.Claim). Key q's agent,
// builder, first works task d's implementer step, so its tester steps of tasks e, f and g are of
// another role and start on the tester's own claim (record.PlaceAgents). e's run is open on that
// claim; f is held with no run open, and names the claim its start takes; g's run is open on the
// claim of builder's own name, as a release before started such a step, and names that claim.
//
// The fault it catches is the plan's name served as the claim (e and f would name builder's), the
// claim a start takes read over an open run (g would name the tester's), or a claim read from open
// runs alone (f would name none).
func TestEachTaskNamesTheClaimThatWorksItsStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-214"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	token := func(agent claim.Agent) claim.Token {
		token, err := claim.AgentToken("legion", key, agent)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-214", Source: record.PlanSourceOwner,
			GivenBy: realToken(key, claim.RoleArchitect), GivenAt: now}
		var tasks []record.PlanTask
		var steps []record.PlanStep
		for _, id := range []string{"d", "e", "f", "g"} {
			tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".",
				State: record.TaskRunning, Place: stepAt(1)})
			role, typ := "tester", plan.TypeTesting
			if id == "d" {
				role, typ = "implementer", plan.TypeImplementation
			}
			steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: id, Position: 1, Role: role, Type: typ, AgentKey: "q", Agent: "builder"})
		}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version, tasks, steps))
		mustTaskWrite(t, records.HoldTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "f"), record.HoldEscalated))
		for task, agent := range map[string]claim.Agent{"d": "builder", "e": "tester", "g": "builder"} {
			startStepRun(t, tx, records, key, 1, task, 1, token(agent), 1, now)
		}
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type names struct{ agent, claim string }
	got := map[string]names{}
	for _, task := range state.Issues[key].Tasks {
		got[task.ID] = names{task.Agent, string(task.Claim)}
	}
	want := map[string]names{
		"d": {"builder", "legion-legion-legion-214-builder"},
		"e": {"builder", "legion-legion-legion-214-tester"},
		"f": {"builder", "legion-legion-legion-214-tester"},
		"g": {"builder", "legion-legion-legion-214-builder"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s's tasks name the agents and claims %v, want %v", key, got, want)
	}
}

func mustTaskWrite(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// stepAt is the place of a task's step at position, from 1 (record.PlaceStep).
func stepAt(position int) record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: position}
}

// taskIssue is the record of the issue key of the project LEGION at generation, in tree, on
// acme/widgets.
func taskIssue(key, tree string, generation uint64) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: "Serve the task's own facts", Generation: generation,
		Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

// putTaskPlan writes version 1 of the plan of issue at its generation, given by its architect at
// at: tasks, each with the steps of line, the role of each step in order.
func putTaskPlan(t *testing.T, tx pgx.Tx, records record.Store, issue record.Issue, at time.Time, line []claim.Role, tasks ...record.PlanTask) {
	t.Helper()
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "artifact-plan-" + issue.Key,
		Source: record.PlanSourceOwner, GivenBy: realToken(issue.Key, claim.RoleArchitect), GivenAt: at}
	var steps []record.PlanStep
	for i := range tasks {
		task := &tasks[i]
		task.Issue, task.Generation, task.PlanVersion, task.BlockText = issue.Key, issue.Generation, 1, "Do "+task.Task+"."
		for place, role := range line {
			steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.Task, Position: place + 1,
				Role: string(role), Type: stepType(role)})
		}
	}
	mustTaskWrite(t, records.PutPlan(t.Context(), tx, version, tasks, steps))
}

// startStepRun starts the run of step position of task of the plan of key at generation under
// token, raising entry on it as a phase worker's start raises its entry (record.RunEntry,
// workflow's enter), and answers the run as the store wrote it (record.Store.StartRun).
func startStepRun(t *testing.T, tx pgx.Tx, records record.Store, key string, generation uint64, task string, position int,
	token claim.Token, entry int64, at time.Time,
) record.Run {
	t.Helper()
	place := stepAt(position)
	run, err := records.StartRun(t.Context(), tx, storedTaskID(t, tx, records, key, generation, task), place, record.RunStart{
		Claim: token, StartedAt: at, Entry: record.RunEntry{Entry: entry},
		Record: func(record.StepRef) record.StepRecord {
			return record.StepRecord{Task: task, Step: position, Kind: place.Kind, Agent: string(token), Generation: generation, StartedAt: &at}
		},
	})
	mustTaskWrite(t, err)
	return run
}

// noForget is the forget a clear of a generation is handed (record.KeptForget) for issues that keep
// no decision and queue no changes request: it has nothing to delete.
func noForget(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error {
	return nil
}

// openTaskPullRequest is the open pull request number of key from branch onto base at head, whose
// merge state GitHub answered state.
func openTaskPullRequest(key, branch, base string, number int, head string, state record.MergeState) record.PullRequest {
	return record.PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: branch, Base: base, HeadSHA: head,
		State: record.PullRequestOpen, MergeState: state, Generation: 1}
}

// seedRunOwnedAndRanked writes, for task of key at generation 1, which stands at its reviewer's
// step 2, the premise of record's TestTheProjectionReadsTheTaskPullRequestItsEndedRunNames: #41,
// onto a base of its own, is the one pull request of the task's branch when the reviewer's run of
// that step starts, so that run names it (record.Run.PullRequest); the run ends; then #42 opens
// from the branch onto the default branch, which the ranking of the task's own pull request
// prefers (record.Store.PullRequestOfTask), so the record ranks it as the merge where the task
// merges. The reviewer completed entry 1 with an approval of head. runOwned and ranked are the
// merge states GitHub answered for #41 and #42.
func seedRunOwnedAndRanked(t *testing.T, tx pgx.Tx, records record.Store, key, task, head string, runOwned, ranked record.MergeState, at time.Time) {
	t.Helper()
	ctx := t.Context()
	branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
	mustTaskWrite(t, err)
	reviewer := realToken(key, claim.RoleReviewer)
	reviewed := openTaskPullRequest(key, branch, "feature/widget", 41, head, runOwned)
	reviewed.Approval = &record.Approval{Yes: true, Head: head}
	mustTaskWrite(t, records.PutPullRequest(ctx, tx, reviewed))
	run := startStepRun(t, tx, records, key, 1, task, 2, reviewer, 1, at)
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	mustTaskWrite(t, err)
	mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branch, "main", 42, head, ranked)))
	mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer,
		StepTask: task, StepPlace: 2, Entry: 1, HandoffCommit: head, Verdict: "pass", CompletedAt: at,
		Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: head, Entry: 1}}))
}

// requireRankedAndRunOwned fails t unless the store's read for the state ranks #42 as key's merge,
// task's own, and serves #41 as task's own pull request (record.Store.ProjectionPullRequests): the
// premise that the two part.
func requireRankedAndRunOwned(t *testing.T, tx pgx.Tx, records record.Store, key, task string) {
	t.Helper()
	projected, err := records.ProjectionPullRequests(t.Context(), tx, []string{key})
	mustTaskWrite(t, err)
	merge, own := projected[key].Merge, projected[key].Tasks[task]
	if merge == nil || merge.Number != 42 || merge.Task != task || own == nil || own.Number != 41 {
		t.Fatalf("%s's merge = %+v and task %s's own pull request = %+v, want #42 ranked for task %s and #41, which its run names: the premise of the case",
			key, merge, task, own, task)
	}
}

// An issue whose plan holds one task serves that task's merge wait (api.Issue.MergeWait): the wait
// its task's view reads where the task stands, on the pull request the task's run names (taskView),
// and none where that view holds none. The task's own pull request and the issue's merge part here
// as record's TestTheProjectionReadsTheTaskPullRequestItsEndedRunNames parts them
// (seedRunOwnedAndRanked): task a's own is #41, and the issue's merge, and the newest open pull
// request of its set, is #42. The completion approved only #41, even though both carry the same
// head. The first case's #41 is clean and serves no wait; the second case's #41 is blocked and
// serves its wait even though #42 is clean.
func TestAnIssueOfOneTaskServesItsTasksMergeWait(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key              string
		runOwned, ranked record.MergeState
		want             *api.MergeWaitView
	}{
		{"LEGION-401", record.MergeStateClean, record.MergeStateBlocked, nil},
		{"LEGION-402", record.MergeStateBlocked, record.MergeStateClean, &api.MergeWaitView{WaitsOn: "h1", MergeState: "blocked"}},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			// Each case owns its database because pull requests are keyed by repository and number.
			st := testpg.CloneStore(t, "legion_projection_test")
			records := record.NewStore()
			now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
			if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
				issue := taskIssue(tc.key, tc.key, 1)
				mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
				putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleReviewer},
					record.PlanTask{Task: "a", Merges: true, State: record.TaskRunning, Place: stepAt(2)})
				seedRunOwnedAndRanked(t, tx, records, tc.key, "a", "h1", tc.runOwned, tc.ranked, now)
				if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Reviewing); err != nil {
					return err
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}

			var state api.State
			if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
				requireRankedAndRunOwned(t, tx, records, tc.key, "a")
				var err error
				state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour), Rounds: workflowCoreJudge(records)})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			view := state.Issues[tc.key]
			if len(view.Tasks) != 1 || !reflect.DeepEqual(view.Tasks[0].MergeWait, tc.want) {
				t.Fatalf("%s serves tasks %+v, want task a alone, waiting on %+v", tc.key, view.Tasks, tc.want)
			}
			if !reflect.DeepEqual(view.MergeWait, tc.want) {
				t.Errorf("%s serves the merge wait %+v, want its one task's, %+v", tc.key, view.MergeWait, tc.want)
			}
		})
	}
}

// An issue whose plan holds several tasks serves the merge wait of its merging task, the one task
// no task needs (record.StoredPlan.MergingTask), found by its id. The issue's task m merges and
// stands at its reviewer's step once task a's work is done. Its own pull request and the issue's
// merge part (seedRunOwnedAndRanked): m's reviewer's run named #41, which is blocked under the
// approval of its head, and the record ranks #42, which is clean, as the merge. The issue serves
// m's wait on #41.
//
// The fault it catches is the merging task found by the number of its own pull request, compared
// with the issue's ranked merge: #41 is not #42, so the issue would serve no wait.
func TestAnIssueOfSeveralTasksServesItsMergingTasksMergeWait(t *testing.T) {
	t.Parallel()
	const key = "LEGION-403"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleReviewer},
			record.PlanTask{Task: "a", State: record.TaskDone, Place: stepAt(2)},
			record.PlanTask{Task: "m", Needs: []string{"a"}, Merges: true, State: record.TaskRunning, Place: stepAt(2)})
		seedRunOwnedAndRanked(t, tx, records, key, "m", "hm", record.MergeStateBlocked, record.MergeStateClean, now)
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Reviewing)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		requireRankedAndRunOwned(t, tx, records, key, "m")
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour), Rounds: workflowCoreJudge(records)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	want := &api.MergeWaitView{WaitsOn: "hm", MergeState: "blocked"}
	view := state.Issues[key]
	if len(view.Tasks) != 2 || view.Tasks[1].ID != "m" || !reflect.DeepEqual(view.Tasks[1].MergeWait, want) {
		t.Fatalf("%s serves tasks %+v, want a and then m, m waiting on %+v", key, view.Tasks, want)
	}
	if !reflect.DeepEqual(view.MergeWait, want) {
		t.Errorf("%s serves the merge wait %+v, want its merging task m's, %+v", key, view.MergeWait, want)
	}
}

// shownCounts is what the implementer's view of an issue counts (api.PhaseView's Pass and
// BackwardMoves), as a row or a task holds those counts.
type shownCounts struct {
	pass  int
	moves map[string]int
}

func rowCounts(row record.PhaseRow) shownCounts {
	return shownCounts{pass: row.Pass, moves: row.BackwardMoves}
}

func taskCounts(counts record.ReturnCounts) shownCounts {
	return shownCounts{pass: counts.Pass, moves: counts.BackwardMoves}
}

// implementerRead is what one read of the store holds of the implementer of an issue: what the
// state's view of it counts (Project, with the implementer's claim live), the implementer's
// phases rows, its runs whose starts raised an entry (record.Store.EntryRuns), and the counts the
// plan in force keeps on one task (record.Store.ReturnCounts).
type implementerRead struct {
	shown shownCounts
	rows  []record.PhaseRow
	runs  []record.Run
	task  record.ReturnCounts
}

// readImplementer reads, in one transaction of st, what implementerRead holds of key's
// implementer, the counts being those of task of key's plan at generation, and the state projected
// at now.
func readImplementer(t *testing.T, st *store.Store, records record.Store, key string, generation uint64, task string, now time.Time) implementerRead {
	t.Helper()
	ctx := t.Context()
	implementer := realToken(key, claim.RoleImplementer)
	var read implementerRead
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Role == claim.RoleImplementer {
				read.rows = append(read.rows, row)
			}
		}
		runs, err := records.EntryRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Role == claim.RoleImplementer {
				read.runs = append(read.runs, run)
			}
		}
		if read.task, err = records.ReturnCounts(ctx, tx, key, generation, task); err != nil {
			return err
		}
		state, err := Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now, Claims: []supervise.Claim{
			{Token: implementer, Issue: key, Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_" + key},
		}})
		if err != nil {
			return err
		}
		worker, shown := state.Issues[key].Workers[claim.RoleImplementer]
		if !shown {
			return fmt.Errorf("%s's view shows no implementer, want the claim of its row now", key)
		}
		read.shown = shownCounts{pass: worker.Pass, moves: worker.BackwardMoves}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return read
}

// A tree's new generation folds the rows of each role of each member into one row of no step and
// resets their counts (record.Store.ClearTreeGeneration), and a member keeps its generation, its
// plan with each task's counts, and the runs that raised its entries. Until the implementer's next
// entry moves that row to its step, the run of task a, which raised the implementer's highest
// entry, chooses the folded row as the role's row now (record.RoleRowNowRun, record.StepRowOf), so
// the implementer's view of the child counts task a, one task of a plan of two.
//
// The fault it catches is a row of no step counted with no task the row-now selection proves: the
// view would serve the counts the fold left on the row.
func TestAFoldedRowCountsTheTaskOfTheRunThatChoseIt(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-310", "LEGION-311"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	implementer := realToken(child, claim.RoleImplementer)
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, taskIssue(root, root, 1)))
		member := taskIssue(child, root, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, member))
		putTaskPlan(t, tx, records, member, now, []claim.Role{claim.RoleImplementer, claim.RoleTester},
			record.PlanTask{Task: "a", State: record.TaskRunning, Place: stepAt(1),
				Counts: record.ReturnCounts{Pass: 4, BackwardMoves: map[string]int{"testing-implementing": 2}}},
			record.PlanTask{Task: "b", Needs: []string{"a"}, Merges: true, State: record.TaskWaiting,
				Counts: record.ReturnCounts{Pass: 9}})
		startStepRun(t, tx, records, child, 1, "a", 1, implementer, 2, now)
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: child, Role: claim.RoleImplementer, Claim: implementer,
			StepTask: "a", StepPlace: 1, HandoffRecord: "implement-a", HandoffVersion: 1}))
		if _, err := recordtest.SeedAt(ctx, tx, records, member, phase.Implementing); err != nil {
			return err
		}
		_, err := records.ClearTreeGeneration(ctx, tx, root, 1, noForget)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	read := readImplementer(t, st, records, child, 1, "a", now.Add(time.Hour))
	if len(read.rows) != 1 || read.rows[0].StepTask != "" || read.rows[0].StepPlace != 0 || len(read.runs) != 1 ||
		read.runs[0].Ref.Task().String() != "a" || read.runs[0].Ref.Generation() != 1 || read.runs[0].Entry.Entry < read.rows[0].Entry {
		t.Fatalf("%s's implementer rows %+v and entry runs %+v, want the one row of no step the fold left and the run of task a at generation 1 at an entry no lower than its: the premise of the case",
			child, read.rows, read.runs)
	}
	want, folded := taskCounts(read.task), rowCounts(read.rows[0])
	if reflect.DeepEqual(want, folded) {
		t.Fatalf("task a counts %+v, as the folded row does: the case tells the two apart by nothing", want)
	}
	if !reflect.DeepEqual(read.shown, want) {
		t.Errorf("the implementer's view of %s counts %+v, want task a's %+v, the task of the run that chose its folded row, not the row's own %+v",
			child, read.shown, want, folded)
	}
}

// A row of no step that holds an entry a release before this one raised on it (record.PhaseRowsEntry)
// above every entry its role's runs raised is the role's row now by that entry, and no run chose it
// (record.RoleRowNowRun). The issue's implementer row of no step holds entry 3 and the counts that
// release kept there, and the implementer's run of task a, the one task of its plan, raised entry
// 2: the view keeps the row's own counts.
//
// The fault it catches is the task read off the role's highest run whatever chose the row
// (record.RoleEntryRun taken alone), or off the plan's one task: either would serve task a's counts.
func TestARowAHigherEntryChoseKeepsItsOwnCounts(t *testing.T) {
	t.Parallel()
	const key = "LEGION-320"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	implementer := realToken(key, claim.RoleImplementer)
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleTester},
			record.PlanTask{Task: "a", Merges: true, State: record.TaskRunning, Place: stepAt(1),
				Counts: record.ReturnCounts{Pass: 6, BackwardMoves: map[string]int{"testing-implementing": 3}}})
		startStepRun(t, tx, records, key, 1, "a", 1, implementer, 2, now)
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implementer,
			Pass: 2, BackwardMoves: map[string]int{"reviewing-implementing": 1}}))
		// The entry a release before this one raised on a worker's row, which no write of this
		// release makes (record.Store.PutPhase).
		if _, err := tx.Exec(ctx, `update phases set entry = 3 where issue = $1 and role = $2`, key, string(claim.RoleImplementer)); err != nil {
			return err
		}
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	read := readImplementer(t, st, records, key, 1, "a", now.Add(time.Hour))
	if len(read.rows) != 1 || read.rows[0].StepTask != "" || read.rows[0].StepPlace != 0 || len(read.runs) != 1 ||
		read.runs[0].Ref.Task().String() != "a" || read.runs[0].Ref.Generation() != 1 || read.runs[0].Entry.Entry >= read.rows[0].Entry {
		t.Fatalf("%s's implementer rows %+v and entry runs %+v, want one row of no step and the run of task a at generation 1 at an entry below the row's: the premise of the case",
			key, read.rows, read.runs)
	}
	want, task := rowCounts(read.rows[0]), taskCounts(read.task)
	if reflect.DeepEqual(want, task) {
		t.Fatalf("the row counts %+v, as task a does: the case tells the two apart by nothing", want)
	}
	if !reflect.DeepEqual(read.shown, want) {
		t.Errorf("the implementer's view of %s counts %+v, want its row's own %+v, which a higher entry than any run's chose, not task a's %+v",
			key, read.shown, want, task)
	}
}

// A run of an earlier generation is a run of that generation's task, whatever id it shares with a
// task of the plan in force. The issue's implementer ran task a at generation 1, raising entry 2;
// the issue's next generation folded the implementer's rows into one of no step
// (record.Store.ClearGeneration) and was given a plan whose one task is named a again, which has
// not started. The run of generation 1 still chooses the folded row (record.RoleRowNowRun), and the
// view keeps the row's own counts.
//
// The fault it catches is a run matched to the plan in force by its task's id alone, or the plan's
// one task read into a row of no step: either would serve generation 2's task a's counts.
func TestARunOfAnEarlierGenerationCountsNoTaskOfThePlanInForce(t *testing.T) {
	t.Parallel()
	const key = "LEGION-330"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	implementer := realToken(key, claim.RoleImplementer)
	line := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		first := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, first))
		putTaskPlan(t, tx, records, first, now, line, record.PlanTask{Task: "a", Merges: true, State: record.TaskRunning, Place: stepAt(1)})
		run := startStepRun(t, tx, records, key, 1, "a", 1, implementer, 2, now)
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: implementer,
			StepTask: "a", StepPlace: 1, HandoffRecord: "implement-a", HandoffVersion: 1}))
		_, _, err := records.EndRun(ctx, tx, run.Ref, "")
		mustTaskWrite(t, err)
		if _, err := records.ClearGeneration(ctx, tx, first, noForget); err != nil {
			return err
		}
		second := taskIssue(key, key, 2)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, second))
		putTaskPlan(t, tx, records, second, now.Add(time.Minute), line, record.PlanTask{Task: "a", Merges: true, State: record.TaskWaiting,
			Counts: record.ReturnCounts{Pass: 7, BackwardMoves: map[string]int{"testing-implementing": 4}}})
		_, err = recordtest.SeedAt(ctx, tx, records, second, phase.Admitted)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	read := readImplementer(t, st, records, key, 2, "a", now.Add(time.Hour))
	if len(read.rows) != 1 || read.rows[0].StepTask != "" || read.rows[0].StepPlace != 0 || len(read.runs) != 1 ||
		read.runs[0].Ref.Task().String() != "a" || read.runs[0].Ref.Generation() != 1 || read.runs[0].Entry.Entry < read.rows[0].Entry {
		t.Fatalf("%s's implementer rows %+v and entry runs %+v, want the one row of no step the fold left and the run of task a at generation 1 at an entry no lower than its: the premise of the case",
			key, read.rows, read.runs)
	}
	want, current := rowCounts(read.rows[0]), taskCounts(read.task)
	if reflect.DeepEqual(want, current) {
		t.Fatalf("the row counts %+v, as generation 2's task a does: the case tells the two apart by nothing", want)
	}
	if !reflect.DeepEqual(read.shown, want) {
		t.Errorf("the implementer's view of %s counts %+v, want its row's own %+v, which a run of generation 1 chose, not generation 2's task a's %+v",
			key, read.shown, want, current)
	}
}

// countedStates is the workflow core's runner with each load of an issue's state counted
// (workflowcore.EventsRunner.StateIn), by issue.
type countedStates struct {
	workflowcore.EventsRunner
	loads map[string]int
}

func (c countedStates) StateIn(ctx context.Context, tx pgx.Tx, subject string, e composed.WorkflowEvent) (composed.WorkflowState, error) {
	c.loads[subject]++
	return c.EventsRunner.StateIn(ctx, tx, subject, e)
}

// The state judges every review round of an issue on one load of the issue's state as the workflow
// core holds it. LEGION-404's tasks b and c each stand at their reviewer's step, each approved at
// the head of its own pull request, which GitHub holds blocked with nothing of its mergeability
// read: both rounds wait on GitHub, and both task views serve the wait. The state loads the issue's
// core state once for the two, not once for each task: the load reads every task of the plan, so a
// load per task costs the state build reads in the square of the tasks.
func TestTheStateJudgesAnIssuesRoundsOnOneLoadOfItsState(t *testing.T) {
	t.Parallel()
	const key = "LEGION-404"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	heads := map[string]string{"b": "hb", "c": "hc"}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleReviewer},
			record.PlanTask{Task: "b", State: record.TaskRunning, Place: stepAt(2)},
			record.PlanTask{Task: "c", State: record.TaskRunning, Place: stepAt(2)},
			record.PlanTask{Task: "m", State: record.TaskWaiting, Needs: []string{"b", "c"}, Merges: true})
		for i, task := range []string{"b", "c"} {
			branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
			mustTaskWrite(t, err)
			reviewed := openTaskPullRequest(key, branch, "main", 42+i, heads[task], record.MergeStateBlocked)
			reviewed.Approval = &record.Approval{Yes: true, Head: reviewed.HeadSHA}
			mustTaskWrite(t, records.PutPullRequest(ctx, tx, reviewed))
			token := claim.Token("legion-legion-legion-404-reviewer-" + task)
			entry := int64(i + 1)
			mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: token,
				StepTask: task, StepPlace: 2, Entry: entry, HandoffCommit: heads[task], Verdict: "pass", CompletedAt: now,
				Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: heads[task], Entry: entry}}))
			startStepRun(t, tx, records, key, 1, task, 2, token, entry, now)
		}
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Implementing)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	loads := map[string]int{}
	door := func(held record.Store, e *workflow.Engine) workflow.CoreEvents {
		adapter := workflowcore.New(held, e)
		return workflowcore.NewEvents(countedStates{EventsRunner: workflowcore.Runner(nil, adapter).WithClock(e), loads: loads}, adapter)
	}
	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour),
			Rounds: workflow.New(records, workflow.Config{Project: "LEGION"}, nil, door)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, view := range state.Issues[key].Tasks {
		if head, reviewing := heads[view.ID]; reviewing && (view.MergeWait == nil || view.MergeWait.WaitsOn != head) {
			t.Errorf("task %s serves the wait %+v, want one on %s: its round waits on GitHub, the premise of the case", view.ID, view.MergeWait, head)
		}
	}
	if loads[key] != 1 {
		t.Fatalf("the state loaded %s's core state %d times for its two waiting rounds, want once: a load per round reads every task again", key, loads[key])
	}
}
