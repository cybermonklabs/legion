// Package recordtest is what a test outside record needs to seed the record: SeedAt writes an issue
// standing at a phase as the workflow leaves it there, through the rows where an issue stands is
// computed from, so no test writes a phase those rows do not put the issue at; SeedEntry writes the
// entry a phase worker stands on where the workflow keeps it, on the run whose start raised it.
package recordtest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Pool is what Seed opens its transaction on: a pgx pool, or the store's guarded pool
// (store.TxPool, which this package cannot import, since the store's own tests seed here).
type Pool interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// Seed is SeedAt through the record's own store (record.NewStore), in a transaction of its own on
// pool, for a test that seeds an issue beside no other write; it fails t where SeedAt refuses.
func Seed(t testing.TB, pool Pool, issue record.Issue, at phase.Phase) record.Issue {
	t.Helper()
	ctx := context.Background()
	var seeded record.Issue
	if err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{}, func(tx pgx.Tx) error {
		var err error
		seeded, err = SeedAt(ctx, tx, record.NewStore(), issue, at)
		return err
	}); err != nil {
		t.Fatalf("seed %s at %s: %v", issue.Key, at, err)
	}
	return seeded
}

// SeedAt writes issue standing at at in tx, through records, as the workflow's moves leave an issue
// there, and answers the issue as records reads it back. The daemon computes where an issue stands
// from its plan rows and its runs, its own state (record.Issue.OwnState), its wait on a person
// (Awaiting), its wait on its children (ChildrenWait) and its task's hold (workflow's
// derivedStanding), never from the copy of its phase (issues.phase), so SeedAt writes those rows:
//
//   - admitted, awaiting_person and done stand with no plan rows, on the issue's own state:
//     record.IssueAdmitted for admitted and for awaiting_person, which stands over admitted on the
//     wait on a person issue carries (Awaiting, which it requires), and record.IssueDone for done.
//   - verifying stands on the default plan, its task done at its merge, with the issue's own state
//     record.IssueVerifying.
//   - Every other phase (planning, implementing, testing, reviewing, accepting, retro, merging,
//     step, held and awaiting_children) stands on plan rows, with no state of the issue's own; but
//     a stop held from admitted, the stop of a task its owner stopped before its first act, keeps
//     record.IssueAdmitted, the state its admission wrote, since that stop moves no task and so
//     writes no state of the issue's own (workflow's stopTask).
//   - Where the generation has no plan rows and the phase stands on them, SeedAt writes the default
//     plan, as the first step of a run whose owner gave none writes it (workflow's defaultRows):
//     version 0 of the source default, the one task default (plan.DefaultTask) waiting at no act,
//     and today's steps (record.TodaysSteps), each step's agent named as the workflow names it
//     (record.NameAgents). Today's line holds no step of a role the deployment defines, so a seed
//     at step, or held from it, of a generation with no plan rows is refused: the test writes the
//     plan whose step stands there first.
//   - A plan the test wrote first is left as it is, and SeedAt places the issue in it. A plan of
//     one task, the test's own or the default, has its task put where at stands: waiting at no act
//     for admitted and awaiting_person; running at the place of at on the task's line
//     (record.PlaceOn), and at the place of the start the wait holds for awaiting_children
//     (issue.ChildrenWait.Start, which it requires); at the place of the hold's phase for held
//     (issue.Hold, which it requires), held there for the hold's reason, or stopped there for a
//     stop (record.HoldTaskStopped); stopped at no act for a stop held from admitted, the stop of
//     a task its owner stopped before its first act (workflow's stop of a waiting task); and done
//     at its merge for verifying and done. A task it puts at a place takes its branch as its first
//     start gives it (record.Store.AssignTaskBranch). A plan of several tasks is the test's, its
//     tasks standing where the test put them with SeedTaskAt, but for verifying and done, where
//     each task that is not done or left is moved to done, the task that merges at its merge, and
//     each open run of the generation is ended.
//   - A wait on the children holds the start of one task of the plan, its owner
//     (record.ChildrenWait.Owner), which only a read of the store names (TaskOf). The one task of a
//     plan of one is the owner of the wait the issue carries where the issue names none, and stands
//     the issue in awaiting_children; the test of a plan of several tasks reads the owner it names
//     with TaskOf, and seeds the issue at the phase its other tasks' work puts it, awaiting_children
//     where none of them runs (workflow's derivedStanding).
//   - The runs of a task it puts at a place stand as its walk left them, each under the claim the
//     start of its place names (workflow's stepClaim: the role that works the place,
//     record.PlaceRole, in issue's project, or the project its key names where issue names none),
//     with the moment it started, each place's a minute after the one before, and no entry. Each
//     open run of the generation is ended first, as the next start settles it (workflow's
//     settleStart), but the open run of the task's own place where it stays open; a run of an
//     earlier generation is left to the daemon's settle, but at a place the seed starts a run of,
//     whose start ends it, since the store holds one open run of a place. Then each place
//     before the task's (record.TaskPlace.Rank), and every place for a done task, has an ended run
//     where it has no run at the generation; the task's own place has an ended run for a stop,
//     since the stop ended its running step, and a task stopped at no act has no run, since none
//     of its steps ran; and it has an open run at a working phase, as the entry into the phase
//     opens it (workflow's enter and startStep), and under a hold of the task for a failed claim
//     or its escalation, since a hold keeps the step's one run going and its retry starts none,
//     where no open run of that place stands. A wait on the children (awaiting_children) and a
//     hold for them (record.HoldForChildren) hold the start of the place, so the place has no open
//     run: a task whose start the wait holds, or that its plan holds, stands in no step, so the
//     settle of the fact that moved it there ends the run it stood in (workflow's standingStep and
//     runOver), and the hold before the retro starts no retro. A key that is no issue key
//     (claim.IsIssueKey) names no claim, and so its task has no runs, as the workflow records none
//     for it (workflow's recordsSteps).
//   - A task that already stands at the place in the state and for the reason the seed names is
//     left as it stands, its runs included, but for each open run of the generation the standing
//     keeps none of, which ends: an issue seeded at testing and then at awaiting_children holding
//     testing's start ends its open testing run. So a test moves an issue by seeding it again: the
//     task moves to the new place, the open runs of other places end, and the new place gets the
//     runs it needs.
//   - Last, it writes the issue with the copy of where it stands through record.Store.PutStanding,
//     the one write of that copy: at, with issue.Hold where at is held and no hold elsewhere.
//
// It refuses, naming why, a phase and a hold the rows cannot put an issue at: held with no hold,
// awaiting_children with no wait on the children, awaiting_person with no wait on a person, a wait
// on a person at any other phase (the record holds it only in its own phase: issues_awaiting_shape),
// a wait on the children of a generation with no plan rows, a wait of a plan of one task at any
// other phase than awaiting_children, a wait of a plan of several tasks that names no owner, and a
// phase no place of the task's line stands in (a hold from admitted for any reason but a stop among
// them). It writes no other check of its own: a caller that also holds the workflow to computing at
// from these rows (workflow's derivedStanding, the workflow's one writer) calls that check after it.
func SeedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	failed := func(err error) (record.Issue, error) {
		return record.Issue{}, fmt.Errorf("seed %s at %s: %w", issue.Key, at, err)
	}
	s, err := standingAt(issue, at)
	if err != nil {
		return failed(err)
	}
	issue.OwnState, issue.Hold = s.own, s.hold
	if issue, err = placeTasks(ctx, tx, records, issue, at, s); err != nil {
		return failed(err)
	}
	if err := records.PutStanding(ctx, tx, issue, record.PhaseCopy{Phase: at, Hold: s.hold}); err != nil {
		return failed(err)
	}
	written, err := records.Issue(ctx, tx, issue.Key)
	if err != nil {
		return failed(err)
	}
	if written == nil {
		return record.Issue{}, fmt.Errorf("seed %s at %s: the store reads no such issue after its write", issue.Key, at)
	}
	return *written, nil
}

// TaskOf reads the stored identity of task from the plan at generation.
func TaskOf(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) (record.TaskID, error) {
	var none record.TaskID
	stored, err := records.Plan(ctx, tx, issue, generation)
	if err != nil {
		return none, err
	}
	if stored != nil {
		if row, ok := stored.TaskOf(task); ok {
			return row.ID, nil
		}
	}
	return none, fmt.Errorf("read task %s of %s at generation %d: the plan holds no such task", task, issue, generation)
}

// SeedEntry writes entry, raised at raisedAt (now where it is zero), as the entry role of the issue
// keyed key stands on, in tx, through records, where the raise of a phase worker's entry writes it:
// on the run that raise starts (record.RunStart.Entry, workflow's enter), never on the role's phases
// row, which holds no worker's entry (record.Store.PutPhase). It answers that run, as records reads
// it back.
//
//   - Where role works an open run at the issue's generation, as the seed of an issue at role's
//     phase opens one (SeedAt), that run ends and its place starts again, under the run's claim and
//     with the record it kept, renamed for the new run, as the start that raises an entry ends the
//     run of its own place and opens the next (workflow's settleStart).
//   - Where role works none, the place of role's step where the issue's one task stands
//     (record.RunPlaceAt, the place every reader of a step's entry reads: record.EntryRunAt) starts
//     under the claim the seed names for it (workflow's stepClaim) and ends at once, so the record
//     keeps the entry on a run of role's that runs no more and the issue stands where it stood.
//
// It refuses, naming why: the architect, which runs no step and keeps its entry on its own phases
// row (record.ArchitectRow), so a test writes that row; an entry below 1, which is no raise (the
// zero record.RunEntry); a key that is no issue key, whose task has no runs (claim.IsIssueKey); an
// issue the store does not hold; and, where role works no open run, an issue with no plan rows at
// its generation or whose task gives role no step.
func SeedEntry(ctx context.Context, tx pgx.Tx, records record.Store, key string, role claim.Role, entry record.RunEntry, raisedAt time.Time) (record.Run, error) {
	describe := fmt.Sprintf("seed entry %d of %s's %s", entry.Entry, key, role)
	switch {
	case role == claim.RoleArchitect:
		return record.Run{}, fmt.Errorf("%s: the architect runs no step, and its entry is its phases row's", describe)
	case entry.Entry < 1:
		return record.Run{}, fmt.Errorf("%s: an entry below 1 is no raise", describe)
	case !claim.IsIssueKey(key):
		return record.Run{}, fmt.Errorf("%s: %s is no issue key, and its task has no runs", describe, key)
	}
	if raisedAt.IsZero() {
		raisedAt = time.Now().UTC().Truncate(time.Microsecond)
	}
	issue, err := records.Issue(ctx, tx, key)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if issue == nil {
		return record.Run{}, fmt.Errorf("%s: the store holds no such issue", describe)
	}
	open, err := records.OpenRuns(ctx, tx, []string{key})
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	for _, run := range open {
		if run.Role != role || run.Ref.Generation() != issue.Generation {
			continue
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return record.Run{}, fmt.Errorf("%s: %w", describe, err)
		}
		place := run.Ref.Place().TaskPlace()
		started, err := startEntryRun(ctx, tx, records, run.Ref.Task(), place, run.Claim, run.Kept, entry, raisedAt)
		if err != nil {
			return record.Run{}, fmt.Errorf("%s: %w", describe, err)
		}
		return started, nil
	}
	stored, err := records.Plan(ctx, tx, key, issue.Generation)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if stored == nil || len(stored.Tasks) == 0 {
		return record.Run{}, fmt.Errorf("%s: it works no open run, and the issue holds no plan rows at generation %d", describe, issue.Generation)
	}
	task := stored.Tasks[0]
	steps := stored.Steps[task.Task]
	merging, merges := stored.MergingTask()
	place, placed := record.RunPlaceAt(role, task.Task, task.Place, steps, merges && merging == task.Task, record.StandsAtOf(issue.Phase, issue.Hold))
	if !placed {
		return record.Run{}, fmt.Errorf("%s: it works no open run, and task %s gives it no step", describe, task.Task)
	}
	project, err := projectToken(*issue)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	latest, _, err := records.LatestRun(ctx, tx, key, place)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	if err := endIfOpen(ctx, tx, records, latest); err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	step, _ := record.StepAt(steps, place.TaskPlace())
	kept := record.StepRecord{Task: task.Task, Step: place.Place, Kind: place.Kind, Role: string(role), Type: string(step.Type), Agent: string(token)}
	started, err := startEntryRun(ctx, tx, records, task.ID, place.TaskPlace(), token, kept, entry, raisedAt)
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	ended, _, err := records.EndRun(ctx, tx, started.Ref, "")
	if err != nil {
		return record.Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return ended, nil
}

// startEntryRun opens a run of the stored task at place under token, raising entry at at, with
// kept as the record its start keeps, under the workflow's id of that run (stepID).
func startEntryRun(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID, place record.TaskPlace, token claim.Token,
	kept record.StepRecord, entry record.RunEntry, at time.Time,
) (record.Run, error) {
	return records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at, Entry: entry,
		Record: func(ref record.StepRef) record.StepRecord {
			kept.ID, kept.Generation, kept.StartedAt = stepID(task.Issue(), task.Generation(), ref.Place(), ref.Starts()), task.Generation(), &at
			return kept
		}})
}

// placeRun is the run of the place a seed puts a task at: none, open, or ended.
type placeRun int

const (
	noRun placeRun = iota
	openRun
	endedRun
)

// standing is where SeedAt stands an issue at a phase: the phase whose place its task stands at
// ("" for no act), the task's state and hold reason there, the run of that place, the issue's own
// state, the hold of its copy, and whether a generation with no plan rows takes the default plan.
type standing struct {
	from    phase.Phase
	state   record.TaskState
	reason  record.HoldReason
	run     placeRun
	own     record.IssueState
	hold    *record.Hold
	planned bool
}

// standingAt is where issue stands at at (standing), or why no rows put it there.
func standingAt(issue record.Issue, at phase.Phase) (standing, error) {
	if issue.Awaiting != nil && at != phase.AwaitingPerson {
		return standing{}, errors.New("it waits on a person (Awaiting), which stands it in awaiting_person, and the record holds that wait in no other phase")
	}
	var s standing
	switch at {
	case phase.Admitted:
		return standing{state: record.TaskWaiting, own: record.IssueAdmitted}, nil
	case phase.AwaitingPerson:
		if issue.Awaiting == nil {
			return standing{}, errors.New("it names no wait on a person (Awaiting), and only that wait stands an issue there")
		}
		return standing{state: record.TaskWaiting, own: record.IssueAdmitted}, nil
	case phase.Done:
		return standing{from: phase.Merging, state: record.TaskDone, run: endedRun, own: record.IssueDone}, nil
	case phase.Verifying:
		return standing{from: phase.Merging, state: record.TaskDone, run: endedRun, own: record.IssueVerifying, planned: true}, nil
	case phase.Held:
		if issue.Hold == nil {
			return standing{}, errors.New("it names no hold (Hold)")
		}
		if issue.Hold.From == phase.Admitted && issue.Hold.Reason == record.HoldTaskStopped {
			// A task stopped before its first act stands stopped at no act, no step of it ran, and
			// the issue keeps the state of its own its admission wrote.
			return standing{state: record.TaskStopped, run: noRun, own: record.IssueAdmitted, hold: issue.Hold, planned: true}, nil
		}
		s = standing{from: issue.Hold.From, state: record.TaskHeld, reason: issue.Hold.Reason, run: openRun, hold: issue.Hold, planned: true}
		switch issue.Hold.Reason {
		case record.HoldTaskStopped:
			s.state, s.reason, s.run = record.TaskStopped, "", endedRun
		case record.HoldForChildren:
			s.run = noRun
		}
	case phase.AwaitingChildren:
		if issue.ChildrenWait == nil {
			return standing{}, errors.New("it names no wait on its children (ChildrenWait)")
		}
		s = standing{from: issue.ChildrenWait.Start, state: record.TaskRunning, run: noRun, planned: true}
	default:
		s = standing{from: at, state: record.TaskRunning, run: openRun, planned: true}
	}
	if s.from != phase.Step && !slices.Contains(phase.Order, s.from) {
		return standing{}, fmt.Errorf("%q is no phase a place of a task's line stands in", s.from)
	}
	return s, nil
}

// placeTasks puts the tasks of issue's plan where s says, with their runs (SeedAt): the default
// plan written first where the generation has none and s stands on plan rows. It answers issue with
// the owner of its wait on the children named (ownedWait), before any task is placed.
func placeTasks(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase, s standing) (record.Issue, error) {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return issue, err
	}
	if stored == nil && s.planned {
		if s.from == phase.Step {
			return issue, errors.New("today's line holds no step of a role the deployment defines: write the plan whose step stands at step first, then seed the issue over it")
		}
		if stored, err = putDefaultPlan(ctx, tx, records, issue); err != nil {
			return issue, err
		}
	}
	if issue, err = ownedWait(issue, stored, at); err != nil || stored == nil {
		return issue, err
	}
	if len(stored.Tasks) == 1 {
		return issue, placeTask(ctx, tx, records, issue, stored, s)
	}
	if s.state != record.TaskDone {
		return issue, nil
	}
	merging, _ := stored.MergingTask()
	for _, task := range stored.Tasks {
		if task.State == record.TaskDone || task.State == record.TaskLeft {
			continue
		}
		place := task.Place
		if task.Task == merging {
			place = record.TaskPlace{Kind: record.PlaceMerge}
		}
		if err := records.MoveTask(ctx, tx, task.ID, place, record.TaskDone); err != nil {
			return issue, err
		}
	}
	_, err = endOpenRuns(ctx, tx, records, issue, record.StepPlace{}, record.TaskID{})
	return issue, err
}

// ownedWait is issue with the owner of its wait on its open children named (record.ChildrenWait.Owner),
// stored being the plan of its generation, nil for none, and at the phase it is seeded at, or why
// no rows hold that wait (SeedAt): a wait holds the start of a task of the plan, so a generation
// with no plan rows holds none; the one task of a plan of one is its owner where the wait names
// none, and stands the issue in awaiting_children alone; and a plan of several tasks holds the
// owner the test named, read from the store (TaskOf).
func ownedWait(issue record.Issue, stored *record.StoredPlan, at phase.Phase) (record.Issue, error) {
	wait := issue.ChildrenWait
	switch {
	case wait == nil:
		return issue, nil
	case stored == nil:
		return issue, errors.New("it waits on its children (ChildrenWait), and a wait holds the start of a task of the plan, of which its generation holds none")
	case len(stored.Tasks) > 1:
		if wait.Owner == (record.TaskID{}) {
			return issue, errors.New("its wait on its children (ChildrenWait) names no task of its plan of several tasks as its owner: read the owner with TaskOf")
		}
		return issue, nil
	case at != phase.AwaitingChildren:
		return issue, errors.New("it waits on its children (ChildrenWait), which holds the start of the one task of its plan, and that stands it in awaiting_children alone")
	}
	if wait.Owner == (record.TaskID{}) {
		owned := *wait
		owned.Owner = stored.Tasks[0].ID
		issue.SetChildrenWait(&owned)
	}
	return issue, nil
}

// placeTask puts the one task of stored, issue's plan, where s says, with its runs (SeedAt).
func placeTask(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, stored *record.StoredPlan, s standing) error {
	task := stored.Tasks[0]
	steps := stored.Steps[task.Task]
	merging, _ := stored.MergingTask()
	merges := task.Task == merging
	var place record.TaskPlace
	if s.from != "" {
		line := record.Line(steps, merges)
		var ok bool
		if place, ok = record.PlaceOn(line, s.from); !ok {
			return fmt.Errorf("the line %v of task %s holds no place of %s", line, task.Task, s.from)
		}
	}
	return putTask(ctx, tx, records, issue, task, steps, merges, place, s, record.TaskID{})
}

// SeedTaskAt puts task, a task of the plan the test wrote first at issue's generation, at place in
// tx, through records, as its moves leave it there: running at a place of its line, or waiting at
// no act for the zero place, with the branch its first start gives it and its runs as its walk left
// them (SeedAt's), its own other open runs ended and every other task's left as they stand. It is
// the one write of a task the daemon reaches in two, the version that gives it waiting
// (record.Store.PutPlan, which refuses any other standing) and the move of its start, so a test of
// a plan of several tasks puts each task it needs at a place with it. It writes no standing of the
// issue: the caller then writes the issue where its tasks put it (SeedAt, or the workflow's one
// writer). It refuses, naming why, a plan the generation does not hold, a task it does not hold, a
// place the task's line does not hold, and a key that is no issue key, whose task has no runs.
func SeedTaskAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task string, place record.TaskPlace) error {
	failed := func(why string) error {
		return fmt.Errorf("seed task %s of %s at generation %d at %q %d: %s", task, issue.Key, issue.Generation, place.Kind, place.Position, why)
	}
	if !claim.IsIssueKey(issue.Key) {
		return failed("the key is no issue key, and its task has no runs")
	}
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return failed(err.Error())
	}
	if stored == nil {
		return failed("the generation holds no plan: write it first (record.Store.PutPlan)")
	}
	row, ok := stored.TaskOf(task)
	if !ok {
		return failed("the plan holds no such task")
	}
	steps := stored.Steps[task]
	merging, _ := stored.MergingTask()
	merges := task == merging
	s := standing{state: record.TaskRunning, run: openRun}
	switch place.Kind {
	case "":
		s = standing{state: record.TaskWaiting, run: noRun}
	case record.PlaceStep:
		if place.Position < 1 || place.Position > len(steps) {
			return failed(fmt.Sprintf("the task has %d steps", len(steps)))
		}
	case record.PlaceRetro, record.PlaceMerge:
		if !merges || place.Position != 0 {
			return failed("only the task that merges walks the retro and the merge, at no position")
		}
	default:
		return failed("no line holds such a place")
	}
	return putTask(ctx, tx, records, issue, row, steps, merges, place, s, row.ID)
}

// putTask puts task, a task of issue's plan whose steps are steps, at place as s says, with its
// runs (placeRuns): the open runs it ends are of only where only names a task, and of the whole
// generation for the zero TaskID.
func putTask(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task record.PlanTask, steps []record.PlanStep, merges bool,
	place record.TaskPlace, s standing, only record.TaskID,
) error {
	if task.Place == place && task.State == s.state && task.HoldReason == s.reason {
		// A task that already stands there is left as it stands, but for each open run of the
		// generation that s keeps none of: a wait on the children that holds the start of the place
		// the task runs at ends the open run it had there, as the settle of the move does.
		var keep record.StepPlace
		if s.run == openRun {
			keep = place.StepPlace(task.Task)
		}
		_, err := endOpenRuns(ctx, tx, records, issue, keep, only)
		return err
	}
	moved := s.state
	if moved == record.TaskHeld || moved == record.TaskStopped {
		// A held or stopped task was running at its place when the hold or the stop came, and a
		// task stopped at no act was waiting there for its first step.
		moved = record.TaskRunning
		if !place.Started() {
			moved = record.TaskWaiting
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
	case record.TaskHeld:
		if err := records.HoldTask(ctx, tx, task.ID, s.reason); err != nil {
			return err
		}
	case record.TaskStopped:
		if err := records.StopTask(ctx, tx, task.ID, "task "+task.Task+" of "+issue.Key+" was stopped by its owner"); err != nil {
			return err
		}
	}
	return placeRuns(ctx, tx, records, issue, task.ID, steps, merges, place, s, only)
}

// placeRuns writes the runs of task, the task of issue whose steps are steps, standing at place as s
// says (SeedAt): each open run of the generation ended, of only where only names a task, but the
// open run of place where s keeps one, an ended run of each place before place and of every place
// for a done task, an ended run of place for a stop, and an open run of place where s opens one and
// none stands.
func placeRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task record.TaskID, steps []record.PlanStep, merges bool,
	place record.TaskPlace, s standing, only record.TaskID,
) error {
	if !claim.IsIssueKey(issue.Key) {
		return nil
	}
	project, err := projectToken(issue)
	if err != nil {
		return err
	}
	var keep record.StepPlace
	if s.run == openRun {
		keep = place.StepPlace(task.String())
	}
	kept, err := endOpenRuns(ctx, tx, records, issue, keep, only)
	if err != nil {
		return err
	}
	places := make([]record.TaskPlace, 0, len(steps)+2)
	for i := range steps {
		places = append(places, record.TaskPlace{Kind: record.PlaceStep, Position: i + 1})
	}
	if merges {
		places = append(places, record.TaskPlace{Kind: record.PlaceRetro}, record.TaskPlace{Kind: record.PlaceMerge})
	}
	first := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Duration(len(places)) * time.Minute)
	for i, at := range places {
		started := first.Add(time.Duration(i) * time.Minute)
		switch {
		case at.Rank() < place.Rank(), s.state == record.TaskDone, at == place && s.run == endedRun:
			if err := endedRunAt(ctx, tx, records, issue, project, task, steps, at, started); err != nil {
				return err
			}
		case at == place && s.run == openRun && !kept:
			if _, err := startRun(ctx, tx, records, issue, project, task, steps, at, started, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// endOpenRuns ends each open run of issue's generation, of only where only names a task (the zero
// TaskID names none), but one at keep (the zero StepPlace keeps none), and answers whether it kept
// one.
func endOpenRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, keep record.StepPlace, only record.TaskID) (bool, error) {
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return false, err
	}
	kept := false
	for _, run := range open {
		if run.Ref.Generation() != issue.Generation || only != (record.TaskID{}) && run.Ref.Task() != only {
			continue
		}
		if keep != (record.StepPlace{}) && run.Ref.Place() == keep {
			kept = true
			continue
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return false, err
		}
	}
	return kept, nil
}

// projectToken uses the issue's configured project, or the project its key names.
func projectToken(issue record.Issue) (string, error) {
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	return claim.ProjectToken(project)
}

// endIfOpen ends an already-read open run, leaving an ended or missing run alone.
func endIfOpen(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run) error {
	if run.Mark != record.RunOpen {
		return nil
	}
	_, _, err := records.EndRun(ctx, tx, run.Ref, "")
	return err
}

// endedRunAt writes an ended run of place of task (startRun, then record.Store.EndRun) where the
// place has no run at issue's generation.
func endedRunAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, project string, task record.TaskID, steps []record.PlanStep,
	place record.TaskPlace, started time.Time,
) error {
	latest, ran, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.String()))
	if err != nil || ran && latest.Ref.Generation() == issue.Generation {
		return err
	}
	run, err := startRun(ctx, tx, records, issue, project, task, steps, place, started, &latest)
	if err != nil {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "")
	return err
}

// startRun opens the run of place of task, a task of issue whose steps are steps, as its start
// opens it (record.Store.StartRun) at started, under the claim of the role that works the place
// (record.PlaceRole) in the project whose claim token is project, with no entry, and with the record
// the start keeps: the workflow's id of that run (stepID) and its identity, whose role is the step's
// as the workflow's stepOfWalk names it: the plan step's role at a step place, so the owner's
// acceptance records acceptance under the architect's claim, the implementer at the retro and the
// merger at the merge. A run of the place still open, which can only be an earlier generation's
// (placeRuns ends the generation's own first), is ended first, as a start settles the run of its
// own place (workflow's settleStart): the store holds one open run of a place.
func startRun(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, project string, task record.TaskID, steps []record.PlanStep,
	place record.TaskPlace, started time.Time, latest *record.Run,
) (record.Run, error) {
	step, _ := record.StepAt(steps, place)
	role := record.PlaceRole(place.Kind, step)
	token, err := claim.NewToken(project, issue.Key, role)
	if err != nil {
		return record.Run{}, fmt.Errorf("the run of %s %s/%s/%d: %w", issue.Key, task, place.Kind, place.Position, err)
	}
	if latest == nil {
		read, _, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.String()))
		if err != nil {
			return record.Run{}, err
		}
		latest = &read
	}
	if err := endIfOpen(ctx, tx, records, *latest); err != nil {
		return record.Run{}, err
	}
	kept := record.StepRecord{Task: task.String(), Step: place.Position, Kind: place.Kind,
		Role: string(role), Type: string(step.Type), Agent: string(token)}
	if place.Kind == record.PlaceStep {
		kept.Role = step.Role
	}
	return startEntryRun(ctx, tx, records, task, place, token, kept, record.RunEntry{}, started)
}

// putDefaultPlan writes issue's generation the plan of one task a run whose owner gave none walks,
// as the first step of the run writes it (workflow's defaultRows): version 0 of the source default,
// the task default waiting at no act, and today's steps (record.TodaysSteps), each named for its
// role (record.NameAgents); and answers it as the store reads it.
func putDefaultPlan(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue) (*record.StoredPlan, error) {
	steps := slices.Clone(record.TodaysSteps)
	for i := range steps {
		steps[i].Issue, steps[i].Generation = issue.Key, issue.Generation
	}
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault,
		GivenAt: time.Now().UTC().Truncate(time.Microsecond)}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
		return nil, err
	}
	return records.Plan(ctx, tx, issue.Key, issue.Generation)
}

// stepRecordNamespace is the namespace of every step record's id (workflow's stepRecordNamespace).
var stepRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

// stepID is the id of the record of one run of one step as the workflow writes it (workflow.StepID),
// so the record a seeded run keeps is the one the workflow's end of that run writes. This package
// cannot import the workflow, which imports intake, whose tests seed here; the workflow's
// TestASeededRunKeepsTheRecordIDTheWorkflowWrites holds the two to one id.
func stepID(issue string, generation uint64, place record.StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(stepRecordNamespace, []byte(name)).String()
}
