package workflow

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// taskRecordsAt keeps the round tests' report snapshots, but obtains every run identity from a
// real insert. Their phase-row entries describe the run to seed, not a second worker resolver. Its
// transaction stands in for a fact's, and is opened as the daemon opens one (runnerTx): a start a
// round test drives applies a workflow core event in it, which takes the project barrier
// (workflowcore's LockComposition), and the core refuses one in a transaction the runner did not
// open (treelock.ErrNotRunner).
func taskRecordsAt(t *testing.T, issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow) taskRecords {
	t.Helper()
	rows = slices.Clone(rows)
	slices.SortStableFunc(rows, func(a, b record.PhaseRow) int { return cmp.Compare(a.Entry, b.Entry) })
	tx, scoped := runnerTx(t, testpg.ForProject(migratedPool(t)))
	records := record.NewStore()
	kept := issue
	if kept.Tree == "" {
		kept.Tree = kept.Key
	}
	if kept.Repo == "" {
		kept.Repo, kept.GitHubRepo, kept.DefaultBranch = "acme/widgets", "acme/widgets", "main"
	}
	if kept.Status == "" {
		kept.Status = "in_progress"
	}
	if kept.Phase == "" && stored != nil {
		kept.Phase, kept.Hold = issuePhaseOfTasks(walksOf(kept.Key, stored))
	}
	if err := recordtest.WriteIssue(t.Context(), tx, records, kept); err != nil {
		t.Fatal(err)
	}
	var tasks []record.PlanTask
	steps := map[string][]record.PlanStep{}
	if stored != nil {
		tasks = slices.Clone(stored.Tasks)
		for task, line := range stored.Steps {
			steps[task] = slices.Clone(line)
		}
	}
	for _, row := range rows {
		if row.StepTask == "" {
			continue
		}
		if !slices.ContainsFunc(tasks, func(task record.PlanTask) bool { return task.Task == row.StepTask }) {
			tasks = append(tasks, record.PlanTask{Task: row.StepTask, State: record.TaskDone})
		}
		for position := len(steps[row.StepTask]) + 1; position <= row.StepPlace; position++ {
			steps[row.StepTask] = append(steps[row.StepTask], record.PlanStep{Task: row.StepTask, Position: position,
				Role: string(row.Role), Type: plan.BuiltinRoles()[string(row.Role)].Type, Agent: claim.Agent(row.Role)})
		}
		if stored == nil && row.Role == recordtest.LineRole(issue.Phase) {
			at := slices.IndexFunc(tasks, func(task record.PlanTask) bool { return task.Task == row.StepTask })
			tasks[at].State, tasks[at].Place = record.TaskRunning, stepPlace(row.StepPlace)
		}
	}
	var flat []record.PlanStep
	for i := range tasks {
		task := &tasks[i]
		task.Issue, task.Generation, task.PlanVersion, task.BlockText = kept.Key, kept.Generation, 1, "Work on "+task.Task
		if task.State == "" {
			task.State = record.TaskWaiting
		}
		for _, step := range steps[task.Task] {
			step.Issue, step.Generation = kept.Key, kept.Generation
			flat = append(flat, step)
		}
	}
	project, err := claim.ProjectToken(kept.Project)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(project, kept.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	version := record.PlanVersion{Issue: kept.Key, Generation: kept.Generation, Version: 1, ArtifactID: "round-plan",
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: stepClock}
	if err := records.PutPlan(t.Context(), tx, version, tasks, flat); err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if task.Branch != "" {
			if _, err := tx.Exec(t.Context(), `update plan_tasks set branch = $4 where issue = $1 and generation = $2 and task = $3`,
				kept.Key, int64(kept.Generation), task.Task, task.Branch); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i, row := range rows {
		row.Issue = kept.Key
		if err := records.PutPhase(t.Context(), tx, row); err != nil {
			t.Fatal(err)
		}
		if row.StepTask == "" {
			continue
		}
		kind := record.PlaceStep
		if row.StepPlace == 0 {
			kind = record.PlaceRetro
			if row.Role == claim.RoleMerger {
				kind = record.PlaceMerge
			}
		}
		place := record.TaskPlace{Kind: kind, Position: row.StepPlace}
		actual, err := records.Plan(t.Context(), tx, kept.Key, kept.Generation)
		if err != nil {
			t.Fatal(err)
		}
		task, found := actual.TaskOf(row.StepTask)
		if !found {
			t.Fatalf("the round fixture has no task %s", row.StepTask)
		}
		token := row.Claim
		if token == "" {
			step, planned := record.StepOfPlace(steps[row.StepTask], place)
			token, err = record.StepRunClaim(project, kept.Key, row.Role, step, planned)
			if err != nil {
				t.Fatal(err)
			}
		}
		at := row.EntryRaisedAt
		if at.IsZero() {
			at = stepClock.Add(time.Duration(i) * time.Minute)
		}
		previous, ran, err := records.LatestRun(t.Context(), tx, kept.Key, place.StepPlace(row.StepTask))
		if err != nil {
			t.Fatal(err)
		}
		if ran && previous.Mark == record.RunOpen {
			if _, _, err := records.EndRun(t.Context(), tx, previous.Ref, ""); err != nil {
				t.Fatal(err)
			}
		}
		step, _ := record.StepAt(steps[row.StepTask], place)
		run, err := records.StartRun(t.Context(), tx, task.ID, place, record.RunStart{Claim: token, StartedAt: at,
			Entry: record.RunEntry{Entry: row.Entry, Task: row.EntryTask}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: row.StepTask,
					Kind: kind, Step: row.StepPlace, Role: string(row.Role), Type: string(step.Type), Generation: kept.Generation, Agent: string(token), StartedAt: &at}
			}})
		if err != nil {
			t.Fatal(err)
		}
		if task.State != record.TaskRunning || task.Place != place {
			if _, _, err := records.EndRun(t.Context(), tx, run.Ref, ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	current, err := records.Plan(t.Context(), tx, kept.Key, kept.Generation)
	if err != nil {
		t.Fatal(err)
	}
	if stored != nil {
		// The current snapshot keeps the caller's line, not the historical report places.
		current.Steps = stored.Steps
	}
	rows, err = records.Phases(t.Context(), tx, kept.Key)
	if err != nil {
		t.Fatal(err)
	}
	return taskRecords{Store: records, tx: tx, scoped: scoped, issue: &issue, plan: current, rows: rows}
}

// errTestEnded rolls back the transaction runnerTx holds open once the test ends.
var errTestEnded = errors.New("the test ended")

// runnerTx opens a transaction of pool through the runner, as the daemon opens a fact's
// (store.TransactScoped under treelock.Exclusive: the pool's fact gate held exclusive, the project
// barrier taken exclusive), and holds it open until the test ends, when it rolls back: a round test
// writes its records in one transaction across many calls. It answers the transaction and the
// runner's context of it, which carries its commit scope and its held record. The runner's body
// waits on its own goroutine while the test uses the transaction, so no two goroutines use it at
// once.
func runnerTx(t *testing.T, pool store.TxPool) (pgx.Tx, context.Context) {
	t.Helper()
	type opened struct {
		ctx context.Context
		tx  pgx.Tx
	}
	open, done, finished := make(chan opened, 1), make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- store.TransactScoped(context.Background(), pool, "a round test's records", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			open <- opened{ctx: ctx, tx: tx}
			<-done
			return errTestEnded
		})
	}()
	select {
	case o := <-open:
		t.Cleanup(func() {
			close(done)
			if err := <-finished; !errors.Is(err, errTestEnded) {
				t.Errorf("the round test's records transaction ended with %v, want its rollback at the test's end", err)
			}
		})
		return o.tx, o.ctx
	case err := <-finished:
		t.Fatalf("open the round test's records transaction through the runner: %v", err)
		return nil, nil
	}
}
