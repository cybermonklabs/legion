package projection

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func (projectionStore) PlanVersionsInUse(context.Context, pgx.Tx, []string) (map[string]record.PlanVersion, error) {
	return nil, nil
}

func (projectionStore) TaskRunMovements(context.Context, pgx.Tx, []string) (map[string]map[string]time.Time, error) {
	return nil, nil
}

func (projectionStore) ImportedTaskWorkflows(context.Context, pgx.Tx, []string) (map[string]bool, error) {
	return nil, nil
}

type planMovesStore struct {
	projectionStore
	records *record.Postgres
}

func (s planMovesStore) PlanVersionsInUse(ctx context.Context, tx pgx.Tx, keys []string) (map[string]record.PlanVersion, error) {
	return s.records.PlanVersionsInUse(ctx, tx, keys)
}

func (s planMovesStore) TaskRunMovements(ctx context.Context, tx pgx.Tx, keys []string) (map[string]map[string]time.Time, error) {
	return s.records.TaskRunMovements(ctx, tx, keys)
}

func (s planMovesStore) ImportedTaskWorkflows(ctx context.Context, tx pgx.Tx, keys []string) (map[string]bool, error) {
	return s.records.ImportedTaskWorkflows(ctx, tx, keys)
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

func TestARetainedTasksLastMovementIsItsNewestRunStartOrEnd(t *testing.T) {
	root := lineIssue("LEGION-702", "LEGION-702", "in_progress", phase.Reviewing, "A")
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	end := start.Add(40 * time.Minute)
	records := record.NewStore()
	st := testpg.CloneStore(t, "legion_plan_moves_activity")
	place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	if err := store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, root); err != nil {
			return err
		}
		for _, generation := range []uint64{root.Generation, root.Generation + 1} {
			v := record.PlanVersion{Issue: root.Key, Generation: generation, Version: 1, ArtifactID: "plan-doc", Source: record.PlanSourceOwner}
			tasks := []record.PlanTask{{Task: "a", State: record.TaskWaiting}, {Task: "b", State: record.TaskWaiting}, {Task: "c", State: record.TaskWaiting}}
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = root.Key, generation, v.Version
			}
			steps := []record.PlanStep{{Issue: root.Key, Generation: generation, Task: "a", Position: 1, Role: "reviewer", Type: plan.TypeReview},
				{Issue: root.Key, Generation: generation, Task: "c", Position: 1, Role: "reviewer", Type: plan.TypeReview}}
			if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			ref, err := recordtest.TaskOf(ctx, tx, records, root.Key, generation, "a")
			if err != nil {
				return err
			}
			at := start
			if generation != root.Generation {
				at = end.Add(time.Hour)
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
		// Task c's only run started after a's ended and has not ended, so its newest movement is that start.
		running := end.Add(10 * time.Minute)
		ref, err := recordtest.TaskOf(ctx, tx, records, root.Key, root.Generation, "c")
		if err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, ref, place, record.RunStart{
			Claim: realToken(root.Key, claim.RoleReviewer), StartedAt: running,
			Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &running} },
		}); err != nil {
			return err
		}
		moves, err := records.TaskRunMovements(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		if got := moves[root.Key]["a"]; !got.Equal(end) {
			t.Fatalf("latest run movement = %s, want current generation's end %s", got, end)
		}
		if got := moves[root.Key]["c"]; !got.Equal(running) {
			t.Fatalf("latest run movement of c = %s, want the start %s of its run that has not ended", got, running)
		}
		for _, tc := range []struct {
			name string
			task string
			want time.Time
		}{
			{name: "the run ended after it started", task: "a", want: end},
			{name: "the run started and has not ended", task: "c", want: running},
			{name: "never ran", task: "b"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				state, err := Project(ctx, Inputs{Tx: tx, Project: root.Project, Now: projectedAt, Store: planMovesStore{
					records: records,
					projectionStore: projectionStore{issues: []record.Issue{root}, planTasks: []record.PlanTask{
						{Issue: root.Key, Task: tc.task, State: record.TaskWaiting},
					}},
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

// importedMoves is one database with two issues whose tasks the daemon ran: imported, whose task
// workflow the daemon imported into Dispatch, and positional, which it never imported and still runs.
type importedMoves struct {
	st                   *store.Store
	records              *record.Postgres
	imported, positional record.Issue
	ended, importedAt    time.Time
	// started is when each issue's task b began the run it still holds, and worker is the claim that
	// holds that run.
	started map[string]time.Time
	worker  map[string]claim.Token
	claims  []supervise.Claim
}

// seedImportedBesidePositional writes the two issues of importedMoves. Each has the owner's plan
// plan-doc at version 1 with tasks a and b, each of one reviewer step, and each one's task a ran from
// 10:00 to 10:40. The positional issue's task b then runs at 10:50 and still holds its run, under a
// worker in a turn. The import of the imported issue is staged with the columns, import id and
// generation the cutover's capture (capture_task_workflow_imports) gives it, and accepted as the
// daemon accepts Dispatch's receipt (store.CompleteTaskWorkflowImport), which sets imported_at. After
// that its task b runs as the positional one's does: so each of its retained rows holds a move the
// state would show, a's run end, b's run start, b's worker and the plan in force.
func seedImportedBesidePositional(t *testing.T) importedMoves {
	t.Helper()
	ctx := t.Context()
	f := importedMoves{
		st:         testpg.CloneStore(t, "legion_plan_moves_imported"),
		records:    record.NewStore(),
		imported:   lineIssue("LEGION-705", "LEGION-705", "in_progress", phase.Reviewing, "A"),
		positional: lineIssue("LEGION-706", "LEGION-706", "in_progress", phase.Reviewing, "B"),
		started:    map[string]time.Time{},
		worker:     map[string]claim.Token{},
	}
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	f.ended = start.Add(40 * time.Minute)
	ended := func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		ref, err := recordtest.TaskOf(ctx, tx, f.records, issue.Key, issue.Generation, "a")
		if err != nil {
			return err
		}
		started, err := f.records.StartRun(ctx, tx, ref, stepAt(1), record.RunStart{
			Claim: realToken(issue.Key, claim.RoleReviewer), StartedAt: start,
			Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &start} },
		})
		if err != nil {
			return err
		}
		if _, _, err := f.records.EndRun(ctx, tx, started.Ref, ""); err != nil {
			return err
		}
		return f.records.MarkRunEnded(ctx, tx, started.Ref, f.ended)
	}
	running := func(ctx context.Context, tx pgx.Tx, issue record.Issue, at time.Time) error {
		worker, err := claim.AgentToken("legion", issue.Key, "reviewer-2")
		if err != nil {
			return err
		}
		ref, err := recordtest.TaskOf(ctx, tx, f.records, issue.Key, issue.Generation, "b")
		if err != nil {
			return err
		}
		if err := f.records.MoveTask(ctx, tx, ref, stepAt(1), record.TaskRunning); err != nil {
			return err
		}
		if _, err := f.records.StartRun(ctx, tx, ref, stepAt(1), record.RunStart{
			Claim: worker, StartedAt: at,
			Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &at} },
		}); err != nil {
			return err
		}
		f.started[issue.Key], f.worker[issue.Key] = at, worker
		f.claims = append(f.claims, supervise.Claim{Token: worker, Issue: issue.Key, Tree: issue.Tree, Project: "legion",
			Role: claim.RoleReviewer, State: supervise.StateWorking})
		return nil
	}
	if err := store.Transact(ctx, f.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{f.imported, f.positional} {
			if err := recordtest.WriteIssue(ctx, tx, f.records, issue); err != nil {
				return err
			}
			v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-doc", Source: record.PlanSourceOwner}
			tasks := []record.PlanTask{{Task: "a", State: record.TaskWaiting}, {Task: "b", State: record.TaskWaiting}}
			var steps []record.PlanStep
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = issue.Key, issue.Generation, v.Version
				steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: tasks[i].Task, Position: 1,
					Role: string(claim.RoleReviewer), Type: plan.TypeReview})
			}
			if err := f.records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			if err := ended(ctx, tx, issue); err != nil {
				return err
			}
		}
		return running(ctx, tx, f.positional, start.Add(50*time.Minute))
	}); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := f.st.Pool().QueryRow(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select i.key, i.project, md5(jsonb_build_array('task-workflow-import', i.project, i.key, i.generation)::text)::uuid,
			i.generation, '[]', jsonb_build_object('issue', to_jsonb(i))
		from issues i where i.key = $1
		returning import_id::text`, f.imported.Key).Scan(&id); err != nil {
		t.Fatalf("stage the import of %s: %v", f.imported.Key, err)
	}
	receipt, err := json.Marshal(map[string]string{"import_id": id, "plan_id": "0b9f5b8e-3c1a-4d7e-9a26-5f0c8d2e4b71"})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteTaskWorkflowImport(ctx, f.st.Pool(), f.imported.Key, id, receipt, nil); err != nil {
		t.Fatalf("accept the import of %s: %v", f.imported.Key, err)
	}
	if err := f.st.Pool().QueryRow(ctx, `select imported_at from task_workflow_imports where issue = $1 and imported_at is not null`,
		f.imported.Key).Scan(&f.importedAt); err != nil {
		t.Fatalf("read when %s was imported: %v", f.imported.Key, err)
	}
	if err := store.Transact(ctx, f.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return running(ctx, tx, f.imported, f.importedAt.Add(time.Minute).UTC().Truncate(time.Microsecond))
	}); err != nil {
		t.Fatalf("run %s's task b after its import: %v", f.imported.Key, err)
	}
	return f
}

// projectedIssues answers the view of key that each projection shows: Project, which the state
// serves, and ProjectIssue, which the issue's record serves. Each projection is given the claims of
// the two task b workers, as the daemon gives each the claims it reads.
func (f importedMoves) projectedIssues(t *testing.T, key string) map[string]api.Issue {
	t.Helper()
	shown := map[string]api.Issue{}
	if err := store.Transact(t.Context(), f.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		in := Inputs{Tx: tx, Store: f.records, Project: "LEGION", Now: f.importedAt.Add(time.Hour), Claims: f.claims}
		state, err := Project(ctx, in)
		if err != nil {
			return err
		}
		shown["Project"] = state.Issues[key]
		in.Claims = nil
		issueRecord, err := ProjectIssue(ctx, in, key, func(issues []string, workers []claim.Token) ([]supervise.Claim, error) {
			var read []supervise.Claim
			for _, held := range f.claims {
				if slices.Contains(issues, held.Issue) || slices.Contains(workers, held.Token) {
					read = append(read, held)
				}
			}
			return read, nil
		})
		if err != nil {
			return err
		}
		shown["ProjectIssue"] = issueRecord.Issues[key]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return shown
}

// TestAnImportedIssueShowsNoneOfThePlanMovesOnTheStateOrItsRecord: once the daemon has imported an
// issue into Dispatch's task workflow, its plan and each move of its tasks are Dispatch's, and the
// issue_plans, plan_tasks and step_starts the daemon keeps of it are the copy the import read. So
// neither the state (Project) nor the issue's record (ProjectIssue) shows the plan in force, a last
// movement of a task, or the state of a task's worker and whether it is in a turn. The daemon's rows
// hold each of them, b's after the import, so each absence is the projection's rule.
func TestAnImportedIssueShowsNoneOfThePlanMovesOnTheStateOrItsRecord(t *testing.T) {
	t.Parallel()
	f := seedImportedBesidePositional(t)
	key := f.imported.Key
	if err := store.Transact(t.Context(), f.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		plans, err := f.records.PlanVersionsInUse(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		if got := plans[key]; got.ArtifactID != "plan-doc" || got.Version != 1 {
			t.Fatalf("%s's rows hold the plan in force %+v, want plan-doc v1: the test shows nothing", key, got)
		}
		moved, err := f.records.TaskRunMovements(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		if !moved[key]["a"].Equal(f.ended) || !moved[key]["b"].Equal(f.started[key]) || !moved[key]["b"].After(f.importedAt) {
			t.Fatalf("%s's runs last moved %v, want a at %s and b at %s, after the import at %s: the test shows nothing",
				key, moved[key], f.ended, f.started[key], f.importedAt)
		}
		open, err := f.records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		if len(open) != 1 || open[0].Claim != f.worker[key] {
			t.Fatalf("%s's open runs are %+v, want b's by %s: the test shows nothing", key, open, f.worker[key])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for name, view := range f.projectedIssues(t, key) {
		if view.Key != key {
			t.Fatalf("%s shows no issue %s", name, key)
		}
		if view.Plan != nil {
			t.Errorf("%s shows %s's plan %+v, want none for an issue imported at %s", name, key, *view.Plan, f.importedAt)
		}
		if len(view.Tasks) != 2 || view.Tasks[0].ID != "a" || view.Tasks[1].ID != "b" {
			t.Fatalf("%s shows the tasks %+v of %s, want a and b", name, view.Tasks, key)
		}
		for _, task := range view.Tasks {
			if task.LastMovedAt != nil {
				t.Errorf("%s shows task %s of %s last moved at %s, want no movement for an issue imported at %s",
					name, task.ID, key, task.LastMovedAt, f.importedAt)
			}
			if task.WorkerState != "" {
				t.Errorf("%s shows task %s of %s's worker state %q, want none for an issue imported at %s",
					name, task.ID, key, task.WorkerState, f.importedAt)
			}
			if task.WorkerInTurn != nil {
				t.Errorf("%s shows task %s of %s's worker in a turn: %t, want nothing for an issue imported at %s",
					name, task.ID, key, *task.WorkerInTurn, f.importedAt)
			}
		}
	}
}

// TestAPositionalIssueBesideAnImportedOneShowsEveryPlanMoveOnTheStateAndItsRecord: an issue the
// daemon never imported still runs in the daemon. In the database where another issue is imported,
// the state and its record each show its plan in force, task a last moved when a's run ended, and task
// b last moved when b's run started, with b's worker running and in a turn.
func TestAPositionalIssueBesideAnImportedOneShowsEveryPlanMoveOnTheStateAndItsRecord(t *testing.T) {
	t.Parallel()
	f := seedImportedBesidePositional(t)
	key := f.positional.Key
	moved := map[string]time.Time{"a": f.ended, "b": f.started[key]}
	for name, view := range f.projectedIssues(t, key) {
		if view.Key != key {
			t.Fatalf("%s shows no issue %s", name, key)
		}
		if view.Plan == nil || view.Plan.Document != "plan-doc" || view.Plan.Version != 1 || view.Plan.Source != "owner" {
			t.Errorf("%s shows %s's plan %+v, want plan-doc v1 from the owner", name, key, view.Plan)
		}
		if len(view.Tasks) != 2 || view.Tasks[0].ID != "a" || view.Tasks[1].ID != "b" {
			t.Fatalf("%s shows the tasks %+v of %s, want a and b", name, view.Tasks, key)
		}
		for _, task := range view.Tasks {
			if at := moved[task.ID]; task.LastMovedAt == nil || !task.LastMovedAt.Equal(at) {
				t.Errorf("%s shows task %s of %s last moved at %v, want %s", name, task.ID, key, task.LastMovedAt, at)
			}
		}
		if a := view.Tasks[0]; a.WorkerState != "" || a.WorkerInTurn != nil {
			t.Errorf("%s shows task a of %s, whose run ended, with the worker state %q in a turn %v, want none", name, key, a.WorkerState, a.WorkerInTurn)
		}
		if b := view.Tasks[1]; b.WorkerState != string(api.ClaimRunning) || b.WorkerInTurn == nil || !*b.WorkerInTurn {
			t.Errorf("%s shows task b of %s with the worker state %q in a turn %v, want %s's state %q in a turn",
				name, key, b.WorkerState, b.WorkerInTurn, f.worker[key], api.ClaimRunning)
		}
	}
}

// importStage is how far an issue's import into Dispatch's task workflow went.
type importStage string

const (
	neverStaged importStage = "never staged"
	// importStaged: the cutover's capture staged the import; its payload, receipt and imported_at are null.
	importStaged importStage = "staged, imported_at null"
	// importSent: the daemon sent the payload, and Dispatch's receipt is not stored; imported_at is null.
	importSent importStage = "sent, imported_at null"
	// importAccepted: the daemon accepted Dispatch's receipt (store.CompleteTaskWorkflowImport).
	importAccepted importStage = "imported"
)

type stagedMember struct {
	issue record.Issue
	stage importStage
}

// treeMoves is one database whose members each ran the same plan in the daemon, and whose imports
// went as far as each member's stage says.
type treeMoves struct {
	st                      *store.Store
	records                 *record.Postgres
	members                 []stagedMember
	started, ended, running time.Time
	claims                  []supervise.Claim
}

func childIssue(key, parent, tree, rank string) record.Issue {
	issue := lineIssue(key, tree, "in_progress", phase.Reviewing, rank)
	issue.Parent = record.ParentOf(parent)
	return issue
}

// seedTreeMoves writes each member with the owner's plan plan-doc v1 of tasks a and b, one reviewer
// step each. Task a ran from 10:00 to 10:40. Task b started at 10:50 and still holds its run, under a
// worker in a turn. All of it is written before any import, so an imported member's task b holds an
// open run when the daemon accepts Dispatch's receipt. Then each member's import goes as far as its
// stage, staged as the cutover's capture (capture_task_workflow_imports) stages it.
func seedTreeMoves(t *testing.T, members ...stagedMember) treeMoves {
	t.Helper()
	ctx := t.Context()
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	r := treeMoves{
		st: testpg.CloneStore(t, "legion_plan_moves_tree"), records: record.NewStore(), members: members,
		started: start, ended: start.Add(40 * time.Minute), running: start.Add(50 * time.Minute),
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, m := range members {
			issue := m.issue
			if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
				return err
			}
			v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-doc", Source: record.PlanSourceOwner}
			tasks := []record.PlanTask{{Task: "a", State: record.TaskWaiting}, {Task: "b", State: record.TaskWaiting}}
			var steps []record.PlanStep
			for i := range tasks {
				tasks[i].Issue, tasks[i].Generation, tasks[i].PlanVersion = issue.Key, issue.Generation, v.Version
				steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: tasks[i].Task, Position: 1,
					Role: string(claim.RoleReviewer), Type: plan.TypeReview})
			}
			if err := r.records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
				return err
			}
			a, err := recordtest.TaskOf(ctx, tx, r.records, issue.Key, issue.Generation, "a")
			if err != nil {
				return err
			}
			ran, err := r.records.StartRun(ctx, tx, a, stepAt(1), record.RunStart{
				Claim: realToken(issue.Key, claim.RoleReviewer), StartedAt: r.started,
				Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &r.started} },
			})
			if err != nil {
				return err
			}
			if _, _, err := r.records.EndRun(ctx, tx, ran.Ref, ""); err != nil {
				return err
			}
			if err := r.records.MarkRunEnded(ctx, tx, ran.Ref, r.ended); err != nil {
				return err
			}
			worker, err := claim.AgentToken("legion", issue.Key, "reviewer-2")
			if err != nil {
				return err
			}
			b, err := recordtest.TaskOf(ctx, tx, r.records, issue.Key, issue.Generation, "b")
			if err != nil {
				return err
			}
			if err := r.records.MoveTask(ctx, tx, b, stepAt(1), record.TaskRunning); err != nil {
				return err
			}
			if _, err := r.records.StartRun(ctx, tx, b, stepAt(1), record.RunStart{
				Claim: worker, StartedAt: r.running,
				Record: func(record.StepRef) record.StepRecord { return record.StepRecord{StartedAt: &r.running} },
			}); err != nil {
				return err
			}
			r.claims = append(r.claims, supervise.Claim{Token: worker, Issue: issue.Key, Tree: issue.Tree, Project: "legion",
				Role: claim.RoleReviewer, State: supervise.StateWorking})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		if m.stage == neverStaged {
			continue
		}
		var id string
		if err := r.st.Pool().QueryRow(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			select i.key, i.project, md5(jsonb_build_array('task-workflow-import', i.project, i.key, i.generation)::text)::uuid,
				i.generation, '[]', jsonb_build_object('issue', to_jsonb(i))
			from issues i where i.key = $1
			returning import_id::text`, m.issue.Key).Scan(&id); err != nil {
			t.Fatalf("stage the import of %s: %v", m.issue.Key, err)
		}
		switch m.stage {
		case importSent:
			if _, err := r.st.Pool().Exec(ctx, `update task_workflow_imports set payload = jsonb_build_object('import_id', import_id)
				where issue = $1`, m.issue.Key); err != nil {
				t.Fatalf("send the import of %s: %v", m.issue.Key, err)
			}
		case importAccepted:
			receipt, err := json.Marshal(map[string]string{"import_id": id, "plan_id": "0b9f5b8e-3c1a-4d7e-9a26-5f0c8d2e4b71"})
			if err != nil {
				t.Fatal(err)
			}
			if err := store.CompleteTaskWorkflowImport(ctx, r.st.Pool(), m.issue.Key, id, receipt, nil); err != nil {
				t.Fatalf("accept the import of %s: %v", m.issue.Key, err)
			}
		}
		var importedAt *time.Time
		var payload, receipt bool
		if err := r.st.Pool().QueryRow(ctx, `select imported_at, payload is not null, receipt is not null from task_workflow_imports where issue = $1`,
			m.issue.Key).Scan(&importedAt, &payload, &receipt); err != nil {
			t.Fatalf("read the import of %s: %v", m.issue.Key, err)
		}
		want := map[importStage][3]bool{importStaged: {false, false, false}, importSent: {false, true, false}, importAccepted: {true, false, true}}[m.stage]
		if got := [3]bool{importedAt != nil, payload, receipt}; got != want {
			t.Fatalf("%s's import row has imported_at, payload and receipt set %v, want %v for the stage %q: the test shows nothing",
				m.issue.Key, got, want, m.stage)
		}
	}
	return r
}

// views answers each member's view on each route, in one snapshot: Project, which the state serves,
// and ProjectIssue, which the issue's record serves. Each is given the claims of the task b workers,
// as the daemon gives each the claims it reads.
func (r treeMoves) views(t *testing.T) map[string]map[string]api.Issue {
	t.Helper()
	shown := map[string]map[string]api.Issue{"Project": {}, "ProjectIssue": {}}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		in := Inputs{Tx: tx, Store: r.records, Project: "LEGION", Now: r.running.Add(time.Hour), Claims: r.claims}
		state, err := Project(ctx, in)
		if err != nil {
			return err
		}
		for _, m := range r.members {
			shown["Project"][m.issue.Key] = state.Issues[m.issue.Key]
		}
		in.Claims = nil
		for _, m := range r.members {
			issueRecord, err := ProjectIssue(ctx, in, m.issue.Key, func(issues []string, workers []claim.Token) ([]supervise.Claim, error) {
				var read []supervise.Claim
				for _, held := range r.claims {
					if slices.Contains(issues, held.Issue) || slices.Contains(workers, held.Token) {
						read = append(read, held)
					}
				}
				return read, nil
			})
			if err != nil {
				return err
			}
			shown["ProjectIssue"][m.issue.Key] = issueRecord.Issues[m.issue.Key]
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return shown
}

// shownMoves is the part of an issue's view that the plan's moves make: the plan in force, and for
// each task its last movement, its worker's state and whether that worker is in a turn.
type shownMoves struct {
	Plan  *api.PlanView
	Tasks []shownTaskMoves
}

type shownTaskMoves struct {
	ID           string
	LastMovedAt  string
	WorkerState  string
	WorkerInTurn *bool
}

func shownMovesOf(view api.Issue) shownMoves {
	moves := shownMoves{Plan: view.Plan}
	for _, task := range view.Tasks {
		at := ""
		if task.LastMovedAt != nil {
			at = task.LastMovedAt.UTC().Format(time.RFC3339Nano)
		}
		moves.Tasks = append(moves.Tasks, shownTaskMoves{ID: task.ID, LastMovedAt: at, WorkerState: task.WorkerState, WorkerInTurn: task.WorkerInTurn})
	}
	return moves
}

func (m shownMoves) String() string {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Sprintf("%+v", m.Tasks)
	}
	return string(b)
}

// runningMoves is what a member that runs its plan in the daemon shows: plan-doc v1 from the owner, a
// last moved when its run ended, b last moved when its run started, b's worker running and in a turn.
func (r treeMoves) runningMoves() shownMoves {
	return shownMoves{
		Plan: &api.PlanView{Document: "plan-doc", Version: 1, Source: "owner"},
		Tasks: []shownTaskMoves{
			{ID: "a", LastMovedAt: r.ended.UTC().Format(time.RFC3339Nano)},
			{ID: "b", LastMovedAt: r.running.UTC().Format(time.RFC3339Nano), WorkerState: string(api.ClaimRunning), WorkerInTurn: new(true)},
		},
	}
}

// noMoves is what an imported member shows: no plan and no move of either task.
func noMoves() shownMoves {
	return shownMoves{Tasks: []shownTaskMoves{{ID: "a"}, {ID: "b"}}}
}

// markedImported reads the mark the goal view reads (api.Issue.MarkTaskWorkflowImported), which the
// answer does not carry.
func markedImported(view api.Issue) bool {
	return reflect.ValueOf(view).FieldByName("taskWorkflowImported").Bool()
}

// TestAnIssueMidImportShowsEveryPlanMoveOnTheStateAndItsRecord: an import that is staged, or sent
// with Dispatch's receipt not yet stored, has imported_at null. Until the daemon stores that receipt
// it serves the issue's plan from its own rows, though Dispatch may already hold the plan a sent
// import carried: the state and the record each still show its plan in force, each task's last
// movement and task b's worker, and neither marks the issue imported. Each stage is tried as a tree
// root and as a child.
func TestAnIssueMidImportShowsEveryPlanMoveOnTheStateAndItsRecord(t *testing.T) {
	t.Parallel()
	r := seedTreeMoves(t,
		stagedMember{lineIssue("LEGION-750", "LEGION-750", "in_progress", phase.Reviewing, "A"), importStaged},
		stagedMember{childIssue("LEGION-751", "LEGION-750", "LEGION-750", "B"), importSent},
		stagedMember{lineIssue("LEGION-752", "LEGION-752", "in_progress", phase.Reviewing, "C"), importSent},
		stagedMember{childIssue("LEGION-753", "LEGION-752", "LEGION-752", "D"), importStaged},
	)
	want := r.runningMoves()
	for route, views := range r.views(t) {
		for _, m := range r.members {
			view := views[m.issue.Key]
			if view.Key != m.issue.Key {
				t.Fatalf("%s shows no issue %s", route, m.issue.Key)
			}
			if got := shownMovesOf(view); !reflect.DeepEqual(got, want) {
				t.Errorf("%s shows %s (import %s) with the plan moves %s,\nwant every move the daemon still runs %s",
					route, m.issue.Key, m.stage, got, want)
			}
			if markedImported(view) {
				t.Errorf("%s marks %s (import %s) imported into Dispatch's task workflow, want it unmarked", route, m.issue.Key, m.stage)
			}
		}
	}
}

// TestImportedAndPositionalMembersOfOneTreeEachShowTheirOwnPlanMoves: in one tree an imported member
// shows none of the plan moves and a positional member shows each of them, on both routes, whether
// the imported one is the root or a child. Each imported member's task b held an open run when the
// daemon accepted the import.
func TestImportedAndPositionalMembersOfOneTreeEachShowTheirOwnPlanMoves(t *testing.T) {
	t.Parallel()
	r := seedTreeMoves(t,
		stagedMember{lineIssue("LEGION-730", "LEGION-730", "in_progress", phase.Reviewing, "A"), neverStaged},
		stagedMember{childIssue("LEGION-731", "LEGION-730", "LEGION-730", "B"), importAccepted},
		stagedMember{childIssue("LEGION-732", "LEGION-731", "LEGION-730", "C"), neverStaged},
		stagedMember{lineIssue("LEGION-740", "LEGION-740", "in_progress", phase.Reviewing, "D"), importAccepted},
		stagedMember{childIssue("LEGION-741", "LEGION-740", "LEGION-740", "E"), neverStaged},
	)
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := r.records.OpenRuns(ctx, tx, []string{"LEGION-731", "LEGION-740"})
		if err != nil {
			return err
		}
		if len(open) != 2 {
			return fmt.Errorf("the imported members hold the open runs %+v, want task b's of each: the test shows nothing", open)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for route, views := range r.views(t) {
		for _, m := range r.members {
			view := views[m.issue.Key]
			if view.Key != m.issue.Key {
				t.Fatalf("%s shows no issue %s", route, m.issue.Key)
			}
			want := r.runningMoves()
			if m.stage == importAccepted {
				want = noMoves()
			}
			if got := shownMovesOf(view); !reflect.DeepEqual(got, want) {
				t.Errorf("%s shows %s (%s, tree %s) with the plan moves %s,\nwant %s", route, m.issue.Key, m.stage, m.issue.Tree, got, want)
			}
		}
	}
}

// TestTheProjectionMarksAnImportedIssueForTheGoalView: the goal view drops the copy of an imported
// issue's plan and tasks only when the issue's view is marked (api readNativeGoalPlans). Both routes
// mark an imported issue, root or child, and mark no positional or mid-import issue.
func TestTheProjectionMarksAnImportedIssueForTheGoalView(t *testing.T) {
	t.Parallel()
	r := seedTreeMoves(t,
		stagedMember{lineIssue("LEGION-760", "LEGION-760", "in_progress", phase.Reviewing, "A"), importAccepted},
		stagedMember{childIssue("LEGION-761", "LEGION-760", "LEGION-760", "B"), importAccepted},
		stagedMember{childIssue("LEGION-762", "LEGION-760", "LEGION-760", "C"), neverStaged},
		stagedMember{childIssue("LEGION-763", "LEGION-760", "LEGION-760", "D"), importSent},
	)
	for route, views := range r.views(t) {
		for _, m := range r.members {
			view := views[m.issue.Key]
			if view.Key != m.issue.Key {
				t.Fatalf("%s shows no issue %s", route, m.issue.Key)
			}
			if got, want := markedImported(view), m.stage == importAccepted; got != want {
				t.Errorf("%s marks %s (%s) imported = %t, want %t", route, m.issue.Key, m.stage, got, want)
			}
		}
	}
}

// TestTheRecordOfEachTreeMemberEqualsItsStateEntryForThePlanMoves: for each member of two trees,
// root, child and grandchild, imported, mid-import or positional, the record (ProjectIssue) shows the
// same plan in force, last movements and worker of each task, and the same mark, as the member's entry
// in the whole state (Project). Members below a root show each of the four, so the comparison covers
// the issue reads of the record that are not a root's.
func TestTheRecordOfEachTreeMemberEqualsItsStateEntryForThePlanMoves(t *testing.T) {
	t.Parallel()
	r := seedTreeMoves(t,
		stagedMember{lineIssue("LEGION-770", "LEGION-770", "in_progress", phase.Reviewing, "A"), neverStaged},
		stagedMember{childIssue("LEGION-771", "LEGION-770", "LEGION-770", "B"), neverStaged},
		stagedMember{childIssue("LEGION-772", "LEGION-771", "LEGION-770", "C"), neverStaged},
		stagedMember{childIssue("LEGION-773", "LEGION-770", "LEGION-770", "D"), importAccepted},
		stagedMember{lineIssue("LEGION-780", "LEGION-780", "in_progress", phase.Reviewing, "E"), importAccepted},
		stagedMember{childIssue("LEGION-781", "LEGION-780", "LEGION-780", "F"), importStaged},
		stagedMember{childIssue("LEGION-782", "LEGION-781", "LEGION-780", "G"), neverStaged},
	)
	views := r.views(t)
	var plans, moved, workers, turns int
	for _, m := range r.members {
		whole, issueRecord := views["Project"][m.issue.Key], views["ProjectIssue"][m.issue.Key]
		if whole.Key != m.issue.Key || issueRecord.Key != m.issue.Key {
			t.Fatalf("a route shows no issue %s: the state %q, the record %q", m.issue.Key, whole.Key, issueRecord.Key)
		}
		inState, inRecord := shownMovesOf(whole), shownMovesOf(issueRecord)
		if !reflect.DeepEqual(inRecord, inState) {
			t.Errorf("the record of %s (%s, tree %s) shows the plan moves %s,\nwant its entry in the whole state %s",
				m.issue.Key, m.stage, m.issue.Tree, inRecord, inState)
		}
		if markedImported(whole) != markedImported(issueRecord) {
			t.Errorf("the record of %s marks it imported = %t, its entry in the whole state %t", m.issue.Key, markedImported(issueRecord), markedImported(whole))
		}
		if m.issue.Key == m.issue.Tree {
			continue
		}
		if inState.Plan != nil {
			plans++
		}
		for _, task := range inState.Tasks {
			if task.LastMovedAt != "" {
				moved++
			}
			if task.WorkerState != "" {
				workers++
			}
			if task.WorkerInTurn != nil {
				turns++
			}
		}
	}
	if plans == 0 || moved == 0 || workers == 0 || turns == 0 {
		t.Fatalf("the members below a root show %d plans, %d movements, %d worker states and %d turns: the comparison says nothing of one of them",
			plans, moved, workers, turns)
	}
}
