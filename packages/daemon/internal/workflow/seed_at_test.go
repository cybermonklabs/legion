package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedAt writes issue standing at at, as the workflow leaves an issue there, in one transaction:
// the one seed of where an issue stands in this package's tests, since the copy of its phase and
// hold is computed from the rows (derivedStanding) and no test writes it beside them. It writes:
//   - the issue (record.Store.PutIssue), with its own state (record.Issue.OwnState) for admitted,
//     awaiting_person (a root at admitted that waits on a person, issue.Awaiting), verifying and
//     done;
//   - for a phase of today's line (phase.Order), a hold from one (issue.Hold) or a wait on children
//     at one (issue.ChildrenWait.Start), the plan of one task, default, on today's line
//     (record.TodaysSteps, as the default plan of a project that names no steps), its task at the
//     place of that phase (record.PlaceOn) running, held for the hold's reason or stopped, and for
//     verifying that task done at its merge;
//   - the ended run of each place before the task's place, under the claim the daemon's start of
//     that place names (stepClaim, the owner's own claim at the owner's acceptance), so the run a
//     claim ran last says what phase its late report is of (record.Store.RunPhase);
//   - and the copy of its phase and hold through record.Store.PutStanding, at the standing the one
//     function computes from those rows, with the waits on a person and on children beside it.
//
// Admitted, awaiting_person and done write no plan rows: a generation that has not started, or that
// was parked at done, has none. An issue seedAt stood on today's plan stands anew where a later
// seedAt of it says, its task moved there and the runs before it that are missing written. A test
// that seeds plan rows of its own (a line of other steps, a plan of several tasks, a step of a role
// the deployment defines) seeds them first and calls seedAt last, which then writes the copy alone.
// A phase the rows cannot put the issue at fails the test, so a working phase with no plan rows is
// never written.
func seedAt(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) {
	t.Helper()
	issue.OwnState = ownStateOf(at)
	if at == phase.AwaitingPerson {
		issue.OwnState = record.IssueAdmitted
	}
	var wantHold *record.Hold
	if at == phase.Held && issue.Hold != nil {
		wantHold = &record.Hold{From: issue.Hold.From, Reason: issue.Hold.Reason}
	}
	stands := func(got phase.Phase, hold *record.Hold) bool {
		if got != at || (hold == nil) != (wantHold == nil) {
			return false
		}
		return hold == nil || hold.From == wantHold.From && hold.Reason == wantHold.Reason
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		// The plan rows need the issue first. A new issue is written with no wait on a person or on
		// children, which the copy's write writes beside the phase they stand at: the record's shape
		// checks hold each wait to the phase the copy names (issues_awaiting_shape,
		// issues_children_wait_shape). An issue the test wrote already is written once, with its copy.
		known, err := records.Issue(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if known == nil {
			first := issue
			first.Awaiting, first.ChildrenWait = nil, nil
			if err := records.PutIssue(ctx, tx, first); err != nil {
				return err
			}
		}
		stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if got, hold := derivedStanding(issue, walksOf(issue.Key, stored)); !stands(got, hold) && (stored == nil || onTodaysPlan(stored)) {
			place, err := seededStanding(issue, at)
			if err != nil {
				return err
			}
			if place.planned || stored != nil {
				if err := seedTodaysTask(t, tx, records, issue, stored == nil, place); err != nil {
					return err
				}
				if stored, err = records.Plan(ctx, tx, issue.Key, issue.Generation); err != nil {
					return err
				}
			}
		}
		got, hold := derivedStanding(issue, walksOf(issue.Key, stored))
		if !stands(got, hold) {
			return fmt.Errorf("seed %s at %s, hold %+v: its rows put it at %s, hold %+v", issue.Key, at, wantHold, got, hold)
		}
		return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: got, Hold: hold})
	})
}

// standAsRows writes the copy of key's phase and hold where the rows put it now (derivedStanding
// over the plan of its generation and its own states), through record.Store.PutStanding, as the
// workflow's write of a fact that changed those rows would: the last write of a seed helper that
// writes plan rows of its own after its issue, so the copy every reader of the record reads names
// where those rows put the issue, and never a phase the test named beside them. seedAt writes it
// for the rows it writes.
func standAsRows(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("stand %s where its rows put it: %v", key, err)
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		at, hold := derivedStanding(*issue, walksOf(key, stored))
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: at, Hold: hold})
	})
}

// onTodaysPlan says whether stored is the plan seedAt stands an issue on: the default plan's one
// task, default, which a later seedAt of the issue moves where it says.
func onTodaysPlan(stored *record.StoredPlan) bool {
	return stored.Version.Source == record.PlanSourceDefault && len(stored.Tasks) == 1 && stored.Tasks[0].Task == plan.DefaultTask
}

// seedStanding is where seedAt puts the task of today's plan: whether a generation with no plan
// rows takes them, the place of the task on today's line, its state, the reason of its hold, and the
// phases of the places before it, whose runs it ends.
type seedStanding struct {
	planned bool
	place   record.TaskPlace
	state   record.TaskState
	reason  record.HoldReason
	before  []phase.Phase
}

// seededStanding is where seedAt puts issue's task for at (seedStanding), refusing a phase today's
// line holds no place for, and a hold or a wait on children or on a person issue does not carry.
// Admitted and awaiting_person stand the task waiting at no act, and done stands it done at its
// merge; a generation with no plan rows takes none for them.
func seededStanding(issue record.Issue, at phase.Phase) (seedStanding, error) {
	from, state := at, record.TaskRunning
	var reason record.HoldReason
	switch at {
	case phase.AwaitingPerson:
		if issue.Awaiting == nil {
			return seedStanding{}, fmt.Errorf("seed %s at awaiting_person: the issue waits on no person (Awaiting)", issue.Key)
		}
		return seedStanding{state: record.TaskWaiting}, nil
	case phase.Admitted:
		return seedStanding{state: record.TaskWaiting}, nil
	case phase.Done:
		merge, _ := record.PlaceOn(phase.Order, phase.Merging)
		return seedStanding{place: merge, state: record.TaskDone, before: phase.Order}, nil
	case phase.Verifying:
		from, state = phase.Merging, record.TaskDone
	case phase.Held:
		if issue.Hold == nil {
			return seedStanding{}, fmt.Errorf("seed %s at held: the issue carries no hold", issue.Key)
		}
		from, state, reason = issue.Hold.From, record.TaskHeld, issue.Hold.Reason
		if reason == record.HoldTaskStopped {
			state = record.TaskStopped
		}
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			return seedStanding{}, fmt.Errorf("seed %s at awaiting_children: the issue waits on no children (ChildrenWait)", issue.Key)
		}
		from = issue.ChildrenWait.Start
	}
	place, ok := record.PlaceOn(phase.Order, from)
	if !ok {
		return seedStanding{}, fmt.Errorf("seed %s at %s: today's line holds no place of %s; seed the plan rows of a line that does first", issue.Key, at, from)
	}
	var before []phase.Phase
	for i, p := range phase.Order {
		if p == from {
			before = phase.Order[:i]
			if state == record.TaskDone {
				before = phase.Order[:i+1]
			}
			break
		}
	}
	return seedStanding{planned: true, place: place, state: state, reason: reason, before: before}, nil
}

// seedTodaysTask stands the task default of issue's run as s says, in tx: where fresh, it first
// writes the plan of a run whose owner gave none (seedDefaultPlan's rows, its steps
// record.TodaysSteps), the task waiting at no act. It moves the task to its place (MoveTask), holds
// or stops it there (HoldTask, StopTask), and writes the ended run of each place of today's line
// before it that has none, as the daemon's start and the move off each place leave them (startStep,
// endRun): its claim is the one the start of the role that works the place names (stepClaim,
// record.TodaysRole). An issue key that names no claims keeps no runs (recordsSteps).
func seedTodaysTask(t *testing.T, tx pgx.Tx, records *record.Postgres, issue record.Issue, fresh bool, s seedStanding) error {
	t.Helper()
	ctx, key, generation := t.Context(), issue.Key, issue.Generation
	if fresh {
		version := record.PlanVersion{Issue: key, Generation: generation, Version: 0, Source: record.PlanSourceDefault, GivenAt: stepClock}
		task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
			StepsByDefault: true, State: record.TaskWaiting}
		steps := make([]record.PlanStep, len(record.TodaysSteps))
		for i, step := range record.TodaysSteps {
			step.Issue, step.Generation = key, generation
			steps[i] = step
		}
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
	}
	state := s.state
	if state == record.TaskHeld || state == record.TaskStopped {
		state = record.TaskRunning
	}
	if err := records.MoveTask(ctx, tx, key, generation, plan.DefaultTask, s.place, state); err != nil {
		return err
	}
	switch s.state {
	case record.TaskHeld:
		if err := records.HoldTask(ctx, tx, key, generation, plan.DefaultTask, s.reason); err != nil {
			return err
		}
	case record.TaskStopped:
		if err := records.StopTask(ctx, tx, key, generation, plan.DefaultTask, "stopped by its owner"); err != nil {
			return err
		}
	}
	if !recordsSteps(issue) {
		return nil
	}
	for _, p := range s.before {
		place, _ := record.PlaceOn(phase.Order, p)
		var ran bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from step_starts where issue = $1 and generation = $2 and task = $3
			and kind = $4 and place = $5)`, key, int64(generation), plan.DefaultTask, place.Kind, place.Position).Scan(&ran); err != nil {
			return fmt.Errorf("read whether %s ran at %s: %w", key, p, err)
		}
		if ran {
			continue
		}
		token, err := stepClaim(issue, key, record.TodaysRole(p))
		if err != nil {
			return fmt.Errorf("seed the run of %s at %s: %w", key, p, err)
		}
		run, err := records.StartRun(ctx, tx, key, place.StepPlace(plan.DefaultTask), record.RunStart{Claim: token, Generation: generation,
			StartedAt: stepClock, Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: plan.DefaultTask, Step: place.Position, Kind: place.Kind, Agent: string(token), Generation: generation, StartedAt: &stepClock}
			}})
		if err != nil {
			return err
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
			return err
		}
	}
	return nil
}
