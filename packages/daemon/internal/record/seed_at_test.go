package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
)

func seedAt(t *testing.T, tx pgx.Tx, issue Issue, at phase.Phase) Issue {
	t.Helper()
	ctx := context.Background()
	records := NewStore()
	s, err := seedStandingAt(issue, at)
	if err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	if s.planned && issue.Generation == 0 {
		t.Fatalf("seed %s at %s: it stands at generation 0, where no admission leaves an issue that stands on plan rows: "+
			"admission records an issue at generation 1, and the store holds no run of generation 0 (step_starts_generation_check); "+
			"seed it at generation 1 or more", issue.Key, at)
	}
	issue.OwnState, issue.Hold = s.own, s.hold
	if issue, err = seedTasks(ctx, tx, records, issue, at, s); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	if err := records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: at, Hold: s.hold}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	written, err := records.Issue(ctx, tx, issue.Key)
	if err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	if written == nil {
		t.Fatalf("seed %s at %s: the store reads no such issue after its write", issue.Key, at)
	}
	return *written
}

func seedEntry(t *testing.T, tx pgx.Tx, key string, role claim.Role, entry RunEntry, raisedAt time.Time) Run {
	t.Helper()
	run, err := seedEntryRun(context.Background(), tx, NewStore(), key, role, entry, raisedAt)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func seedEntryRun(ctx context.Context, tx pgx.Tx, records Store, key string, role claim.Role, entry RunEntry, raisedAt time.Time) (Run, error) {
	describe := fmt.Sprintf("seed entry %d of %s's %s", entry.Entry, key, role)
	switch {
	case role == claim.RoleArchitect:
		return Run{}, fmt.Errorf("%s: the architect runs no step, and its entry is its phases row's", describe)
	case entry.Entry < 1:
		return Run{}, fmt.Errorf("%s: an entry below 1 is no raise", describe)
	case !claim.IsIssueKey(key):
		return Run{}, fmt.Errorf("%s: %s is no issue key, and its task has no runs", describe, key)
	}
	if raisedAt.IsZero() {
		raisedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	issue, err := records.Issue(ctx, tx, key)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if issue == nil {
		return Run{}, fmt.Errorf("%s: the store holds no such issue", describe)
	}
	open, err := records.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	for _, run := range open {
		if run.Role != role || run.Ref.Generation() != issue.Generation {
			continue
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return Run{}, fmt.Errorf("%s: %w", describe, err)
		}
		place := TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}
		started, err := seedStartEntryRun(ctx, tx, records, run.Ref.Task(), place, run.Claim, run.Kept, entry, raisedAt)
		if err != nil {
			return Run{}, fmt.Errorf("%s: %w", describe, err)
		}
		return started, nil
	}
	stored, err := records.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if stored == nil || len(stored.Tasks) == 0 {
		return Run{}, fmt.Errorf("%s: it works no open run, and the issue holds no plan rows at generation %d", describe, issue.Generation)
	}
	task := stored.Tasks[0]
	steps := stored.Steps[task.Task]
	merging, merges := stored.MergingTask()
	place, placed := RunPlaceAt(role, task.Task, task.Place, steps, merges && merging == task.Task, StandsAtOf(issue.Phase, issue.Hold))
	if !placed {
		return Run{}, fmt.Errorf("%s: it works no open run, and task %s gives it no step", describe, task.Task)
	}
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(key)
	}
	tokens, err := claim.ProjectToken(project)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	token, err := claim.NewToken(tokens, key, role)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	latest, ran, err := records.LatestRun(ctx, tx, key, place)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if ran && latest.Mark == RunOpen {
		if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
			return Run{}, fmt.Errorf("%s: %w", describe, err)
		}
	}
	step, _ := StepAt(steps, TaskPlace{Kind: place.Kind, Position: place.Place})
	kept := StepRecord{Task: task.Task, Step: place.Place, Kind: place.Kind, Role: string(role), Type: string(step.Type), Agent: string(token)}
	started, err := seedStartEntryRun(ctx, tx, records, task.ID, TaskPlace{Kind: place.Kind, Position: place.Place}, token, kept, entry, raisedAt)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	ended, _, err := records.EndRun(ctx, tx, started.Ref, "")
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return ended, nil
}

func seedStartEntryRun(ctx context.Context, tx pgx.Tx, records Store, task TaskID, place TaskPlace, token claim.Token,
	kept StepRecord, entry RunEntry, at time.Time,
) (Run, error) {
	return records.StartRun(ctx, tx, task, place, RunStart{Claim: token, StartedAt: at, Entry: entry,
		Record: func(ref StepRef) StepRecord {
			kept.ID, kept.Generation, kept.StartedAt = seedStepID(task.Issue(), task.Generation(), ref.Place(), ref.Starts()), task.Generation(), &at
			return kept
		}})
}

type seedPlaceRun int

const (
	seedNoRun seedPlaceRun = iota
	seedOpenRun
	seedEndedRun
)

type seedStanding struct {
	from    phase.Phase
	state   TaskState
	reason  HoldReason
	run     seedPlaceRun
	own     IssueState
	hold    *Hold
	planned bool
}

func seedStandingAt(issue Issue, at phase.Phase) (seedStanding, error) {
	if issue.Awaiting != nil && at != phase.AwaitingPerson {
		return seedStanding{}, errors.New("it waits on a person (Awaiting), which stands it in awaiting_person, and the record holds that wait in no other phase")
	}
	var s seedStanding
	switch at {
	case phase.Admitted:
		return seedStanding{state: TaskWaiting, own: IssueAdmitted}, nil
	case phase.AwaitingPerson:
		if issue.Awaiting == nil {
			return seedStanding{}, errors.New("it names no wait on a person (Awaiting), and only that wait stands an issue there")
		}
		return seedStanding{state: TaskWaiting, own: IssueAdmitted}, nil
	case phase.Done:
		return seedStanding{from: phase.Merging, state: TaskDone, run: seedEndedRun, own: IssueDone}, nil
	case phase.Verifying:
		return seedStanding{from: phase.Merging, state: TaskDone, run: seedEndedRun, own: IssueVerifying, planned: true}, nil
	case phase.Held:
		if issue.Hold == nil {
			return seedStanding{}, errors.New("it names no hold (Hold)")
		}
		if issue.Hold.Reason == HoldForChildren {
			return seedStanding{}, errors.New("it is held for its children (record.HoldForChildren), a hold only an earlier release wrote, which store migration 20261223231252_obsolete_holds releases")
		}
		if issue.Hold.From == phase.Admitted && issue.Hold.Reason == HoldTaskStopped {
			return seedStanding{state: TaskStopped, run: seedNoRun, own: IssueAdmitted, hold: issue.Hold, planned: true}, nil
		}
		s = seedStanding{from: issue.Hold.From, state: TaskHeld, reason: issue.Hold.Reason, run: seedOpenRun, hold: issue.Hold, planned: true}
		if issue.Hold.Reason == HoldTaskStopped {
			s.state, s.reason, s.run = TaskStopped, "", seedEndedRun
		}
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			return seedStanding{}, errors.New("it names no wait on its children (ChildrenWait)")
		}
		s = seedStanding{from: issue.ChildrenWait.Start, state: TaskRunning, run: seedNoRun, planned: true}
	default:
		s = seedStanding{from: at, state: TaskRunning, run: seedOpenRun, planned: true}
	}
	if s.from != phase.Step && !slices.Contains(phase.Order, s.from) {
		return seedStanding{}, fmt.Errorf("%q is no phase a place of a task's line stands in", s.from)
	}
	return s, nil
}

func seedTasks(ctx context.Context, tx pgx.Tx, records Store, issue Issue, at phase.Phase, s seedStanding) (Issue, error) {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return issue, err
	}
	if stored == nil && s.planned {
		if s.from == phase.Step {
			return issue, errors.New("today's line holds no step of a role the issue's plan defines: write the plan whose step stands at step first, then seed the issue over it")
		}
		if stored, err = seedDefaultPlan(ctx, tx, records, issue); err != nil {
			return issue, err
		}
	}
	if issue, err = seedOwnedWait(issue, stored, at); err != nil || stored == nil {
		return issue, err
	}
	if len(stored.Tasks) == 1 {
		return issue, seedTask(ctx, tx, records, issue, stored, s)
	}
	if s.state != TaskDone {
		return issue, nil
	}
	merging, _ := stored.MergingTask()
	for _, task := range stored.Tasks {
		if task.State == TaskDone || task.State == TaskLeft {
			continue
		}
		place := task.Place
		if task.Task == merging {
			place = TaskPlace{Kind: PlaceMerge}
		}
		if err := records.MoveTask(ctx, tx, task.ID, place, TaskDone); err != nil {
			return issue, err
		}
	}
	_, err = seedEndOpenRuns(ctx, tx, records, issue, StepPlace{})
	return issue, err
}

func seedOwnedWait(issue Issue, stored *StoredPlan, at phase.Phase) (Issue, error) {
	wait := issue.ChildrenWait
	switch {
	case wait == nil:
		return issue, nil
	case stored == nil:
		return issue, errors.New("it waits on its children (ChildrenWait), and a wait holds the start of a task of the plan, of which its generation holds none")
	case len(stored.Tasks) > 1:
		if wait.Owner == (TaskID{}) {
			return issue, errors.New("its wait on its children (ChildrenWait) names no task of its plan of several tasks as its owner: read the owner with TaskOf")
		}
		return issue, nil
	case at != phase.AwaitingChildren:
		return issue, errors.New("it waits on its children (ChildrenWait), which holds the start of the one task of its plan, and that stands it in awaiting_children alone")
	}
	if wait.Owner == (TaskID{}) {
		owned := *wait
		owned.Owner = stored.Tasks[0].ID
		issue.SetChildrenWait(&owned)
	}
	return issue, nil
}

func seedTask(ctx context.Context, tx pgx.Tx, records Store, issue Issue, stored *StoredPlan, s seedStanding) error {
	task := stored.Tasks[0]
	steps := stored.Steps[task.Task]
	merging, _ := stored.MergingTask()
	merges := task.Task == merging
	var place TaskPlace
	if s.from != "" {
		line := Line(steps, merges)
		var ok bool
		if place, ok = PlaceOn(line, s.from); !ok {
			return fmt.Errorf("the line %v of task %s holds no place of %s", line, task.Task, s.from)
		}
	}
	if task.Place == place && task.State == s.state && task.HoldReason == s.reason {
		var keep StepPlace
		if s.run == seedOpenRun {
			keep = place.StepPlace(task.Task)
		}
		_, err := seedEndOpenRuns(ctx, tx, records, issue, keep)
		return err
	}
	moved := s.state
	if moved == TaskHeld || moved == TaskStopped {
		moved = TaskRunning
		if !place.Started() {
			moved = TaskWaiting
		}
	}
	if task.Place != place || task.State != moved {
		if err := records.MoveTask(ctx, tx, task.ID, place, moved); err != nil {
			return err
		}
	}
	if place.Started() {
		if _, err := records.AssignTaskBranch(ctx, tx, task.ID); err != nil {
			return err
		}
	}
	switch s.state {
	case TaskHeld:
		if err := seedHeldTask(ctx, tx, task.ID, s.reason); err != nil {
			return err
		}
	case TaskStopped:
		if err := records.StopTask(ctx, tx, task.ID, "task "+task.Task+" of "+issue.Key+" was stopped by its owner"); err != nil {
			return err
		}
	}
	return seedRuns(ctx, tx, records, issue, task.ID, steps, merges, place, s)
}

func seedRuns(ctx context.Context, tx pgx.Tx, records Store, issue Issue, task TaskID, steps []PlanStep, merges bool,
	place TaskPlace, s seedStanding,
) error {
	if !claim.IsIssueKey(issue.Key) {
		return nil
	}
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	tokens, err := claim.ProjectToken(project)
	if err != nil {
		return err
	}
	var keep StepPlace
	if s.run == seedOpenRun {
		keep = place.StepPlace(task.String())
	}
	kept, err := seedEndOpenRuns(ctx, tx, records, issue, keep)
	if err != nil {
		return err
	}
	places := make([]TaskPlace, 0, len(steps)+2)
	for i := range steps {
		places = append(places, TaskPlace{Kind: PlaceStep, Position: i + 1})
	}
	if merges {
		places = append(places, TaskPlace{Kind: PlaceRetro}, TaskPlace{Kind: PlaceMerge})
	}
	first := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Duration(len(places)) * time.Minute)
	for i, at := range places {
		started := first.Add(time.Duration(i) * time.Minute)
		switch {
		case at.Rank() < place.Rank(), s.state == TaskDone, at == place && s.run == seedEndedRun:
			if err := seedEndedRunAt(ctx, tx, records, issue, tokens, task, steps, at, started); err != nil {
				return err
			}
		case at == place && s.run == seedOpenRun && !kept:
			if _, err := seedStartRun(ctx, tx, records, issue, tokens, task, steps, at, started, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func seedEndOpenRuns(ctx context.Context, tx pgx.Tx, records Store, issue Issue, keep StepPlace) (bool, error) {
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return false, err
	}
	kept := false
	for _, run := range open {
		if run.Ref.Generation() != issue.Generation {
			continue
		}
		if keep != (StepPlace{}) && run.Ref.Place() == keep {
			kept = true
			continue
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return false, err
		}
	}
	return kept, nil
}

func seedEndedRunAt(ctx context.Context, tx pgx.Tx, records Store, issue Issue, tokens string, task TaskID, steps []PlanStep,
	place TaskPlace, started time.Time,
) error {
	latest, ran, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.String()))
	if err != nil || ran && latest.Ref.Generation() == issue.Generation {
		return err
	}
	run, err := seedStartRun(ctx, tx, records, issue, tokens, task, steps, place, started, &latest)
	if err != nil {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}

func seedStartRun(ctx context.Context, tx pgx.Tx, records Store, issue Issue, tokens string, task TaskID, steps []PlanStep,
	place TaskPlace, started time.Time, latest *Run,
) (Run, error) {
	step, _ := StepAt(steps, place)
	role := PlaceRole(place.Kind, step)
	token, err := claim.NewToken(tokens, issue.Key, role)
	if err != nil {
		return Run{}, fmt.Errorf("the run of %s %s/%s/%d: %w", issue.Key, task, place.Kind, place.Position, err)
	}
	at := place.StepPlace(task.String())
	if latest == nil {
		read, _, err := records.LatestRun(ctx, tx, issue.Key, at)
		if err != nil {
			return Run{}, err
		}
		latest = &read
	}
	if latest.Mark == RunOpen {
		if _, _, err := records.EndRun(ctx, tx, latest.Ref, ""); err != nil {
			return Run{}, err
		}
	}
	return records.StartRun(ctx, tx, task, place, RunStart{Claim: token, StartedAt: started,
		Record: func(ref StepRef) StepRecord {
			kept := StepRecord{ID: seedStepID(task.Issue(), task.Generation(), at, ref.Starts()), Task: task.String(), Step: place.Position, Kind: place.Kind,
				Role: string(role), Type: string(step.Type), Agent: string(token), Generation: task.Generation(), StartedAt: &started}
			if place.Kind == PlaceStep {
				kept.Role = step.Role
			}
			return kept
		}})
}

func seedDefaultPlan(ctx context.Context, tx pgx.Tx, records Store, issue Issue) (*StoredPlan, error) {
	steps := slices.Clone(TodaysSteps)
	for i := range steps {
		steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
	}
	version := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: PlanSourceDefault,
		GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	task := PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: TaskWaiting}
	if err := records.PutPlan(ctx, tx, version, []PlanTask{task}, NameAgents(nil, nil, nil, steps)); err != nil {
		return nil, err
	}
	return records.Plan(ctx, tx, issue.Key, issue.Generation)
}

var seedRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

func seedStepID(issue string, generation uint64, place StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(seedRecordNamespace, []byte(name)).String()
}
