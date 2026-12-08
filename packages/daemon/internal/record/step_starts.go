package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// StepPlace is one place of a task where a step runs: the task, the kind of step (step, retro or
// merge) and its place in the task, from 1 for a step and 0 for a retro or a merge, which no plan
// names (workflow's stepOfWalk).
type StepPlace struct {
	Task  string
	Kind  string
	Place int
}

// TaskID identifies a stored task within its issue and generation. Only store reads build one;
// callers keep the identity they read rather than reconstructing it from task text.
type TaskID struct {
	issue      string
	generation uint64
	id         string
}

// Issue is the key of the issue the task belongs to.
func (t TaskID) Issue() string { return t.issue }

// Generation is the generation of the task's plan.
func (t TaskID) Generation() uint64 { return t.generation }

// String is the task's id, as the plan names it.
func (t TaskID) String() string { return t.id }

// zero says whether t names no stored task. Generation 0 is a valid plan generation.
func (t TaskID) zero() bool { return t.issue == "" || t.id == "" }

var errNoTask = errors.New("the task identity names no task: only a read of the store gives one")

// StepRef is one run of a step of an issue, as the store keys its row (store migration
// 20261207052831_step_runs): the issue, the generation the run is of, the task, the kind of step
// and its place (StepPlace), and starts, the place's count of starts at the start that began the
// run, which only rises, so it names one run of its place. Its fields are this package's: only a
// read of the store and the start that inserts the run (Postgres.StartRun) build one. The zero
// StepRef is no run.
type StepRef struct {
	task   TaskID
	kind   string
	place  int
	starts int64
}

// Issue is the key of the issue the run is of.
func (r StepRef) Issue() string { return r.task.issue }

// Generation is the generation of the issue the run is of.
func (r StepRef) Generation() uint64 { return r.task.generation }

// Task is the task the run is of.
func (r StepRef) Task() TaskID { return r.task }

// Kind is the kind of the run's step: step, retro or merge.
func (r StepRef) Kind() string { return r.kind }

// Position is the place of the run's step in its task: from 1 for a step, 0 for a retro or a merge.
func (r StepRef) Position() int { return r.place }

// Starts is the count of starts of the run's place that began the run.
func (r StepRef) Starts() int64 { return r.starts }

// Place is the place of the run's step in its task.
func (r StepRef) Place() StepPlace { return StepPlace{Task: r.task.id, Kind: r.kind, Place: r.place} }

// Notice is the run as an owner-step notice names it (Notice.OwnerStep).
func (r StepRef) Notice() NoticeStep {
	return NoticeStep{Task: r.task.id, Kind: r.kind, Place: r.place, Starts: r.starts}
}

// StepRun is where one run of a place of an issue stands in the store.
type StepRun string

const (
	// RunOpen is a run with no end yet: the next end of the step running there is that run's end.
	// A place holds one open run at most (step_starts_open_run).
	RunOpen StepRun = "open"
	// RunEnded is a run that has its end: a later end of that run writes nothing.
	RunEnded StepRun = "ended"
	// RunUncounted is a run that is over, of a place whose run now, where it holds one, started
	// under an earlier release, which counts no start. Only the roll forward of a rollback writes it
	// (store migration 20261117064152_step_starts_roll_forward), for the latest run of each place of
	// an issue that release moved, and the daemon's boot marks it ended and opens the run it stands
	// for at the next count (OpenUncountedStep), so that run's end ends an open run like any other.
	RunUncounted StepRun = "uncounted"
)

// RunEntry is the phase entry a run's start raised (workflow's enter), as the run's row keeps it,
// the one record of a phase worker's entry (run_entries.go): the number, which stays one count for
// each issue and role, one above the highest the role held (RoleEntryRun); the text sent, the
// task with the daemon's decorations of its send; the task composed, or the one a retry of the
// entry gave (GiveRunTask); the phase the start moved the issue from; and whether that move was a
// move back. The run's start moment (Run.StartedAt) is when the entry was raised. A new
// generation's clear empties the two texts and keeps the rest (Store.ClearGeneration). The zero
// RunEntry is a start that raised no entry: the owner's acceptance, the boot's open of an
// uncounted run whose run before it raised none, a promotion's start of a step whose worker it does
// not start, a retro opened after a close.
type RunEntry struct {
	Entry     int64
	Task      string
	Given     string
	From      phase.Phase
	MovedBack bool
}

// RunPullRequest is the pull request a run names: the one of its branch (Run.Branch), by its
// repository and its number.
type RunPullRequest struct {
	Repo   string
	Number int
}

// Run is one run of a step of an issue as its row holds it: its StepRef; the claim that runs it,
// never empty; the role that works it (Role); the entry its start raised; the document and the
// version of the plan in force at its generation ("" and 0 for the project's default steps); its
// branch, the task's or the issue's (PlanTask.BranchOf); the pull request of that branch, nil until
// a write of that pull request names it (Postgres.PutPullRequest); the moment its start wrote, zero
// where it is unknown (an uncounted run whose role's entry recorded none); where it stands (Mark);
// the record its start wrote (Kept), which the end of a run no step of its walk holds writes again
// (workflow's endOffWalk); what its start read of its agent (StartTotals, KeepStartTotals), nil
// where it kept nothing; whom its owner-step reached (OwnerTold, MarkOwnerStepTold); and the moment
// its last owner-step ended, told or not (NoticeEndedAt, MarkOwnerStepEnded), zero where none has:
// the owner's silence runs from the latest of its last step, the run's start and that moment
// (workflow.OwnerSilentSince).
//
// Role is the role the run's step runs as, which the run stores (pods.RunRoleSQL): its start wrote
// it from the plan rows in force then, by the one rule of the role that works a place (PlaceRole),
// and no write changes it after (StartRun): the merger for a merge, the implementer for a retro,
// the issue's own architect for a step of the key owner (OwnerClaim), the role of the plan step at
// the run's place otherwise, and on the task default of a generation with no plan rows the role of
// its place on today's line (TodaysSteps); "" for a step no plan step named when the store's
// upgrade filled the run (store migration 20261207052831). A later version of the plan that puts
// another role at the run's place, or takes its step off the line, leaves the run its role. It is
// what tells which run of an issue a role works (RunOfRole, OpenRunOfRole), and the claim of that
// run is the claim of the agent that works the role's step: a step's agent can be the agent of a
// key, whose claim is the one it started on an earlier step of another role, so neither the role's
// own token nor the claim's role names it.
type Run struct {
	Ref           StepRef
	Claim         claim.Token
	Role          claim.Role
	Entry         RunEntry
	PlanArtifact  string
	PlanVersion   int
	Branch        string
	PullRequest   *RunPullRequest
	StartedAt     time.Time
	Mark          StepRun
	Kept          StepRecord
	StartTotals   *StartTotals
	OwnerTold     OwnerTold
	NoticeEndedAt time.Time
}

// ClaimOf is the claim that runs r, and true, where that claim is a claim of project, the project's
// token as claim.NewToken takes it (claim.Token.Project); "" and false otherwise. A run of another
// project's issue on a database the two projects share names that project's claim, which this
// daemon does not run, so taking it would let a request of this daemon rewrite that claim: such a
// caller reads the claim of its own project the role names instead (claim.NewToken).
func (r Run) ClaimOf(project string) (claim.Token, bool) {
	if of, ok := r.Claim.Project(); ok && of == project {
		return r.Claim, true
	}
	return "", false
}

// RunOfRole is the first of runs that is of issue and that role works (Run.Role), in the order runs
// come in, and true; the zero Run and false where role works none of them. runs is one read of the
// issues' runs a caller made once for every role it asks of them (Store.OpenRuns), so a pass over
// many roles or many issues reads the runs in one statement.
func RunOfRole(runs []Run, issue string, role claim.Role) (Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Role == role {
			return run, true
		}
	}
	return Run{}, false
}

// RoleLastRun is the run that role works (Run.Role) now or worked last at generation, among runs,
// the latest run of each place of one issue (Store.Runs): its open run, else its run whose start
// came last; and true. It is the zero Run and false where role ran none at generation.
func RoleLastRun(runs []Run, generation uint64, role claim.Role) (Run, bool) {
	var last Run
	found := false
	for _, run := range runs {
		if run.Role != role || run.Ref.Generation() != generation {
			continue
		}
		if run.Mark == RunOpen {
			return run, true
		}
		if !found || run.StartedAt.After(last.StartedAt) {
			last, found = run, true
		}
	}
	return last, found
}

// RunOfStep is the first of runs that is of issue at the place of step, a running step of issue
// (Issue.Running): of step's task, at the kind and the position of its place (TaskPlace.StepPlace);
// and true. It is the zero Run and false where runs hold none there: a step whose run is not among
// them, such as a merge GitHub made, which no agent runs and the store keeps no run of.
func RunOfStep(runs []Run, issue string, step RunningStep) (Run, bool) {
	return RunAtPlace(runs, issue, step.Place.StepPlace(step.Task))
}

// RunAtPlace is the first of runs that is of issue at place, and true; the zero Run and false where
// runs hold none there (RunOfStep).
func RunAtPlace(runs []Run, issue string, place StepPlace) (Run, bool) {
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Ref.Place() == place {
			return run, true
		}
	}
	return Run{}, false
}

// RunWorkerAt is the role that works the issue at p: the role of the first of its running steps at
// p (Running, in task id order), of task where task is not "", whose run is open among runs, the
// issue's open runs as one read gave them (Store.OpenRuns); where no such run is open, the role of
// the first of those steps, the step the plan names there, whose run has not started yet (the
// worker a promotion or a transition starts next) or is a merge GitHub made, which no agent runs;
// and where no step runs at p, the architect at admitted, which no step of a plan runs and the
// issue's architect works, and the role that works p on today's line (TodaysRole) at any other
// phase, none at a wait. Outside step that is the role of every step there either way, since a
// running step at any other phase is the role of Legion's own step there (RunningStep.Role); at
// step, where every role the deployment defines runs and the plan names the role, it is the role
// of the open run, where two tasks stand at step with different roles.
func (i Issue) RunWorkerAt(runs []Run, task string, p phase.Phase) claim.Role {
	named, found := TodaysRole(p), false
	if p == phase.Admitted {
		named = claim.RoleArchitect
	}
	for _, step := range i.Running {
		if step.Phase != p || task != "" && step.Task != task {
			continue
		}
		if _, open := RunOfStep(runs, i.Key, step); open {
			return step.Role
		}
		if !found {
			named, found = step.Role, true
		}
	}
	return named
}

// RunStart is what a start writes beside its task identity, place and allocated attempt:
// the claim, the moment it started, the entry it raised, and the record built from its StepRef.
// The task's generation is the only source of the run's generation.
type RunStart struct {
	Claim     claim.Token
	StartedAt time.Time
	Entry     RunEntry
	Record    func(StepRef) StepRecord
}

// runRole is the role the run's step runs as, of a row of step_starts named by its table's name, as
// the run stores it (pods.RunRoleSQL, Run.Role).
var runRole = pods.RunRoleSQL("step_starts")

// runColumns is every column of step_starts in the order scanRun reads them, and the role that
// works the run (runRole) last. Each statement that reads them names the table step_starts with no
// alias, as runRole names it.
var runColumns = `issue, generation, task, kind, place, starts, claim, entry, entry_task, given_task, entry_from,
	entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number, started_at, run, record, start_totals,
	owner_told_launch, owner_told_session, owner_notice_ended_at, ` + runRole

// runKey is the condition that names one run's row by its key, on the parameters $1 to $6 (keyArgs).
const runKey = `issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`

// keyArgs is ref's key, the parameters runKey names.
func (r StepRef) keyArgs() []any {
	return []any{r.task.issue, int64(r.task.generation), r.task.id, r.kind, r.place, r.starts}
}

// describe names r in an error.
func (r StepRef) describe() string {
	return fmt.Sprintf("run %d of %s %s/%s/%d at generation %d", r.starts, r.task.issue, r.task.id, r.kind, r.place, r.task.generation)
}

// errNoRun is the refusal of a store write or read given the zero StepRef, or a StepRef of the zero
// TaskID: no read of the store builds either, so neither names a run, and the call reads and writes
// nothing for it.
var errNoRun = errors.New("the step reference names no run: only a read of the store gives one")

// zero says whether r names no run: the zero StepRef, or one of no issue, of the zero TaskID or of
// no kind, none of which a read of the store builds. Every store write and read that takes a
// StepRef refuses such a one with errNoRun before it reaches the store.
func (r StepRef) zero() bool { return r.task.zero() || r.kind == "" }

// StartRun inserts the run a start of place on task begins, at the place's next count of starts
// (the highest the place holds, plus one, across every generation), open, with every column in one
// insert: the claim, the task's generation, the moment and entry start names, the record start builds
// for that run (RunStart.Record), the version of the plan in force at that generation, the task's
// branch or the issue's, the pull request stored on that branch, and the role the run's step runs
// as (Run.Role), read from the plan rows in force at this start by the store's function of the rule
// PlaceRole states (step_run_role, store migration 20261207052831), which no write changes after.
// It answers the run. A start that names no claim is refused before anything is written: every run
// names the claim that runs it. The lock every fact applies under holds two starts of one place
// apart, and the key, and the one open run of a place (step_starts_open_run), refuse a second
// insert where two race: a start first ends each run of its issue that is over, the open run of its
// own place among them (workflow's settleStart).
func (s *Postgres) StartRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (Run, error) {
	describe := fmt.Sprintf("start a run of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if task.zero() {
		return Run{}, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	if place.Kind == "" {
		return Run{}, fmt.Errorf("%s: the place names no kind of step", describe)
	}
	if start.Claim == "" {
		return Run{}, fmt.Errorf("%s: the start names no claim, and every run names the claim that runs it", describe)
	}
	var starts int64
	if err := tx.QueryRow(ctx, `select coalesce(max(starts), 0) + 1 from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4`,
		task.issue, task.id, place.Kind, place.Position).Scan(&starts); err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return insertRun(ctx, tx, describe, task, place, starts, start)
}

// insertRun pairs a store-read task identity with the allocated attempt and inserts its open run
// with what start names (StartRun, OpenUncountedStep), answering the stored row.
func insertRun(ctx context.Context, tx pgx.Tx, describe string, task TaskID, place TaskPlace, starts int64, start RunStart) (Run, error) {
	ref := StepRef{task: task, kind: place.Kind, place: place.Position, starts: starts}
	kept, err := json.Marshal(start.Record(ref))
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	var at *time.Time
	if !start.StartedAt.IsZero() {
		at = new(start.StartedAt.UTC())
	}
	run, err := scanRun(tx.QueryRow(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run,
		record, entry, entry_task, given_task, entry_from, entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number, role)
		select $1::text, $2::bigint, $3::text, $4::text, $5::integer, $6::bigint, $7::text, $8::timestamptz, 'open', $9::jsonb,
			$10::bigint, $11::text, $12::text, $13::text, $14::boolean,
			coalesce(given.artifact_id, ''), coalesce(given.version, 0), on_branch.branch, opened.repo, opened.number,
			step_run_role($1, $2, $3, $4, $5)
		from (select coalesce(nullif((select task.branch from plan_tasks task
				where task.issue = $1 and task.generation = $2 and task.task = $3), ''), $15) as branch) on_branch
		left join lateral (select plan.artifact_id, plan.version from issue_plans plan
			where plan.issue = $1 and plan.generation = $2 order by plan.version desc limit 1) given on true
		left join pull_requests opened on opened.issue = $1 and opened.branch = on_branch.branch
		returning `+runColumns,
		task.issue, int64(task.generation), task.id, place.Kind, place.Position, starts, string(start.Claim), at, kept,
		start.Entry.Entry, storetext.Text(start.Entry.Task), storetext.Text(start.Entry.Given), string(start.Entry.From), start.Entry.MovedBack,
		claim.IssueBranch(task.issue)))
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return run, nil
}

// KeepStartTotals keeps totals, what the start of the run ref names read of its agent, on that
// run's row, which the run's end reads (EndRun). It is called in the start's transaction, after
// StartRun, so a run the store does not hold is refused.
func (s *Postgres) KeepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals) error {
	if ref.zero() {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), errNoRun)
	}
	encoded, err := json.Marshal(totals)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	tag, err := tx.Exec(ctx, `update step_starts set start_totals = $7 where `+runKey, append(ref.keyArgs(), encoded)...)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("keep the start totals of %s: the store holds no such run", ref.describe())
	}
	return nil
}

// Run reads exactly the stored run ref names, whether open or ended.
func (s *Postgres) Run(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), errNoRun)
	}
	run, err := scanRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts where `+runKey, ref.keyArgs()...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), err)
	}
	return run, true, nil
}

// RunOfNotice resolves an owner-step notice against the issue's current generation.
func (s *Postgres) RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (Run, bool, error) {
	run, err := scanRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts
		where issue = $1 and generation = (select generation from issues where key = $1)
			and task = $2 and kind = $3 and place = $4 and starts = $5`,
		issue, step.Task, step.Kind, step.Place, step.Starts))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of the owner-step of %s %s/%s/%d at attempt %d: %w",
			issue, step.Task, step.Kind, step.Place, step.Starts, err)
	}
	return run, true, nil
}

// LatestRun is the latest run of place on issue, the one of the highest count of starts, whatever
// its generation and its mark, and true; the zero Run and false where the place has none.
func (s *Postgres) LatestRun(ctx context.Context, tx pgx.Tx, issue string, place StepPlace) (Run, bool, error) {
	run, err := scanRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1`, issue, place.Task, place.Kind, place.Place))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("read the latest run of %s %s/%s/%d: %w", issue, place.Task, place.Kind, place.Place, err)
	}
	return run, true, nil
}

// OpenRuns is every open run of each of issues, by issue, kind, place and task, in one read: what
// the end of a step's run reads of the issues one fact touched (workflow's settleRuns), and every
// other reader of the runs that have no end yet. No issues read nothing.
func (s *Postgres) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return queryRuns(ctx, tx, fmt.Sprintf("read the open runs of %v", issues), `select `+runColumns+` from step_starts
		where issue = any($1) and run = 'open' order by issue, kind, place, task, starts`, issues)
}

// Runs is the latest run of each place of each of issues, whatever its mark, by issue, task, kind
// and place, in one read: where the latest run of a place stands (workflow's OpenUncountedRuns),
// and when each place's latest run started (workflow's baselineTold). No issues read nothing.
func (s *Postgres) Runs(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	return queryRuns(ctx, tx, fmt.Sprintf("read the latest runs of %v", issues), `select distinct on (issue, task, kind, place) `+runColumns+`
		from step_starts where issue = any($1) order by issue, task, kind, place, starts desc`, issues)
}

// OpenRunOfRole is the open run of issue that role works, and true; the zero Run and false where
// none is open. The role that works a run is the merger for a merge, the implementer for a retro,
// the issue's own architect for a step of the key owner (OwnerClaim), and the role of the plan step
// at the run's place otherwise (Run.Role). A request that names a claim by its issue and its role
// (an operator's spawn, the controller's agent door) names one run only where the role works one
// open run: where it works two, of two tasks, the read is refused, naming both, so the caller names
// the run another way.
func (s *Postgres) OpenRunOfRole(ctx context.Context, tx pgx.Tx, issue string, role claim.Role) (Run, bool, error) {
	runs, err := queryRuns(ctx, tx, fmt.Sprintf("read the open run of %s's %s", issue, role), `select `+runColumns+` from step_starts
		where issue = $1 and run = 'open' and `+runRole+` = $2 order by task, kind, place, starts limit 2`, issue, string(role))
	switch {
	case err != nil:
		return Run{}, false, err
	case len(runs) == 0:
		return Run{}, false, nil
	case len(runs) > 1:
		return Run{}, false, fmt.Errorf("read the open run of %s's %s: the %s works two open runs, %s and %s; name the run by its task",
			issue, role, role, runs[0].Ref.describe(), runs[1].Ref.describe())
	}
	return runs[0], true, nil
}

// LastRunOfRole is the run role works now or worked last on task of issue at generation: an open
// run first, else the run whose start came last, as RoleLastRun orders them. The generation is
// selected before the run, so a later generation at the same place cannot hide it as Runs does.
// The role is the one the run stored at its start, not the role a later plan gives its place.
// An empty task discovers the task only where one task has a run of role at that generation;
// several tasks are refused, naming their runs, rather than guessing which task's worker to use.
// It answers the zero Run and false where role ran nothing at that generation on the named task.
func (s *Postgres) LastRunOfRole(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role) (Run, bool, error) {
	runs, err := queryRuns(ctx, tx, fmt.Sprintf("read the last run of %s's %s at generation %d on task %q", issue, role, generation, task),
		`select distinct on (task) `+runColumns+` from step_starts
		where issue = $1 and generation = $2 and ($3 = '' or task = $3) and `+runRole+` = $4
		order by task, run = 'open' desc, started_at desc nulls last, starts desc, kind, place limit 2`,
		issue, int64(generation), task, string(role))
	switch {
	case err != nil:
		return Run{}, false, err
	case len(runs) == 0:
		return Run{}, false, nil
	case len(runs) > 1:
		return Run{}, false, fmt.Errorf("read the last run of %s's %s at generation %d: the %s has runs of two tasks (%s and %s), so name the task",
			issue, role, generation, role, runs[0].Ref.describe(), runs[1].Ref.describe())
	}
	return runs[0], true, nil
}

// RunOfClaim is the run of issue that token runs, and true: its open run, and where it runs none
// open, its latest run at generation, the issue's generation, whose start wrote the latest moment,
// a run whose start wrote none coming after every one that wrote one. It is the zero Run and false
// where token runs no such run. A fact a claim reports names the claim and not its run, and its task
// is the task of that run: a report while the run is open, and a late report, after the run's end,
// of the run that ended (its task's step moved on, or a stop ended it), at the issue's generation,
// since a run of an earlier one is no work of the issue as it stands. A claim that runs two open
// runs, a keyed agent of two tasks, answers the one whose start came last.
//
// A run token runs is one that names token (Run.Claim): a start runs its step on the claim the
// plan's agent of that step works under (StepRunClaim, PlaceAgents), a second agent of a
// role on its own numbered claim and a keyed agent of another role on that role's own claim, so
// the claim a run stores is the claim that reports it. A plan step's agent name is no claim: a
// keyed agent of the implementer named on a tester step runs that step on the tester's claim.
func (s *Postgres) RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (Run, bool, error) {
	run, err := scanRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts
		where issue = $1 and claim = $2 and (run = 'open' or generation = $3)
		order by run = 'open' desc, started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation)))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s that %s runs: %w", issue, token, err)
	}
	return run, true, nil
}

// RunOfEntry resolves the run a claim's entry reports, even after that claim starts another run:
// the run of issue at generation that names token (Run.Claim, as RunOfClaim reads it) whose start
// raised entry, the latest start of such runs first. Entry numbers count per issue and role.
func (s *Postgres) RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, entry int64) (Run, bool, error) {
	run, err := scanRun(tx.QueryRow(ctx, `select `+runColumns+` from step_starts
		where issue = $1 and generation = $3 and claim = $2 and entry = $4
		order by started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation), entry))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s at generation %d that %s reports at entry %d: %w", issue, generation, token, entry, err)
	}
	return run, true, nil
}

// RunPhase is the phase of the run of issue that token runs, or last ran, at generation
// (RunOfClaim), and true: the phase of that run's place on its task's line, read from the role the
// run stores (Run.Role, runPlacePhase): retro at a retro, merging at a merge, and at a step the
// phase its role runs as (plan.RunsAs, as PhaseAt reads it on the task's Line): planning,
// implementing, testing, reviewing, accepting at the key owner's acceptance, and step at a step of a
// role the deployment defines. A run keeps the role it started as, so a run whose place a later
// version of the plan gave another role, or whose step it took off the task's line, is of the phase
// it ran as. It is "" and false where token runs no such run, and for a run of a step no plan step
// named when the store's upgrade filled it (store migration 20261207052831), whose role is "".
// Run.Phase is the shared rule: the workflow's reportedRun and the completion route read that
// rule on the run they resolved, and the record route reads it here through RunOfClaim.
func (s *Postgres) RunPhase(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (phase.Phase, bool, error) {
	run, ran, err := s.RunOfClaim(ctx, tx, issue, generation, token)
	if err != nil || !ran {
		return "", false, err
	}
	at, ok := run.Phase()
	return at, ok, nil
}

// Phase is the phase of the run's stored role and place, independent of later plan changes.
func (r Run) Phase() (phase.Phase, bool) { return runPlacePhase(r.Ref.kind, r.Role) }

// StepStands says whether token runs an open run of issue at generation whose place's phase is at
// (runPlacePhase, the phase RunPhase reads of a run, from the role it stores) and whose task is not
// held: its task row is neither held nor stopped (plan_tasks.state; a held task's run stays open
// while its hold stands, and a stop ends its task's run), and a run with no plan rows has no task
// row to hold. It is the one check of whether a delivery or a start queued for the phase at, on run
// generation, is still the work of its claim: the supervisor drops a delivery, and refuses a start's
// launch, that it answers false for (supervise.Deps.StepStands, the daemon's
// workflowRuntime.stepStands), and the outbox finishes a start row it answers false for without
// acting. It reads the runs and the task rows, never the copy of the issue's phase.
func (s *Postgres) StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase) (bool, error) {
	failed := func(err error) error {
		return fmt.Errorf("read whether %s runs a step of %s at %s at generation %d: %w", token, issue, at, generation, err)
	}
	rows, err := tx.Query(ctx, stepStandsSQL, issue, int64(generation), string(token))
	if err != nil {
		return false, failed(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind string
		var role claim.Role
		if err := rows.Scan(&kind, &role); err != nil {
			return false, failed(err)
		}
		if runs, ok := runPlacePhase(kind, role); ok && runs == at {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, failed(err)
	}
	return false, nil
}

// stepStandsSQL is StepStands' read: each open run of the issue $1 at the generation $2 that the
// claim $3 runs, whose task row is neither held nor stopped, with its kind and the role it stores
// (pods.RunRoleSQL), which its place's phase is read from.
var stepStandsSQL = `select r.kind, ` + pods.RunRoleSQL("r") + ` from step_starts r
	where r.issue = $1 and r.generation = $2 and r.claim = $3 and r.run = 'open'
	and not exists (select 1 from plan_tasks t where t.issue = r.issue and t.generation = r.generation and t.task = r.task
		and t.state in ('held', 'stopped'))`

// runPlacePhase is the phase of a run's place on its task's line, kind being the run's kind
// (StepRef.Kind) and role the role it stores (Run.Role): retro at a retro, merging at a merge, and
// at a step accepting for the architect, who works a step only as the key owner's acceptance
// (plan.Supported takes the key owner on acceptance alone), and the phase any other role runs as
// (plan.RunsAs). ok is false for a step of no role, one no plan step named when the store's upgrade
// filled its run. It is the one reading of a run's phase, RunPhase's and StepStands'.
func runPlacePhase(kind string, role claim.Role) (phase.Phase, bool) {
	switch kind {
	case PlaceRetro:
		return phase.Retro, true
	case PlaceMerge:
		return phase.Merging, true
	case PlaceStep:
		switch role {
		case "":
			return "", false
		case claim.RoleArchitect:
			return phase.Accepting, true
		}
		return plan.RunsAs(string(role)), true
	}
	return "", false
}

// queryRuns is every run query answers on args, each read by scanRun; describe names the read in
// an error.
func queryRuns(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]Run, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) { return scanRun(row) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return runs, nil
}

// OwnerTold is whom the owner-step of a step's run reached (MarkOwnerStepTold): the session the
// listener forwarded it to, and the launch generation of the owner's claim where that claim ran in
// that session when the outbox read it, 0 where it did not (the daemon's ownerToldMark). The zero
// OwnerTold reached nobody. Whether the owner's claim as it is ready now holds what the mark
// reached is the workflow's toldThisSession.
type OwnerTold struct {
	Launch  uint64
	Session string
}

// MarkOwnerStepTold records that the owner-step of the run step names reached told, for the
// publish the listener took (the daemon's ownerStepTold, which says what told names). It writes no
// end of that notice: the finish of its row writes that (MarkOwnerStepEnded). It writes only while
// that run is open, so a notice of a run that ended marks nothing. A published row is deleted, so
// this is the one record that a session holds the notice, which the owner's catch-up at a launch
// reads (workflow's claimReady, Run.OwnerTold).
func (s *Postgres) MarkOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef, told OwnerTold) error {
	if ref.zero() {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = $7, owner_told_session = $8
		where `+runKey+` and run = 'open'`, append(ref.keyArgs(), int64(told.Launch), storetext.Text(told.Session))...); err != nil {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), err)
	}
	return nil
}

// MarkOwnerStepEnded records at as the moment the owner-step of the run step names ended: the
// outbox finished its row, told or not, and writes this in the transaction of that finish, where
// the finish's delete removed the row under the outbox's lease (the daemon's finishOwnerStep). It is
// bound to that run as MarkOwnerStepTold is: it writes only while that run is open, so the late end
// of a notice of an earlier run leaves the moment of the run open now as it is. The owner's
// silence runs from the latest of its last step, the run's start and this moment
// (Run.NoticeEndedAt), so a notice that reached no turn opens a silence of its own.
func (s *Postgres) MarkOwnerStepEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error {
	if ref.zero() {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_notice_ended_at = $7
		where `+runKey+` and run = 'open'`, append(ref.keyArgs(), at.UTC())...); err != nil {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), err)
	}
	return nil
}

// ForgetOwnerStepTold clears whom the owner-step of the run step names reached (MarkOwnerStepTold),
// bound to that run as that write is, and leaves the moment its notice ended as it is: the
// workflow's forgetOwnerTold, at a failure of the owner's claim, so the next launch is told again.
func (s *Postgres) ForgetOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef) error {
	if ref.zero() {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = 0, owner_told_session = ''
		where `+runKey+` and run = 'open'`, ref.keyArgs()...); err != nil {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), err)
	}
	return nil
}

// StepEntry is one run of a step of an issue: the place it runs at and the count of starts of that
// place that began it (StepRef.Starts). The zero StepEntry is no run the record counts.
type StepEntry struct {
	Place  StepPlace
	Starts int64
}

// OpenStep is the run of a step of issue that has no end yet whose start wrote the latest moment,
// a run whose start wrote none coming after every one that wrote one. A start of the step the
// issue stands in is such a start: it first ends each run of the issue that is over (workflow's
// startStep), then writes the moment now. An issue can have several runs open at once, of several
// places, since the fact's settle ends each run when its own end rule holds (workflow's
// settleRuns): a run whose place no step of its walk holds stays open beside the issue's current
// run until a settle of the issue ends it (workflow's endOffWalk). A run the daemon's boot opened
// for a step that started under an earlier release (OpenUncountedStep) is open as any other, and is
// answered with the count it was opened at: 0 where the place had no run. It is the zero StepEntry
// where no run is open. An architect's request about the step an issue stands in names the run its
// route read here, and the fact refuses it where another run stands under the fact lock (sign_off,
// request_backward_move).
func (s *Postgres) OpenStep(ctx context.Context, tx pgx.Tx, issue string) (StepEntry, error) {
	var entry StepEntry
	err := tx.QueryRow(ctx, `select task, kind, place, starts from step_starts where issue = $1 and run = 'open'
		order by started_at desc nulls last, task, kind, place limit 1`, issue).Scan(&entry.Place.Task, &entry.Place.Kind, &entry.Place.Place, &entry.Starts)
	if errors.Is(err, pgx.ErrNoRows) {
		return StepEntry{}, nil
	}
	if err != nil {
		return StepEntry{}, fmt.Errorf("read the open step of %s: %w", issue, err)
	}
	return entry, nil
}

// EndRun is the end of the run ref names, in the transaction that writes that run's end. An open
// run it marks ended, and answers that run, marked, and true. It marks nothing otherwise, and
// answers false: the run's end was written already, since the settle of an earlier fact ended it.
// The update locks the row, so two transactions that end one run at one time end it once: the
// second finds no open run once the first commits.
func (s *Postgres) EndRun(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), errNoRun)
	}
	run, err := scanRun(tx.QueryRow(ctx, `update step_starts set run = 'ended' where `+runKey+` and run = 'open'
		returning `+runColumns, ref.keyArgs()...))
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), err)
	}
	return run, true, nil
}

// OpenUncountedStep opens, at the daemon's boot, the run at place on issue that no start of this
// release counted, as a start opens a run (insertRun), with what start names: at the count 0 for a
// place with no run, a step that started under the release before this one deployed, and at the
// count after the latest run's where that run reads RunUncounted, a step an earlier release started
// after a rollback, which it marks ended first, so the record of the run that row counted keeps its
// own id. The run it opens stands for that one, so it keeps the entry that run holds, which the
// store's upgrade filled from the phases row that stands for its step (store migration
// 20261207052831), where start names none: the entry the earlier release raised is the one its
// worker stands on. A place with no run has no run to keep it from, so there the run takes the
// entry facts of that row, as that upgrade's fill takes them for a run it finds (legacyRowEntry): the release
// before raised its worker's entry on that row, and every reader of this release reads it from the
// run. No start read the run's agent, so the run keeps no start totals, and no owner-step of it has
// reached anybody. The run's end is then the end of an open run (EndRun), under the id of that
// count, and the next start of the place counts one more. It queues nothing. It answers false, and
// writes nothing, where the place's latest run is open or ended: a start of this release counted
// that run, or a boot before this one opened it. A start that names no claim is refused, as
// StartRun refuses it. A zero task identity or a place with no kind is refused before any SQL.
func (s *Postgres) OpenUncountedStep(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (bool, error) {
	describe := fmt.Sprintf("open the uncounted step of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if task.zero() {
		return false, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	if place.Kind == "" {
		return false, fmt.Errorf("%s: the place names no kind of step", describe)
	}
	if start.Claim == "" {
		return false, fmt.Errorf("%s: the start names no claim, and every run names the claim that runs it", describe)
	}
	var latest StepRef
	var mark StepRun
	var generation int64
	var kept RunEntry
	var from string
	err := tx.QueryRow(ctx, `select issue, generation, task, kind, place, starts, run, entry, entry_task, given_task, entry_from, entry_moved_back
		from step_starts where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1 for update`,
		task.issue, task.id, place.Kind, place.Position).Scan(&latest.task.issue, &generation, &latest.task.id, &latest.kind, &latest.place, &latest.starts, &mark,
		&kept.Entry, &kept.Task, &kept.Given, &from, &kept.MovedBack)
	starts := int64(0)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if start.Entry == (RunEntry{}) {
			if start.Entry, err = legacyRowEntry(ctx, tx, task.issue, task.generation, place.StepPlace(task.id)); err != nil {
				return false, fmt.Errorf("%s: %w", describe, err)
			}
		}
	case err != nil:
		return false, fmt.Errorf("%s: %w", describe, err)
	case mark != RunUncounted:
		return false, nil
	default:
		latest.task.generation = uint64(generation)
		if _, err := tx.Exec(ctx, `update step_starts set run = 'ended' where `+runKey, latest.keyArgs()...); err != nil {
			return false, fmt.Errorf("%s: end %s: %w", describe, latest.describe(), err)
		}
		starts = latest.starts + 1
		kept.From = phase.Phase(from)
		if start.Entry == (RunEntry{}) {
			start.Entry = kept
		}
	}
	if _, err := insertRun(ctx, tx, describe, task, place, starts, start); err != nil {
		return false, err
	}
	return true, nil
}

// legacyRowEntry is the entry facts the release before this one raised for the step at place on
// issue, on the phases row it read the step's worker's entry from: the row of that step, of the
// role that works it at generation (step_run_role, the rule each run's role is written by), else
// that role's row of no step, which stood for the step's row until the step's entry moved it there
// (RoleRowAt's rule at that release, Store.MovePhaseToStep); the zero RunEntry where that row holds
// no entry or there is no such row. It reads the columns store migration 20261207052831's fill
// copies onto each run it finds, from the same row by the same rule, so a run the boot opens for a place with no run
// (OpenUncountedStep) holds what the release before's worker stood on. No write of this release
// changes a worker's entry columns (Postgres.PutPhase), so what it reads is what that release wrote.
func legacyRowEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, place StepPlace) (RunEntry, error) {
	if generation > maxInt64 {
		return RunEntry{}, fmt.Errorf("read the entry the release before raised on the row of %s %s/%s/%d: generation %d is above the store's range",
			issue, place.Task, place.Kind, place.Place, generation)
	}
	var entry RunEntry
	var from string
	err := tx.QueryRow(ctx, `select p.entry, p.entry_task, coalesce(p.entry_given_task, ''), coalesce(p.entry_from, ''), p.entry_moved_back
		from phases p
		where p.issue = $1 and p.role = step_run_role($1, $2, $3, $4, $5)
			and (p.step_task = $3 and p.step_place = $5 or p.step_task = '' and p.step_place = 0)
		order by p.step_task = '' limit 1`,
		issue, int64(generation), place.Task, place.Kind, place.Place).Scan(&entry.Entry, &entry.Task, &entry.Given, &from, &entry.MovedBack)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunEntry{}, nil
	}
	if err != nil {
		return RunEntry{}, fmt.Errorf("read the entry the release before raised on the row of %s %s/%s/%d: %w",
			issue, place.Task, place.Kind, place.Place, err)
	}
	if entry.Entry <= 0 {
		return RunEntry{}, nil
	}
	entry.From = phase.Phase(from)
	return entry, nil
}

// scanRun reads one row of runColumns.
func scanRun(row pgx.Row) (Run, error) {
	var run Run
	var generation, launch int64
	var task string
	var entryFrom string
	var repo *string
	var number *int
	var at, ended *time.Time
	var kept, totals []byte
	if err := row.Scan(&run.Ref.task.issue, &generation, &task, &run.Ref.kind, &run.Ref.place, &run.Ref.starts, &run.Claim,
		&run.Entry.Entry, &run.Entry.Task, &run.Entry.Given, &entryFrom, &run.Entry.MovedBack, &run.PlanArtifact, &run.PlanVersion,
		&run.Branch, &repo, &number, &at, &run.Mark, &kept, &totals, &launch, &run.OwnerTold.Session, &ended, &run.Role); err != nil {
		return Run{}, err
	}
	run.Ref.task = TaskID{issue: run.Ref.task.issue, generation: uint64(generation), id: task}
	run.Entry.From = phase.Phase(entryFrom)
	run.OwnerTold.Launch = uint64(launch)
	if repo != nil && number != nil {
		run.PullRequest = &RunPullRequest{Repo: *repo, Number: *number}
	}
	if at != nil {
		run.StartedAt = at.UTC()
	}
	if ended != nil {
		run.NoticeEndedAt = ended.UTC()
	}
	if kept != nil {
		if err := json.Unmarshal(kept, &run.Kept); err != nil {
			return Run{}, fmt.Errorf("read the kept start of %s: %w", run.Ref.describe(), err)
		}
	}
	if totals != nil {
		run.StartTotals = new(StartTotals)
		if err := json.Unmarshal(totals, run.StartTotals); err != nil {
			return Run{}, fmt.Errorf("read the start totals of %s: %w", run.Ref.describe(), err)
		}
	}
	return run, nil
}
