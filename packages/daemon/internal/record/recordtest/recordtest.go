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

// SeedPullRequestLinks inserts existing associations into a test's transaction.
func SeedPullRequestLinks(ctx context.Context, tx pgx.Tx, issue string, links ...record.PullRequestLink) error {
	for _, link := range links {
		if _, err := tx.Exec(ctx, `insert into pull_request_links (issue, repo, number) values ($1, $2, $3)`,
			issue, link.Repo, link.Number); err != nil {
			return fmt.Errorf("seed the link from %s to %s#%d: %w", issue, link.Repo, link.Number, err)
		}
	}
	return nil
}

// ReleasePullRequestLinks exercises the production release and records its free marks in the test's transaction.
func ReleasePullRequestLinks(ctx context.Context, tx pgx.Tx, issue string) error {
	records := record.NewStore()
	if err := records.LockPullRequestLinkWrites(ctx, tx, issue, nil); err != nil {
		return err
	}
	ticket, err := records.LinkReadTicket(ctx, tx)
	if err != nil {
		return err
	}
	_, err = records.ReplaceOwnPullRequestLinks(ctx, tx, issue, nil, nil, ticket)
	return err
}

// SeedLegacyJoinWait plants a start held for branch preparation by an older release.
func SeedLegacyJoinWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) (int, error) {
	var attempt int
	err := tx.QueryRow(ctx, `update plan_tasks set step_wait = 'join', step_wait_since = $4, join_attempt = join_attempt + 1
		where issue = $1 and generation = $2 and task = $3 and state = 'running' returning join_attempt`,
		issue, int64(generation), task, at).Scan(&attempt)
	if err != nil {
		return 0, fmt.Errorf("seed the legacy join wait of task %s of %s at generation %d: %w", task, issue, generation, err)
	}
	return attempt, nil
}

var ErrUnadmittedGeneration = errors.New("it stands at generation 0, where no admission leaves an issue that stands on plan rows: " +
	"admission records an issue at generation 1, and the store holds no run of generation 0 (step_starts_generation_check); " +
	"seed it at generation 1 or more")

type Pool interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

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

func SeedAt(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase) (record.Issue, error) {
	failed := func(err error) (record.Issue, error) {
		return record.Issue{}, fmt.Errorf("seed %s at %s: %w", issue.Key, at, err)
	}
	s, err := standingAt(issue, at)
	if err != nil {
		return failed(err)
	}
	if s.planned && issue.Generation == 0 {
		return failed(ErrUnadmittedGeneration)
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

func SeedHeldTask(ctx context.Context, tx pgx.Tx, task record.TaskID, reason record.HoldReason) error {
	describe := fmt.Sprintf("seed task %s of %s at generation %d held for %q", task, task.Issue(), task.Generation(), reason)
	if reason == record.HoldForChildren {
		return fmt.Errorf("%s: only an earlier release held a task for its children, and store migration 20261223231252_obsolete_holds releases each", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_reason = $4
		where issue = $1 and generation = $2 and task = $3 and state in ('running', 'held')`, task.Issue(), int64(task.Generation()), task.String(), string(reason))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running or held", describe)
	}
	return nil
}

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

func startEntryRun(ctx context.Context, tx pgx.Tx, records record.Store, task record.TaskID, place record.TaskPlace, token claim.Token,
	kept record.StepRecord, entry record.RunEntry, at time.Time,
) (record.Run, error) {
	return records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: at, Entry: entry,
		Record: func(ref record.StepRef) record.StepRecord {
			kept.ID, kept.Generation, kept.StartedAt = stepID(task.Issue(), task.Generation(), ref.Place(), ref.Starts()), task.Generation(), &at
			return kept
		}})
}

type placeRun int

const (
	noRun placeRun = iota
	openRun
	endedRun
)

type standing struct {
	from    phase.Phase
	state   record.TaskState
	reason  record.HoldReason
	run     placeRun
	own     record.IssueState
	hold    *record.Hold
	planned bool
}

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
		if issue.Hold.Reason == record.HoldForChildren {
			return standing{}, errors.New("it is held for its children (record.HoldForChildren), a hold only an earlier release wrote, which store migration 20261223231252_obsolete_holds releases")
		}
		if issue.Hold.From == phase.Admitted && issue.Hold.Reason == record.HoldTaskStopped {
			return standing{state: record.TaskStopped, run: noRun, own: record.IssueAdmitted, hold: issue.Hold, planned: true}, nil
		}
		s = standing{from: issue.Hold.From, state: record.TaskHeld, reason: issue.Hold.Reason, run: openRun, hold: issue.Hold, planned: true}
		if issue.Hold.Reason == record.HoldTaskStopped {
			s.state, s.reason, s.run = record.TaskStopped, "", endedRun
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

func placeTasks(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, at phase.Phase, s standing) (record.Issue, error) {
	stored, err := records.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return issue, err
	}
	if stored == nil && s.planned {
		if s.from == phase.Step {
			return issue, errors.New("today's line holds no step of a role the plan defines: write the plan whose step stands at step first, then seed the issue over it")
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
	_, err = endOpenRuns(ctx, tx, records, issue, record.StepPlace{})
	return issue, err
}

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
	if task.Place == place && task.State == s.state && task.HoldReason == s.reason {
		var keep record.StepPlace
		if s.run == openRun {
			keep = place.StepPlace(task.Task)
		}
		_, err := endOpenRuns(ctx, tx, records, issue, keep)
		return err
	}
	moved := s.state
	if moved == record.TaskHeld || moved == record.TaskStopped {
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
		if err := SeedHeldTask(ctx, tx, task.ID, s.reason); err != nil {
			return err
		}
	case record.TaskStopped:
		if err := records.StopTask(ctx, tx, task.ID, "task "+task.Task+" of "+issue.Key+" was stopped by its owner"); err != nil {
			return err
		}
	}
	return placeRuns(ctx, tx, records, issue, task.ID, steps, merges, place, s)
}

func placeRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, task record.TaskID, steps []record.PlanStep, merges bool,
	place record.TaskPlace, s standing,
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
	kept, err := endOpenRuns(ctx, tx, records, issue, keep)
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

func endOpenRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, keep record.StepPlace) (bool, error) {
	open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return false, err
	}
	kept := false
	for _, run := range open {
		if run.Ref.Generation() != issue.Generation {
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

func projectToken(issue record.Issue) (string, error) {
	project := issue.Project
	if project == "" {
		project = claim.ProjectOfKey(issue.Key)
	}
	return claim.ProjectToken(project)
}

func endIfOpen(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run) error {
	if run.Mark != record.RunOpen {
		return nil
	}
	_, _, err := records.EndRun(ctx, tx, run.Ref, "")
	return err
}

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

var stepRecordNamespace = uuid.NewSHA1(uuid.NameSpaceOID, []byte("legion-step-record"))

func stepID(issue string, generation uint64, place record.StepPlace, starts int64) string {
	name := fmt.Sprintf("%s/%d/%s/%s/%d/%d", issue, generation, place.Task, place.Kind, place.Place, starts)
	return uuid.NewSHA1(stepRecordNamespace, []byte(name)).String()
}
