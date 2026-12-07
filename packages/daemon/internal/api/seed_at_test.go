package api

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedLine is the line of the task default of a seeded issue: today's steps (record.TodaysSteps),
// then the retro and the merge of the task that merges, phase.Order.
var seedLine = record.Line(record.TodaysSteps, true)

// seedAt is this package's one seed of an issue standing at at (seedAtIn), in a transaction of
// its own. Every seed of a recorded issue goes through it, so no test stands an issue at a phase
// its runs, its plan rows and its own states do not put it at (workflow's derivedStanding).
func seedAt(t *testing.T, pool store.TxPool, issue record.Issue, at phase.Phase) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return seedAtIn(ctx, tx, issue, at)
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
}

// seedAtIn writes issue standing at at in tx, as the workflow's moves would have left it there,
// so the one function of where it stands (workflow's derivedStanding) puts it at at:
//   - its own state (record.Issue.OwnState): admitted at admitted and at awaiting_person, which
//     stands over admitted with the wait issue carries (Awaiting); verifying; done; none at every
//     other phase;
//   - where issue's generation has no plan rows, the default plan of one task (plan.DefaultTask)
//     on today's steps (record.TodaysSteps), as the workflow's first step writes it (workflow's
//     defaultRows), at every phase but admitted and awaiting_person, before which no step ran;
//   - where the generation's plan is that default plan, its task standing at at: running at the
//     place of at; held at the place its hold is from (issue.Hold), or stopped there for a hold
//     of a stop (record.HoldTaskStopped); running at the start issue's wait on its children holds
//     (issue.ChildrenWait); done at its merge in verifying and done; waiting at no act at admitted
//     and awaiting_person;
//   - and its runs, each under the claim of the role that works its place: the run of each place
//     before the task's ended, and the run of the task's own place open, as the start into it
//     leaves it (workflow's startStep) and a hold keeps it, ended where a stop ended it, and none
//     where the wait on children holds that start; every other open run of the task ended;
//   - the copy of its phase and hold (record.Store.PutStanding): at at, with issue.Hold where at
//     is held and no hold elsewhere.
//
// A generation whose plan rows the test wrote itself keeps them and its runs: the test writes
// those rows first, and the seed writes the issue, its own state and its copy over them.
func seedAtIn(ctx context.Context, tx pgx.Tx, issue record.Issue, at phase.Phase) error {
	stands, err := seededStanding(issue, at)
	if err != nil {
		return fmt.Errorf("seed %s at %s: %w", issue.Key, at, err)
	}
	issue.Phase, issue.Hold, issue.OwnState = at, stands.hold, stands.own
	records := record.NewStore()
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	if stored == nil && stands.planned {
		if err := seedDefaultPlan(ctx, tx, records, issue); err != nil {
			return err
		}
	}
	if (stored == nil && stands.planned) || seededPlan(stored) {
		if err := seedTask(ctx, tx, records, issue, stands); err != nil {
			return err
		}
		if err := seedRuns(ctx, tx, records, issue, stands); err != nil {
			return err
		}
	}
	return records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: stands.hold})
}

// SeedAtIn is seedAtIn for this package's external tests (package api_test), so they seed their
// issues through the same one helper.
var SeedAtIn = seedAtIn

// seedRun is what a seeded run of the place at the index of seedLine is: open, ended, or none.
type seedRun int

const (
	seedNoRun seedRun = iota
	seedRunOpen
	seedRunEnded
)

// seedStanding is where seedAtIn stands an issue at a phase: the task default's place and state,
// a held task's hold reason, the index on seedLine of the place the task stands at (every place
// before it has run), the run of that place, the issue's own state, the hold of its copy, and
// whether a working phase needs plan rows to stand at.
type seedStanding struct {
	place   record.TaskPlace
	state   record.TaskState
	reason  record.HoldReason
	index   int
	run     seedRun
	own     record.IssueState
	hold    *record.Hold
	planned bool
}

// seededStanding is where issue at at stands (seedStanding), or why it cannot stand there.
func seededStanding(issue record.Issue, at phase.Phase) (seedStanding, error) {
	switch at {
	case phase.Admitted:
		return seedStanding{state: record.TaskWaiting, index: -1, own: record.IssueAdmitted}, nil
	case phase.AwaitingPerson:
		if issue.Awaiting == nil {
			return seedStanding{}, fmt.Errorf("an issue in awaiting_person waits on a person: the seed names no wait (Awaiting)")
		}
		return seedStanding{state: record.TaskWaiting, index: -1, own: record.IssueAdmitted}, nil
	case phase.Verifying, phase.Done:
		own := record.IssueDone
		if at == phase.Verifying {
			own = record.IssueVerifying
		}
		return seedStanding{place: record.TaskPlace{Kind: record.PlaceMerge}, state: record.TaskDone, index: len(seedLine), own: own, planned: true}, nil
	case phase.Held:
		if issue.Hold == nil {
			return seedStanding{}, fmt.Errorf("a held issue holds a hold: the seed names none")
		}
		s, err := seedStandingOn(issue.Hold.From)
		if err != nil {
			return s, err
		}
		s.state, s.reason, s.hold, s.run = record.TaskHeld, issue.Hold.Reason, issue.Hold, seedRunOpen
		if issue.Hold.Reason == record.HoldTaskStopped {
			s.state, s.reason, s.run = record.TaskStopped, "", seedRunEnded
		}
		return s, nil
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			return seedStanding{}, fmt.Errorf("an issue in awaiting_children holds a wait on its children: the seed names none (ChildrenWait)")
		}
		s, err := seedStandingOn(issue.ChildrenWait.Start)
		if err != nil {
			return s, err
		}
		s.run = seedNoRun
		return s, nil
	}
	return seedStandingOn(at)
}

// seedStandingOn is the task default running at the place of p on seedLine, its run open, every
// place before it run.
func seedStandingOn(p phase.Phase) (seedStanding, error) {
	index := slices.Index(seedLine, p)
	place, ok := record.PlaceOn(seedLine, p)
	if index < 0 || !ok {
		return seedStanding{}, fmt.Errorf("today's line holds no place of %q: write the plan rows the test means first, then seed the issue over them", p)
	}
	return seedStanding{place: place, state: record.TaskRunning, index: index, run: seedRunOpen, planned: true}, nil
}

// seedDefaultPlan writes issue's generation the default plan of one task on today's steps, waiting
// at no act, as the workflow's first step writes the plan of a run no owner gave one
// (workflow's defaultRows).
func seedDefaultPlan(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue) error {
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault,
		GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := make([]record.PlanStep, len(record.TodaysSteps))
	for i, step := range record.TodaysSteps {
		step.Issue, step.Generation = issue.Key, issue.Generation
		steps[i] = step
	}
	return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, steps, nil))
}

// seededPlan says whether stored is the default plan of one task on today's steps, the plan
// seedDefaultPlan writes, whose task seedAtIn moves; a plan the test wrote itself is not.
func seededPlan(stored *record.StoredPlan) bool {
	if stored == nil || stored.Version.Source != record.PlanSourceDefault || len(stored.Tasks) != 1 || stored.Tasks[0].Task != plan.DefaultTask {
		return false
	}
	steps := stored.Steps[plan.DefaultTask]
	return slices.EqualFunc(steps, record.TodaysSteps, func(a, b record.PlanStep) bool { return a.Position == b.Position && a.Role == b.Role })
}

// seedTask stands the task default where s says.
func seedTask(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue, s seedStanding) error {
	state := s.state
	if state == record.TaskHeld || state == record.TaskStopped {
		state = record.TaskRunning
	}
	if err := records.MoveTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, s.place, state); err != nil {
		return err
	}
	switch s.state {
	case record.TaskHeld:
		return records.HoldTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, s.reason)
	case record.TaskStopped:
		return records.StopTask(ctx, tx, issue.Key, issue.Generation, plan.DefaultTask, "task default of "+issue.Key+" was stopped by its owner")
	}
	return nil
}

// seedRuns writes the runs of the task default where s says: each place before s.index ran, at
// the issue's generation, and ended; the place at s.index as s.run says; and every other open run
// of the task ended, as the start of a later step and a move back end them.
func seedRuns(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue, s seedStanding) error {
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	latest, err := records.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	for i, p := range seedLine {
		place, _ := record.PlaceOn(seedLine, p)
		at := place.StepPlace(plan.DefaultTask)
		keepsOpen := i == s.index && s.run == seedRunOpen
		kept := false
		for _, run := range open {
			if run.Ref.Place() != at {
				continue
			}
			if keepsOpen && run.Ref.Generation() == issue.Generation {
				kept = true
				continue
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref); err != nil {
				return err
			}
		}
		ran := slices.ContainsFunc(latest, func(run record.Run) bool {
			return run.Ref.Place() == at && run.Ref.Generation() == issue.Generation
		})
		switch {
		case i < s.index && !ran, i == s.index && s.run == seedRunEnded && !ran:
			if err := startSeededRun(ctx, tx, records, issue, at, i, true); err != nil {
				return err
			}
		case keepsOpen && !kept:
			if err := startSeededRun(ctx, tx, records, issue, at, i, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// startSeededRun starts the run of place at, the place at index i of seedLine, under the claim of
// the role that works it (record.PlaceRole: the issue's own architect at the owner's acceptance,
// record.OwnerClaim), as the daemon's start writes it (workflow's startStep), a minute after the
// run of the place before it, and ends it where ended says.
func startSeededRun(ctx context.Context, tx pgx.Tx, records *record.Postgres, issue record.Issue, at record.StepPlace, i int, ended bool) error {
	step, _ := record.StepAt(record.TodaysSteps, record.TaskPlace{Kind: at.Kind, Position: at.Place})
	role := record.PlaceRole(at.Kind, step)
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	token, err := claim.NewToken(project, issue.Key, role)
	if err != nil {
		return err
	}
	started := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Duration(len(seedLine)-i) * time.Minute)
	run, err := records.StartRun(ctx, tx, issue.Key, at, record.RunStart{Claim: token, Generation: issue.Generation, StartedAt: started,
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: workflow.StepID(issue.Key, issue.Generation, at, ref.Starts()), Task: at.Task, Step: at.Place, Kind: at.Kind,
				Role: string(role), Type: string(step.Type), Agent: string(token), Generation: issue.Generation, StartedAt: &started}
		}})
	if err != nil || !ended {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref)
	return err
}

// runPhaseOf is the phase a completion of token on key is of as the record reads it now: the
// phase of the run token runs, or last ran, at the issue's generation (record.Store.RunPhase), and
// whether it runs or ran one there.
func runPhaseOf(t *testing.T, h *harness, key string, token claim.Token) (phase.Phase, bool) {
	t.Helper()
	var at phase.Phase
	var ran bool
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		at, ran, err = records.RunPhase(ctx, tx, key, issue.Generation, token)
		return err
	}); err != nil {
		t.Fatalf("read the phase of %s's run on %s: %v", token, key, err)
	}
	return at, ran
}
