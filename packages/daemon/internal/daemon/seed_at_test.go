package daemon

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedAt records issue standing at at, in a transaction of its own on pool, through the record's
// own store, and answers the issue as the store reads it back (seedIssueAt). It is the one seed of
// an issue at a phase in this package's tests: the phase of an issue is computed from its runs, its
// plan rows and its own states (workflow's derivedStanding), so a test that wants an issue at a
// working phase writes the rows that put it there, never a phase alone.
func seedAt(t testing.TB, pool store.TxPool, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	return seedAtWith(t, pool, record.NewStore(), issue, at)
}

// seedAtWith is seedAt through records, for a test whose store is not the record's own: a store
// scoped to a project, or one that marks the live records on commit (projectRecords).
func seedAtWith(t testing.TB, pool store.TxPool, records record.Store, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	return seedWith(t, pool, records, issue, at, false)
}

// seedStartedAtWith is seedAtWith with the run of the place issue stands at opened, as the start of
// that step opened it (seedStartedAt).
func seedStartedAtWith(t testing.TB, pool store.TxPool, records record.Store, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	return seedWith(t, pool, records, issue, at, true)
}

// seedWith is seedAtWith's and seedStartedAtWith's one transaction.
func seedWith(t testing.TB, pool store.TxPool, records record.Store, issue record.Issue, at phase.Phase, started bool) record.Issue {
	t.Helper()
	var seeded record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		seeded, err = seedStanding(ctx, tx, records, issue, at, started)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	return seeded
}

// seedPut is seedIssueAt at issue's own Phase, in the caller's transaction, for a seed that
// writes the issue beside other rows: a test that writes the issue's plan rows writes them first,
// so the seed finds its task where the plan puts it.
func seedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	_, err := seedIssueAt(ctx, tx, records, issue, issue.Phase)
	return err
}

// seedStartedPut is seedPut with the run of the place issue stands at opened (seedStartedAt).
func seedStartedPut(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) error {
	_, err := seedStartedAt(ctx, tx, records, issue, issue.Phase)
	return err
}

// seedIssueAt writes issue standing at at in tx, as the workflow's moves leave an issue there, and
// answers the issue as tx reads it back:
//   - its own state (record.Issue.OwnState) where at is admitted, verifying or done, and none at any
//     other phase;
//   - at a phase of a task's line, and at held (from issue.Hold.From) and awaiting_children (at the
//     start issue.ChildrenWait holds), a plan of one task, default, on today's line
//     (record.TodaysSteps), where the generation has no plan rows, its task running at the place of
//     that phase, held there for issue.Hold's reason or stopped there, and the run of each place
//     before that place, ended. A plan of one task the generation holds already, the test's own or
//     an earlier seed's, has that task moved there in the same way, and every open run of the task
//     at another place ended, so a test moves its issue by seeding it again; a task that stands
//     there already, in the state the seed names, is left as it stands, with its runs, which are the
//     test's. A plan of several tasks is the test's: its tasks stand where the test put them. The
//     run of the place itself is its start's, which the test writes, or seedStartedAt;
//   - at done and verifying, each task of the generation's plan done (the task that merges at its
//     merge, for verifying) and each open run of the generation ended;
//   - the issue through the workflow's one writer (workflow.Engine.WriteIssue), which writes the
//     copy of its phase and its hold where the one function puts it (record.Store.PutStanding).
//
// The seed is refused where the copy so written is not at (and, at held, issue.Hold's phase and
// reason): a state the workflow cannot write is no state a test seeds.
func seedIssueAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	return seedStanding(ctx, tx, records, issue, at, false)
}

// seedStartedAt is seedIssueAt with the run of the place the task stands at as its start leaves
// it, for a test whose start of that step, or whose delivery of its task, the workflow queued
// beside that run (workflow's startStep), such as a start row the test hands the outbox: the run
// opened, under the claim of the agent that works the place, where no run there is open, and at a
// stop the run ended, as the stop ends it. A wait on children and a hold for them hold the start
// of the place, so neither opens a run there.
func seedStartedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	return seedStanding(ctx, tx, records, issue, at, true)
}

// seedStanding is seedIssueAt and, where started, seedStartedAt.
func seedStanding(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase, started bool) (record.Issue, error) {
	issue.OwnState = seedOwnState(at)
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return record.Issue{}, err
	}
	switch at {
	case phase.Admitted, phase.AwaitingPerson:
	case phase.Done, phase.Verifying:
		if err := seedTasksDone(ctx, tx, records, issue, stored, at == phase.Verifying); err != nil {
			return record.Issue{}, err
		}
	default:
		if err := seedTaskAt(ctx, tx, records, issue, stored, at, started); err != nil {
			return record.Issue{}, err
		}
	}
	engine := workflow.New(records, workflow.Config{Project: issue.Project}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := engine.WriteIssue(ctx, tx, issue); err != nil {
		return record.Issue{}, err
	}
	written, err := records.Issue(ctx, tx, issue.Key)
	if err != nil {
		return record.Issue{}, err
	}
	if written == nil {
		return record.Issue{}, fmt.Errorf("the store reads no %s after its write", issue.Key)
	}
	held := at != phase.Held || written.Hold != nil && written.Hold.From == issue.Hold.From && written.Hold.Reason == issue.Hold.Reason
	if written.Phase != at || !held {
		return record.Issue{}, fmt.Errorf("its plan rows and its own states put it at %s with hold %+v, not at %s with hold %+v",
			written.Phase, written.Hold, at, issue.Hold)
	}
	return *written, nil
}

// seedOwnState is the issue's own state a seed at at writes: admitted, verifying and done are the
// issue's own, which no task row holds, and every other phase is none of them.
func seedOwnState(at phase.Phase) record.IssueState {
	switch at {
	case phase.Admitted:
		return record.IssueAdmitted
	case phase.Verifying:
		return record.IssueVerifying
	case phase.Done:
		return record.IssueDone
	}
	return record.IssueStateNone
}

// seedTaskAt stands the task of issue's plan, stored (nil for none, which writes the plan of one
// task on today's line), where a seed at at puts it (seedStanding), with its runs.
func seedTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, stored *record.StoredPlan, at phase.Phase, started bool) error {
	where := at
	switch at {
	case phase.Held:
		if issue.Hold == nil {
			return fmt.Errorf("a seed at held names no hold")
		}
		where = issue.Hold.From
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			return fmt.Errorf("a seed in awaiting_children names no wait on children")
		}
		where = issue.ChildrenWait.Start
	}
	state, reason := record.TaskRunning, record.HoldReason("")
	if at == phase.Held {
		state, reason = record.TaskHeld, issue.Hold.Reason
		if reason == record.HoldTaskStopped {
			state, reason = record.TaskStopped, ""
		}
	}
	fresh := stored == nil
	if fresh {
		if where == phase.Step {
			return fmt.Errorf("today's line holds no step of a role the deployment defines: the test writes the plan whose step stands at %s", where)
		}
		var err error
		if stored, err = putSeedPlan(ctx, tx, records, issue); err != nil {
			return err
		}
	}
	if len(stored.Tasks) != 1 {
		return nil
	}
	task := stored.Tasks[0]
	steps := stored.Steps[task.Task]
	merging, _ := stored.MergingTask()
	merges := task.Task == merging
	line := record.Line(steps, merges)
	place, ok := record.PlaceOn(line, where)
	if !ok {
		return fmt.Errorf("the line %v of task %s holds no place of %s", line, task.Task, where)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	here := place.StepPlace(task.Task)
	placed := !fresh && task.Place == place && task.State == state && task.HoldReason == reason
	if !placed {
		if task.Place != place || task.State != record.TaskRunning {
			if err := records.MoveTask(ctx, tx, issue.Key, issue.Generation, task.Task, place, record.TaskRunning); err != nil {
				return err
			}
		}
		for _, before := range seedPlaces(steps, merges) {
			if before.Rank() >= place.Rank() {
				break
			}
			_, ran, err := records.LatestRun(ctx, tx, issue.Key, before.StepPlace(task.Task))
			if err != nil {
				return err
			}
			if ran {
				continue
			}
			run, err := seedRun(ctx, tx, records, issue, project, task.Task, steps, before, false)
			if err != nil {
				return err
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
				return err
			}
		}
		if err := endSeedRuns(ctx, tx, records, issue, func(run record.Run) bool {
			return run.Ref.Task().String() == task.Task && run.Ref.Place() == here
		}); err != nil {
			return err
		}
	}
	if started && at != phase.AwaitingChildren && reason != record.HoldForChildren {
		if err := seedStartedRun(ctx, tx, records, issue, project, task.Task, steps, place, state == record.TaskStopped); err != nil {
			return err
		}
	}
	if placed {
		return nil
	}
	switch state {
	case record.TaskStopped:
		return records.StopTask(ctx, tx, issue.Key, issue.Generation, task.Task, "The test's seed stops the task here.")
	case record.TaskHeld:
		return records.HoldTask(ctx, tx, issue.Key, issue.Generation, task.Task, reason)
	}
	return nil
}

// seedStartedRun opens the run of place of task, a task of issue whose steps are steps, as the
// start of its step opens it (seedRun), where the generation holds no open run there; where
// stopped, the run of the place is ended instead, as the stop ends it, and opened first where the
// place has never run.
func seedStartedRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, project, task string, steps []record.PlanStep,
	place record.TaskPlace, stopped bool,
) error {
	here := place.StepPlace(task)
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	var running *record.Run
	for _, run := range open {
		if run.Ref.Generation() == issue.Generation && run.Ref.Task().String() == task && run.Ref.Place() == here {
			running = &run
			break
		}
	}
	if !stopped {
		if running != nil {
			return nil
		}
		_, err := seedRun(ctx, tx, records, issue, project, task, steps, place, true)
		return err
	}
	if running == nil {
		_, ran, err := records.LatestRun(ctx, tx, issue.Key, here)
		if err != nil || ran {
			return err
		}
		run, err := seedRun(ctx, tx, records, issue, project, task, steps, place, false)
		if err != nil {
			return err
		}
		running = &run
	}
	_, _, err = records.EndRun(ctx, tx, running.Ref)
	return err
}

// seedTasksDone moves each task of stored, issue's plan, to done where it stands, and the task that
// merges to done at its merge where verifying, as a close and the merge before a close wait leave
// them, and ends each open run of issue's generation. A run with no plan rows has no task to move.
func seedTasksDone(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, stored *record.StoredPlan, verifying bool) error {
	if stored == nil {
		return nil
	}
	merging, _ := stored.MergingTask()
	for _, task := range stored.Tasks {
		if task.State == record.TaskDone || task.State == record.TaskLeft {
			continue
		}
		place := task.Place
		if verifying && task.Task == merging {
			place = record.TaskPlace{Kind: record.PlaceMerge}
		}
		if err := records.MoveTask(ctx, tx, issue.Key, issue.Generation, task.Task, place, record.TaskDone); err != nil {
			return err
		}
	}
	return endSeedRuns(ctx, tx, records, issue, func(record.Run) bool { return false })
}

// endSeedRuns ends each open run of issue's generation that keep does not keep.
func endSeedRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, keep func(record.Run) bool) error {
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for _, run := range open {
		if run.Ref.Generation() != issue.Generation || keep(run) {
			continue
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
			return err
		}
	}
	return nil
}

// putSeedPlan writes the plan of one task a run whose owner gave none walks, as the first step of
// the run writes it (workflow's defaultRows): version 0 of the source default, the task default
// waiting at no act, whose block names no step, and today's steps (record.TodaysSteps), each named
// for its role (record.NameAgents); and answers it as the store reads it.
func putSeedPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) (*record.StoredPlan, error) {
	steps := make([]record.PlanStep, len(record.TodaysSteps))
	for i, step := range record.TodaysSteps {
		step.Issue, step.Generation = issue.Key, issue.Generation
		steps[i] = step
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: time.Now().UTC()}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, steps, nil)); err != nil {
		return nil, err
	}
	return records.Plan(ctx, tx, issue.Key, issue.Generation)
}

// seedPlaces is each place of a task whose steps are steps, in line order: each step from 1, then
// the retro and the merge where the task merges.
func seedPlaces(steps []record.PlanStep, merges bool) []record.TaskPlace {
	places := make([]record.TaskPlace, 0, len(steps)+2)
	for i := range steps {
		places = append(places, record.TaskPlace{Kind: record.PlaceStep, Position: i + 1})
	}
	if merges {
		places = append(places, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge})
	}
	return places
}

// seedRun opens the run of place of task, a task of issue whose steps are steps, as its start
// opens it (record.Store.StartRun), under the claim of the agent that works the place: the issue's
// own architect at the owner's acceptance, the step's agent at a step, the agent of the task's last
// step of the type implementation at the retro, and the merger at the merge, each named for its
// role where no stored name names it. The run a seed leaves open (raised) carries the entry its
// role's phases row names, where the issue holds one (record.PhaseRowOf), as the start that opened
// it raised both (workflow's enter); a run a seed ends raised none it reads.
func seedRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, project, task string, steps []record.PlanStep,
	place record.TaskPlace, raised bool,
) (record.Run, error) {
	step, _ := record.StepAt(steps, place)
	role := record.PlaceRole(place.Kind, step)
	var token claim.Token
	var err error
	if role == claim.RoleArchitect {
		token, err = claim.NewToken(project, issue.Key, claim.RoleArchitect)
	} else {
		token, err = claim.AgentToken(project, issue.Key, seedAgent(steps, place, step, role))
	}
	if err != nil {
		return record.Run{}, err
	}
	var entry record.RunEntry
	if raised {
		rows, err := records.Phases(ctx, tx, issue.Key)
		if err != nil {
			return record.Run{}, err
		}
		entry.Entry = record.PhaseRowOf(rows, role).Entry
	}
	at := place.StepPlace(task)
	return records.StartRun(ctx, tx, issue.Key, at, record.RunStart{Claim: token, Generation: issue.Generation, Entry: entry,
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, at, ref.Starts()), Task: task, Step: place.Position,
				Kind: place.Kind, Role: string(role), Type: string(step.Type), Agent: string(token), Generation: issue.Generation}
		}})
}

// raiseSeededEntries writes the entry of each open run of issues from the phases row of the role
// that works it (record.PhaseRow.Entry, the role pods.RunRoleSQL reads of a run), as the start
// that opened the run raised both in one transaction (workflow's enter): the step of a fixture
// that seeds its issues (seedStartedAt) before it writes their phases rows, which reference the
// issues.
func raiseSeededEntries(ctx context.Context, tx pgx.Tx, issues ...string) error {
	_, err := tx.Exec(ctx, `update step_starts r set entry = p.entry from phases p
		where r.run = 'open' and r.issue = any($1) and p.issue = r.issue and p.role = `+pods.RunRoleSQL("r"), issues)
	return err
}

// seedAgent is the name of the agent that works place, whose plan step is step and whose role is
// role (seedRun).
func seedAgent(steps []record.PlanStep, place record.TaskPlace, step record.PlanStep, role claim.Role) claim.Agent {
	switch place.Kind {
	case record.PlaceStep:
		if name := step.AgentName(); name != "" {
			return name
		}
	case record.PlaceRetro:
		for i := len(steps) - 1; i >= 0; i-- {
			if steps[i].Type != plan.TypeImplementation {
				continue
			}
			if name := steps[i].AgentName(); name != "" {
				return name
			}
			return claim.Agent(steps[i].Role)
		}
	}
	return claim.Agent(role)
}
