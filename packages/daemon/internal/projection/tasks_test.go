package projection

import (
	"context"
	"encoding/json"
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
	step := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	branches := map[string]string{}
	if err := store.Transact(ctx, st.Pool(), func(_ context.Context, tx pgx.Tx) error {
		issue := record.Issue{
			Key: key, Tree: key, Project: "LEGION", Title: "Serve each task", Generation: 1,
			Status: "in_progress", Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
		}
		mustTaskWrite(t, records.PutIssue(ctx, tx, issue))
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "artifact-plan-208", Source: record.PlanSourceOwner,
			GivenBy: "legion-legion-legion-208-architect", GivenAt: now}
		tasks := []record.PlanTask{
			{Task: "a", State: record.TaskDone, Place: step(2), Counts: record.ReturnCounts{Pass: 1}},
			{Task: "b", State: record.TaskRunning, Place: step(2), Counts: record.ReturnCounts{Pass: 3, Rounds: 2}},
			{Task: "c", State: record.TaskWaiting, Needs: []string{"a", "b"}},
			{Task: "d", State: record.TaskRunning, Place: step(1)},
			{Task: "h", State: record.TaskRunning, Place: step(1)},
			{Task: "m", State: record.TaskRunning, Place: step(1), Needs: []string{"c", "d", "h", "x", "y"}, Merges: true},
			{Task: "x", State: record.TaskRunning, Place: step(1)},
			{Task: "y", State: record.TaskRunning, Place: step(1)},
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
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: 42,
			Branch: branches["b"], Base: "main", HeadSHA: "hb", State: record.PullRequestOpen, MergeState: record.MergeStateBlocked, Generation: 1}))
		mustTaskWrite(t, records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: repo, Number: 40,
			Branch: branches["m"], Base: "main", HeadSHA: "hm", State: record.PullRequestOpen, MergeState: record.MergeStateClean, Generation: 1}))
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer-b",
			Decision: &record.ReviewDecision{State: "approved", Body: "ship it", Head: "hb"}, StepTask: "b", StepPlace: 2, Entry: 1}))
		// The newer reviewing step's decision belongs to m, not to b's pull request.
		mustTaskWrite(t, records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer-m",
			Decision: &record.ReviewDecision{State: "changes_requested", Body: "fix it", Head: "hm"}, StepTask: "m", StepPlace: 2, Entry: 2}))
		for i, task := range []string{"b", "m"} {
			run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), step(2), record.RunStart{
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
			PullRequest: &api.PullRequestView{Repo: repo, Number: 42, Head: "hb", State: "open", MergeState: "blocked", ReviewDecision: "approved"},
			MergeWait:   &api.MergeWaitView{WaitsOn: "hb", MergeState: "blocked"}, Counts: api.TaskCountsView{Pass: 3, Rounds: 2}},
		{ID: "c", State: "waiting", Needs: []string{"a", "b"}},
		{ID: "d", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["d"], Position: 1,
			Role: "implementer", Agent: "implementer-d", Wait: "join"},
		{ID: "h", State: "held", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["h"], Position: 1,
			Role: "implementer", Agent: "implementer-h", HoldReason: "escalated"},
		{ID: "m", State: "stopped", Needs: []string{"c", "d", "h", "x", "y"}, Kind: "step", Phase: "implementing", Branch: branches["m"], Position: 1,
			Role: "implementer", Agent: "implementer-m", StoppedReason: "its owner stopped it", PullRequest: merge},
		{ID: "x", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["x"], Position: 1,
			Role: "implementer", Agent: "k", Wait: "agent", WaitsFor: &api.AgentStepView{Agent: "k", Task: "y", Position: 1}},
		{ID: "y", State: "running", Needs: none, Kind: "step", Phase: "implementing", Branch: branches["y"], Position: 1, Role: "implementer", Agent: "k"},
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

func mustTaskWrite(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
