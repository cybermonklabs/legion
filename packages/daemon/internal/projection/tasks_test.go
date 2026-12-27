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
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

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
			{Task: "b", DoesNotMerge: true, State: record.TaskRunning, Place: stepAt(2), Counts: record.ReturnCounts{Pass: 3}},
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
		mustTaskWrite(t, recordtest.SeedHeldTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "h"), record.HoldEscalated))
		mustTaskWrite(t, records.StopTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "m"), "its owner stopped it"))
		_, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, 1, "d", now)
		mustTaskWrite(t, err)
		mustTaskWrite(t, records.SetStepWait(ctx, tx, key, 1, "x", record.StepWaitAgent, &now))
		component := openTaskPullRequest(key, branches["b"], "main", 42, "hb", record.MergeStateBlocked)
		requests := 4
		component.Mergeability, component.ReviewsRequested, component.HeadChecks = record.MergeabilityMergeable, &requests, record.HeadChecksConcluded
		component.StateReadAt, component.EvidenceReadAt = now, now
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, component))
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branches["m"], "main", 40, "hm", record.MergeStateClean)))
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer-b",
			Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: "hb"}, StepTask: "b", StepPlace: 2, Entry: 1}))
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
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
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
			Counts:      api.TaskCountsView{Pass: 3}},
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
			{Task: "m", State: record.TaskDone, Place: stepAt(1), Needs: []string{"t", "x"}, Merges: true},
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
		mustTaskWrite(t, recordtest.SeedHeldTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "f"), record.HoldEscalated))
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

func stepAt(position int) record.TaskPlace {
	return record.TaskPlace{Kind: record.PlaceStep, Position: position}
}

func taskIssue(key, tree string, generation uint64) record.Issue {
	return record.Issue{Key: key, Tree: tree, Project: "LEGION", Title: "Serve the task's own facts", Generation: generation,
		Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
}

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

func noForget(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error {
	return nil
}

func openTaskPullRequest(key, branch, base string, number int, head string, state record.MergeState) record.PullRequest {
	return record.PullRequest{Issue: key, Repo: "acme/widgets", Number: number, Branch: branch, Base: base, HeadSHA: head,
		State: record.PullRequestOpen, MergeState: state, Generation: 1}
}

func seedRunOwnedAndRanked(t *testing.T, tx pgx.Tx, records record.Store, key, task, head string, runOwned, ranked record.MergeState, at time.Time) {
	t.Helper()
	ctx := t.Context()
	branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, task))
	mustTaskWrite(t, err)
	reviewer := realToken(key, claim.RoleReviewer)
	mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branch, "feature/widget", 41, head, runOwned)))
	run := startStepRun(t, tx, records, key, 1, task, 2, reviewer, 1, at)
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	mustTaskWrite(t, err)
	mustTaskWrite(t, records.PutPullRequest(ctx, tx, openTaskPullRequest(key, branch, "main", 42, head, ranked)))
	mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer,
		Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: head}, StepTask: task, StepPlace: 2}))
}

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
				state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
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
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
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

func TestTheStateShowsTheDefaultMergingProducersWaitWithACheckOnlyConsumer(t *testing.T) {
	t.Parallel()
	const key = "LEGION-405"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	at := time.Now().UTC()
	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-" + key,
			Source: record.PlanSourceOwner, GivenBy: realToken(key, claim.RoleArchitect), GivenAt: at}
		tasks := []record.PlanTask{
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "build", State: record.TaskRunning, Place: stepAt(2)},
			{Issue: key, Generation: 1, PlanVersion: 1, Task: "check", State: record.TaskWaiting, Needs: []string{"build"}},
		}
		steps := []record.PlanStep{
			{Issue: key, Generation: 1, Task: "build", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: key, Generation: 1, Task: "build", Position: 2, Role: "reviewer", Type: plan.TypeReview},
			{Issue: key, Generation: 1, Task: "check", Position: 1, Role: "probe", Type: plan.TypeTesting},
		}
		mustTaskWrite(t, records.PutPlan(ctx, tx, version, tasks, steps))
		seedRunOwnedAndRanked(t, tx, records, key, "build", "build-head", record.MergeStateBlocked, record.MergeStateClean, at)
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Reviewing); err != nil {
			return err
		}
		var err error
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: at.Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	view := state.Issues[key]
	if len(view.Tasks) != 2 || view.Tasks[0].ID != "build" || view.Tasks[1].ID != "check" {
		t.Fatalf("tasks = %+v, want build and check", view.Tasks)
	}
	want := &api.MergeWaitView{WaitsOn: "build-head", MergeState: "blocked"}
	if !reflect.DeepEqual(view.Tasks[0].MergeWait, want) {
		t.Fatalf("build's merge wait = %+v, want %+v", view.Tasks[0].MergeWait, want)
	}
	if !reflect.DeepEqual(view.MergeWait, want) {
		t.Errorf("the issue's merge wait = %+v, want build's merge wait %+v", view.MergeWait, want)
	}
}

func TestAnIssueWithTwoMergingTasksKeepsTheWaitOnItsOwnTask(t *testing.T) {
	t.Parallel()
	const key = "LEGION-404"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_test")
	records := record.NewStore()
	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	var state api.State
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := taskIssue(key, key, 1)
		mustTaskWrite(t, recordtest.WriteIssue(ctx, tx, records, issue))
		putTaskPlan(t, tx, records, issue, now, []claim.Role{claim.RoleImplementer, claim.RoleReviewer},
			record.PlanTask{Task: "a", Merges: true, State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceMerge}},
			record.PlanTask{Task: "b", Needs: []string{"a"}, Merges: true, State: record.TaskRunning, Place: stepAt(2)})
		branch, err := records.AssignTaskBranch(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"))
		mustTaskWrite(t, err)
		a := openTaskPullRequest(key, branch, "main", 40, "head-a", record.MergeStateClean)
		a.State, a.MergeSHA, a.MergedAt = record.PullRequestMerged, "merge-a", now
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, a))
		seedRunOwnedAndRanked(t, tx, records, key, "b", "head-b", record.MergeStateBlocked, record.MergeStateClean, now)
		if _, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Reviewing); err != nil {
			return err
		}
		state, err = Project(ctx, Inputs{Tx: tx, Store: records, Project: "LEGION", Now: now.Add(time.Hour)})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	view := state.Issues[key]
	if len(view.Tasks) != 2 || view.Tasks[0].ID != "a" || view.Tasks[1].ID != "b" {
		t.Fatalf("tasks = %+v, want a and b", view.Tasks)
	}
	a, b := view.Tasks[0], view.Tasks[1]
	if a.PullRequest == nil || a.PullRequest.Number != 40 || a.MergeWait != nil {
		t.Errorf("task a serves pull request %+v and wait %+v, want merged #40 and no wait", a.PullRequest, a.MergeWait)
	}
	if b.PullRequest == nil || b.PullRequest.Number != 41 || b.MergeWait == nil || b.MergeWait.WaitsOn != "head-b" || b.MergeWait.MergeState != "blocked" {
		t.Errorf("task b serves pull request %+v and wait %+v, want run-selected #41 blocked at head-b", b.PullRequest, b.MergeWait)
	}
	if view.MergeWait != nil {
		t.Errorf("issue with two planned merges serves task wait %+v, want no issue-level wait", view.MergeWait)
	}
}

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

type implementerRead struct {
	shown shownCounts
	rows  []record.PhaseRow
	runs  []record.Run
	task  record.ReturnCounts
}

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

func TestMergeWaitForJoinedReviewAtTesting(t *testing.T) {
	reviewer := record.PhaseRow{Decision: &record.ReviewDecision{State: "approved", Head: "h1"}}
	pr := &record.PullRequest{HeadSHA: "h1", State: record.PullRequestOpen, MergeState: record.MergeStateDraft}
	for _, tc := range []struct {
		name  string
		issue record.Issue
		want  bool
	}{
		{"joined reviewer", record.Issue{Phase: phase.Testing, JoinedReviewTasks: []string{"a"}}, true},
		{"testing without joined reviewer", record.Issue{Phase: phase.Testing}, false},
		{"ordinary review", record.Issue{Phase: phase.Reviewing}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergeWaitView(tc.issue, reviewer, pr)
			if (got != nil) != tc.want {
				t.Fatalf("mergeWaitView = %+v, want present %t", got, tc.want)
			}
		})
	}
}

func TestTaskMergeWaitUsesOnlyItsOwnJoinedReview(t *testing.T) {
	t.Parallel()
	const key = "LEGION-701"
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_projection_join")
	records := record.NewStore()
	now := time.Now().UTC()
	issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Generation: 1, Phase: phase.Testing, JoinedReviewTasks: []string{"a"}}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, PlanVersion: 1, Task: "a", BlockText: "Work a", State: record.TaskRunning, Place: stepAt(1)},
		{Issue: key, Generation: 1, PlanVersion: 1, Task: "b", BlockText: "Work b", State: record.TaskRunning, Place: stepAt(1)},
	}
	var runs []record.Run
	var rows []record.PhaseRow
	err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		var steps []record.PlanStep
		for _, task := range tasks {
			steps = append(steps,
				record.PlanStep{Issue: key, Generation: 1, Task: task.Task, Position: 1, Role: "tester", Type: plan.TypeTesting, Agent: claim.Agent("tester-" + task.Task)},
				record.PlanStep{Issue: key, Generation: 1, Task: task.Task, Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: claim.Agent("reviewer-" + task.Task), Together: task.Task == "a"})
		}
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-701", Source: record.PlanSourceOwner, GivenAt: now}, tasks, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task.Task), stepAt(2), record.RunStart{
				Claim: claim.Token("legion-legion-legion-701-reviewer-" + task.Task), StartedAt: now,
				Entry: record.RunEntry{Entry: 1},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task.Task, Step: 2, Kind: record.PlaceStep, Role: "reviewer", Generation: 1, StartedAt: &now}
				},
			})
			if err != nil {
				return err
			}
			if task.Task == "b" {
				run, _, err = records.EndRun(ctx, tx, run.Ref, "")
				if err != nil {
					return err
				}
			}
			runs = append(runs, run)
			rows = append(rows, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: task.Task, StepPlace: 2,
				Decision: &record.ReviewDecision{State: "approved", Head: "h1"}})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	pr := &record.PullRequest{Issue: key, HeadSHA: "h1", State: record.PullRequestOpen, MergeState: record.MergeStateDraft}
	act := record.RunningStep{Phase: phase.Testing, Role: claim.RoleTester}
	for i, want := range []bool{true, false} {
		view := taskView(&issue, &tasks[i], act, pr, rows, runs, nil, "legion", true)
		if (view.MergeWait != nil) != want {
			t.Errorf("task %s merge wait = %+v, want present %t", tasks[i].Task, view.MergeWait, want)
		}
	}
}
