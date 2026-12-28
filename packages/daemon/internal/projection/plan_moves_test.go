package projection

import (
	"context"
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

func (projectionStore) PlanVersionsInUse(context.Context, pgx.Tx, []string) (map[string]record.PlanVersion, error) {
	return nil, nil
}

func (projectionStore) TaskRunMovements(context.Context, pgx.Tx, []string) (map[string]map[string]time.Time, error) {
	return nil, nil
}

type planMovesStore struct {
	projectionStore
	records            *record.Postgres
	pullRequestsByTask map[string]record.ProjectedPullRequests
}

func (s planMovesStore) PlanVersionsInUse(ctx context.Context, tx pgx.Tx, keys []string) (map[string]record.PlanVersion, error) {
	return s.records.PlanVersionsInUse(ctx, tx, keys)
}

func (s planMovesStore) TaskRunMovements(ctx context.Context, tx pgx.Tx, keys []string) (map[string]map[string]time.Time, error) {
	return s.records.TaskRunMovements(ctx, tx, keys)
}

func (s planMovesStore) ProjectionPullRequests(context.Context, pgx.Tx, []string) (map[string]record.ProjectedPullRequests, error) {
	return s.pullRequestsByTask, nil
}

func TestTheStateNamesThePlanInForceNotTheNewest(t *testing.T) {
	root := lineIssue("LEGION-700", "LEGION-700", "in_progress", phase.Reviewing, "A")
	child := lineIssue("LEGION-701", root.Key, "in_progress", phase.Reviewing, "B")
	records := record.NewStore()
	st := testpg.CloneStore(t, "legion_plan_moves_projection")
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{root, child} {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
		}
		for _, v := range []record.PlanVersion{
			{Issue: root.Key, Generation: root.Generation, Version: 7, ArtifactID: "plan-doc", Source: record.PlanSourceOwner, GivenBy: realToken(root.Key, claim.RoleArchitect), GivenAt: projectedAt},
			{Issue: root.Key, Generation: root.Generation + 1, Version: 8, ArtifactID: "unselected-doc", Source: record.PlanSourceOwner, GivenBy: realToken(root.Key, claim.RoleArchitect), GivenAt: projectedAt.Add(time.Minute)},
			{Issue: child.Key, Generation: child.Generation, Source: record.PlanSourceDefault},
		} {
			if err := records.PutPlan(ctx, tx, v, nil, nil); err != nil {
				return err
			}
		}
		state, err := Project(ctx, Inputs{Tx: tx, Project: root.Project, Now: projectedAt,
			Store: planMovesStore{projectionStore: projectionStore{issues: []record.Issue{root, child}}, records: records}})
		if err != nil {
			return err
		}
		if got := state.Issues[root.Key].Plan; got == nil || got.Document != "plan-doc" || got.Version != 7 || got.Source != "owner" {
			t.Fatalf("running plan = %+v, want plan-doc v7 from the owner", got)
		}
		if got := state.Issues[child.Key].Plan; got == nil || got.Document != "" || got.Version != 0 || got.Source != "default" {
			t.Fatalf("default plan = %+v, want version 0 without a document", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestATasksLastMovementIsItsNewestStartEndOrMerge(t *testing.T) {
	root := lineIssue("LEGION-702", "LEGION-702", "in_progress", phase.Reviewing, "A")
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	end, merged := start.Add(40*time.Minute), start.Add(65*time.Minute)
	records := record.NewStore()
	st := testpg.CloneStore(t, "legion_plan_moves_activity")
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		for _, generation := range []uint64{root.Generation, root.Generation + 1} {
			v := record.PlanVersion{Issue: root.Key, Generation: generation, Version: 1, ArtifactID: "plan-doc", Source: record.PlanSourceOwner}
			tasks := []record.PlanTask{{Task: "a", State: record.TaskWaiting}, {Task: "b", State: record.TaskWaiting}}
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = root.Key, generation, v.Version
			}
			steps := []record.PlanStep{{Issue: root.Key, Generation: generation, Task: "a", Position: 1, Role: "reviewer", Type: plan.TypeReview}}
			if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			ref, err := recordtest.TaskOf(ctx, tx, records, root.Key, generation, "a")
			if err != nil {
				return err
			}
			at := start
			if generation != root.Generation {
				at = merged.Add(time.Hour)
			}
			run, err := records.StartRun(ctx, tx, ref, place, record.RunStart{
				Claim: realToken(root.Key, claim.RoleReviewer), StartedAt: at,
				Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &at} },
			})
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
			if err := records.MarkRunEnded(ctx, tx, run.Ref, end); err != nil {
				return err
			}
		}
		moves, err := records.TaskRunMovements(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		if got := moves[root.Key]["a"]; !got.Equal(end) {
			t.Fatalf("latest run movement = %s, want current generation's end %s", got, end)
		}
		for _, tc := range []struct {
			name string
			task string
			pr   *record.PullRequest
			want time.Time
		}{
			{name: "a recent merge", task: "a", pr: &record.PullRequest{Number: 1, MergedAt: merged, State: record.PullRequestMerged}, want: merged},
			{name: "a more recent run end", task: "a", pr: &record.PullRequest{Number: 2, MergedAt: start, State: record.PullRequestMerged}, want: end},
			{name: "never ran or merged", task: "b"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state, err := Project(ctx, Inputs{Tx: tx, Project: root.Project, Now: projectedAt, Store: planMovesStore{
					records: records,
					projectionStore: projectionStore{issues: []record.Issue{root}, planTasks: []record.PlanTask{
						{Issue: root.Key, Task: tc.task, State: record.TaskWaiting},
					}},
					pullRequestsByTask: map[string]record.ProjectedPullRequests{
						root.Key: {Tasks: map[string]*record.PullRequest{tc.task: tc.pr}},
					},
				}})
				if err != nil {
					t.Fatal(err)
				}
				tasks := state.Issues[root.Key].Tasks
				if len(tasks) != 1 || tasks[0].ID != tc.task {
					t.Fatalf("projected tasks = %+v, want only %q", tasks, tc.task)
				}
				view := tasks[0]
				if tc.want.IsZero() {
					if view.LastMovedAt != nil {
						t.Fatalf("last movement = %s, want absent", view.LastMovedAt)
					}
				} else if view.LastMovedAt == nil || !view.LastMovedAt.Equal(tc.want) {
					t.Fatalf("last movement = %v, want %s", view.LastMovedAt, tc.want)
				}
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSameRoleTasksUseTheirOwnWorkersState(t *testing.T) {
	root := lineIssue("LEGION-703", "LEGION-703", "in_progress", phase.Reviewing, "A")
	const role = claim.RoleReviewer
	working := realToken(root.Key, role)
	idle, err := claim.AgentToken("legion", root.Key, "reviewer-2")
	if err != nil {
		t.Fatal(err)
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	tasks := []record.PlanTask{{Issue: root.Key, Task: "a", State: record.TaskRunning, Place: place},
		{Issue: root.Key, Task: "b", State: record.TaskRunning, Place: place},
		{Issue: root.Key, Task: "c", State: record.TaskRunning, Place: place, StepWait: record.StepWaitAgent}}
	acts := make(map[string]record.RunningStep, len(tasks))
	for _, task := range tasks {
		acts[task.Task] = record.RunningStep{Task: task.Task, Role: role, Phase: phase.Reviewing, Place: place}
	}
	for _, task := range tasks {
		root.Running = append(root.Running, acts[task.Task])
	}
	runs := storedRuns(t,
		startedRun{key: root.Key, generation: root.Generation, task: "a", token: working, line: []claim.Role{role}, place: 1, entry: 1},
		startedRun{key: root.Key, generation: root.Generation, task: "b", token: idle, line: []claim.Role{role}, place: 1, entry: 2})
	claims := []supervise.Claim{
		{Token: working, Issue: root.Key, Tree: root.Key, Project: "legion", Role: role, State: supervise.StateWorking},
		{Token: idle, Issue: root.Key, Tree: root.Key, Project: "legion", Role: role, State: supervise.StateIdle},
	}
	state, err := Project(t.Context(), Inputs{Project: root.Project, Now: projectedAt, Claims: claims, Store: projectionStore{
		issues: []record.Issue{root}, planTasks: tasks, taskActs: map[string]map[string]record.RunningStep{root.Key: acts}, runs: runs,
	}})
	if err != nil {
		t.Fatal(err)
	}
	shown := state.Issues[root.Key].Tasks
	if len(shown) != 3 {
		t.Fatalf("task projection has %d rows, want 3", len(shown))
	}
	// The claim word folds working and idle into running (api.ClaimWordOf); whether the worker is in a
	// turn now is its own field (api.InTurn).
	for i, want := range []struct {
		state  string
		inTurn *bool
	}{{string(api.ClaimRunning), new(true)}, {string(api.ClaimRunning), new(false)}, {"", nil}} {
		got := shown[i]
		if got.ID != tasks[i].Task || got.WorkerState != want.state {
			t.Errorf("task %s worker state = %q, want %q", got.ID, got.WorkerState, want.state)
		}
		if (got.WorkerInTurn == nil) != (want.inTurn == nil) || (got.WorkerInTurn != nil && *got.WorkerInTurn != *want.inTurn) {
			t.Errorf("task %s worker in turn = %v, want %v", got.ID, got.WorkerInTurn, want.inTurn)
		}
	}
}
