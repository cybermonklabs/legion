package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// RetroOutcome is how a retro Legion ran as a task of no phase, after its issue's close or beside
// its merge, ended: the retro's own report took it (RetroOutcomePassed), or something other than a
// report ended it (RetroOutcomeStopped): the 24-hour bound, a `todo` that put the issue back in
// the workflow, the merger's return of the issue out of merging, or the start of a next change of
// the issue. It is "" while the retro is open, and in a row that holds no retro of no phase.
type RetroOutcome string

const (
	RetroOutcomePassed  RetroOutcome = "passed"
	RetroOutcomeStopped RetroOutcome = "stopped"
)

// RetroEndCause is what ended a retro of no phase: its report (RetroEndReport), its bound
// (RetroEndBound), the issue's return to `todo` (RetroEndTodo), the merger's return of the issue
// out of merging (RetroEndReturn), or the start of a next change of the issue, which takes it into
// a new generation while an earlier run's retro, beside the merge or after the close, is open
// (RetroEndNextChange). It is "" exactly where the outcome is, while the retro is open.
type RetroEndCause string

const (
	RetroEndReport RetroEndCause = "report"
	RetroEndBound  RetroEndCause = "bound"
	RetroEndTodo   RetroEndCause = "todo"
	RetroEndReturn RetroEndCause = "return"
	// RetroEndNextChange is the end of a run's open retro of no phase at the start of the issue's
	// next change (workflow's StartNextChange), which takes the issue into a new generation whose
	// issue takes no task of that retro (RetroTaskHolds), as RetroEndReturn is the end of a retro
	// beside the merge at the merger's return out of merging. The retro it ends is the one beside
	// the merge where the change leaves verifying, or the one after the close where a request for
	// new work starts the change at done.
	RetroEndNextChange RetroEndCause = "next_change"
)

// RunRetro is the one row of table run_retros for an issue and a run (its generation): when the
// run started, the line it walks and its completion rules, and, read from its tasks' retros
// (TaskRetro), when a retro step of the run first started. It is the one source of the rule that an
// issue whose last run had its retro gets none after its close. Migration
// 20261126164240_run_retros adds the table and fills each recorded issue's current run from what the
// database held then; migration 20261218032037_task_retros moves each run's retro to the task whose
// retro it is. From then on the methods below are its one writer and its one reader.
//
// StartedAt is when the run first started: its own first phase, or the first phase of an issue
// beneath it, or the start of its retro step where the record held no row of the run then (the
// record a release before wrote of a run that runs at the release), or, where the record held
// merges of the issue's set at that start while the run had no start, the earliest known merged_at
// among them, so each merge the run counted then stays a merge of the run (workflow's runStart).
// A merge with no merged_at counts at any start and does not move it.
// RetroStartedAt is when a retro step of any task of the run first started, whatever its result and
// whether before the close or after, and nil while none has (the earliest TaskRetro.RetroStartedAt).
//
// RetroBesideMerge is the line the run walks (migration 20261201090000_run_retro_beside_merge):
// true where the pass of a task's last step moves that task into merging and gives its retro to
// its agent beside the merger, as a task of no phase on its row of task_retros, which the retro
// after a close takes too; false where that pass moves the issue into retro, whose completion moves
// it into merging. The migration wrote false on every row it found. A run's start writes true where
// its first phase starts it, and false where the start of its retro step writes it for a run with
// no row (MarkRunStarted).
type RunRetro struct {
	Issue            string
	Generation       uint64
	Tree             string
	StartedAt        time.Time
	RetroStartedAt   *time.Time
	RetroBesideMerge bool
	TaskAttestations bool
}

// RetroHad is whether a retro step of the run has started: the fact the close reads to decide
// that the run's retro was held. It does not say the retro was after a close.
func (r RunRetro) RetroHad() bool { return r.RetroStartedAt != nil }

// TaskRetro is the one row of table task_retros for an issue, a run and a task that merges by
// itself (R13): when the task's retro step first started, and, for the retro of no phase Legion
// opened on it after the issue's close or beside the task's merge, the moment it opened, its bound,
// the claim of its agent, its end and how it ended. Task is plan.DefaultTask for a run with no plan
// rows. It is what the outbox start, the completion route, the linger and the pod gate stand
// behind.
//
// OpenedAt, BoundAt, Agent and Entry belong to the retro of no phase. OpenedAt is when it opened,
// BoundAt is RetroAfterCloseBound after the retro step's start, and Agent is the claim token of its
// agent. Entry is the phase entry of a retro already running at the close (its completion is taken
// on that entry), 0 otherwise. EndedAt, Outcome and EndedBy are set together when it ends. The
// table's checks hold each of these pairings, so a row that breaks one is refused at its write
// rather than read back.
type TaskRetro struct {
	Issue          string
	Generation     uint64
	Task           string
	Tree           string
	RetroStartedAt time.Time
	OpenedAt       *time.Time
	BoundAt        *time.Time
	Agent          claim.Token
	Entry          int64
	EndedAt        *time.Time
	Outcome        RetroOutcome
	EndedBy        RetroEndCause
}

// AfterClose is whether the row carries a retro of no phase Legion opened, after the issue's close
// or beside the task's merge (OpenRetroAfterClose opens both).
func (r TaskRetro) AfterClose() bool { return r.OpenedAt != nil }

// Open is whether the retro of no phase, after the close or beside the merge, is open: opened and
// not ended. The pod gate, the linger and the completion route all ask it.
func (r TaskRetro) Open() bool { return r.OpenedAt != nil && r.EndedAt == nil }

// EndedHow is how the retro of no phase of an ended row ended, as a refusal of a report that came
// after its end names it: by its report, at its bound (that moment, in UTC) with no report, when
// the issue was set back to todo, when the merger sent the work back, or when a next change of the
// issue started.
func (r TaskRetro) EndedHow() string {
	switch r.EndedBy {
	case RetroEndBound:
		return fmt.Sprintf("at its bound, %s, with no report", r.BoundAt.UTC().Format(time.RFC3339))
	case RetroEndTodo:
		return "when the issue was set back to todo"
	case RetroEndReturn:
		return "when the merger sent the work back"
	case RetroEndNextChange:
		return "when a next change of the issue started"
	}
	return "by its report"
}

// runRetroColumns is every column of a run's row in the order scanRunRetro reads them, its first
// retro start read from its tasks' retros, on a run_retros row named r.
const runRetroColumns = `r.issue, r.generation, r.tree, r.started_at,
	(select min(t.retro_started_at) from task_retros t where t.issue = r.issue and t.generation = r.generation),
	r.retro_beside_merge, r.task_attestations`

// taskRetroColumns is every column of task_retros in the order scanTaskRetro reads them.
const taskRetroColumns = `issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry,
	ended_at, outcome, ended_by`

// MarkRunStarted records that the run (issue, generation) of tree started at at, keeping the
// earliest start the row already holds; a row that already holds that tree and a start no later
// is left unwritten. Its callers are the workflow's transition out of `admitted` and each
// ancestor of the issue that moved, and the start of a retro step of a run the record holds no
// row of, which writes that run's start before its retro's (workflow's markRunStartedAtRetro). A
// row it inserts walks the line besideMerge names (RunRetro.RetroBesideMerge): the retro beside
// the merge for a run its first phase starts, and the line of the release before for a run whose
// retro step starts with no row, which stands in that retro now. Its completion rules
// (RunRetro.TaskAttestations) are the column's default for a run its first phase starts, the task
// attestations as migration 20261206214137 sets it, and false for a run whose retro step starts
// with no row, a run of the release before, which keeps that release's rules. A row it finds
// keeps its line and its rules, which only the run's first write chooses.
func (s *Postgres) MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time, besideMerge bool) error {
	const conflict = `
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at)
		where run_retros.tree is distinct from excluded.tree or excluded.started_at < run_retros.started_at`
	query := `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, $2, $3, $4, $5)` + conflict
	if !besideMerge {
		query = `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		values ($1, $2, $3, $4, $5, false)` + conflict
	}
	if _, err := tx.Exec(ctx, query, issue, int64(generation), tree, at, besideMerge); err != nil {
		return fmt.Errorf("mark run %d of %s started: %w", generation, issue, err)
	}
	return nil
}

// MarkRetroStarted records that the retro step of task, a task of the run, started at at, keeping
// the first start its row already holds. It is written in the transaction that writes the retro's
// step start, after the run's own start, which the workflow writes first where the record holds no
// row of the run (workflow's markRunStartedAtRetro, by the rule of a first phase's start,
// MarkRunStarted), so it records the retro's start alone and writes no start of the run: a run with
// no row is refused. The task's row takes the run's tree.
func (s *Postgres) MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) error {
	tag, err := tx.Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at)
		select issue, generation, $3, tree, $4 from run_retros where issue = $1 and generation = $2
		on conflict (issue, generation, task) do update set retro_started_at = task_retros.retro_started_at`,
		issue, int64(generation), task, at)
	if err != nil {
		return fmt.Errorf("mark the retro of task %s of run %d of %s started: %w", task, generation, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark the retro of task %s of run %d of %s started: the record holds no row of that run", task, generation, issue)
	}
	return nil
}

// OpenRetroAfterClose opens the retro of no phase of task, a task of the run, after the issue's
// close or beside the task's merge: openedAt, the bound it ends at, the claim token of its agent and
// the entry of a retro already running at the close (0 otherwise), in tree. A task opens one such
// retro at most, and only once its row holds the retro's start (MarkRetroStarted, which the bound
// counts from): a task with no row, and one whose retro of no phase was opened already, are refused.
func (s *Postgres) OpenRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, tree string,
	openedAt, boundAt time.Time, agent claim.Token, entry int64) error {
	tag, err := tx.Exec(ctx, `update task_retros set tree = $4, opened_at = $5, bound_at = $6, agent = $7, entry = $8
		where issue = $1 and generation = $2 and task = $3 and opened_at is null`,
		issue, int64(generation), task, tree, openedAt, boundAt, string(agent), entry)
	if err != nil {
		return fmt.Errorf("open the retro of no phase of task %s of %s run %d: %w", task, issue, generation, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("open the retro of no phase of task %s of %s run %d: the record holds no retro start of that task, or its retro of no phase was opened already",
			task, issue, generation)
	}
	return nil
}

// DropRetroQueued deletes from the outbox the queued retro_bound row of the retro of task of run
// generation of issue, and every queued supervise start of that run's retro of task: called when
// the merger's return stops that open retro beside its merge, so no bound or start of it stays
// queued. A start names its task in planTask (the workflow's handRetroTask, for the retro beside
// the merge of a task of a plan), and a start that names none, of a run with no plan rows, is its
// one task's. A retro_bound row written before migration 20261218032037_task_retros names no task:
// it is the retro of the run's one task that merges, so it goes too.
func (s *Postgres) DropRetroQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and (
		(kind = 'retro_bound' and payload->>'generation' = $2 and coalesce(payload->>'task', $3) = $3)
		or (kind = 'supervise' and payload->>'op' = 'start' and payload->>'retroRun' = $2
			and coalesce(payload->>'planTask', '') in ('', $3))
	)`, issue, fmt.Sprintf("%d", generation), task); err != nil {
		return fmt.Errorf("drop queued retro rows of task %s of %s run %d: %w", task, issue, generation, err)
	}
	return nil
}

// RetroTaskHolds is whether issue, as the record holds it, takes the task of the open retro of its
// run run of task, a task of no phase; task is the retro's task as the plan of run holds it, nil
// for a run with no plan rows or a task it no longer holds. Out of the workflow it holds: the retro
// after the close. At that run's generation, the retro beside the merge holds while its own task
// stands at its merge or its retro or is done at its merge, whatever its plan's other tasks do
// (R13: each task that merges by itself has its retro beside its own merge, while the issue stands
// where its tasks put it), and, for a run with no plan rows, while the issue stands in merging or
// verifying (StandsIn), which a hold at the merge keeps. Anywhere else in the workflow the issue
// takes no retro task: a return out of merging stops the open retro beside that merge, a todo into
// a new run ends any open retro, and a later run, a next change's among them, takes no task of an
// earlier run's retro.
func RetroTaskHolds(issue Issue, run uint64, task *PlanTask) bool {
	switch {
	case !InWorkflow(issue):
		return true
	case issue.Generation != run, issue.Hold != nil && issue.Hold.Reason == HoldForChildren:
		return false
	case task != nil && (task.State == TaskDone || task.Place.Kind == PlaceMerge || task.Place.Kind == PlaceRetro):
		return true
	}
	return StandsIn(issue, phase.Merging, phase.Verifying)
}

// planReader reads the plan of a run (Store.Plan).
type planReader interface {
	Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*StoredPlan, error)
}

// TaskRetroHolds is RetroTaskHolds for retro, its task read from the plan of its run.
func TaskRetroHolds(ctx context.Context, tx pgx.Tx, plans planReader, issue Issue, retro TaskRetro) (bool, error) {
	stored, err := plans.Plan(ctx, tx, issue.Key, retro.Generation)
	if err != nil {
		return false, err
	}
	var task *PlanTask
	if row, ok := stored.TaskOf(retro.Task); ok {
		task = &row
	}
	return RetroTaskHolds(issue, retro.Generation, task), nil
}

// RetroName is what each text an agent or an operator reads calls the retro of no phase of run
// run of issue, the record as the caller read it: while issue is still at that run's generation,
// the retro beside the merge while it is in the workflow, and the retro after the close once it has
// left it. Once a todo took issue into a later run its record says nothing of where it stood in run
// run, which ended either kind of retro, so the name is the one true of both: the retro of no phase.
func RetroName(issue Issue, run uint64) string {
	switch {
	case issue.Generation != run:
		return "retro of no phase"
	case InWorkflow(issue):
		return "retro beside the merge"
	}
	return "retro after the close"
}

// EndRetroAfterClose ends the open retro of no phase of task, after a close or beside its merge,
// with outcome and cause. It answers the row it ended and true, or the zero row and false where the
// retro is not open (already ended, or never opened), which a repeat of the same end is.
func (s *Postgres) EndRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string,
	endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (TaskRetro, bool, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `update task_retros set ended_at = $4, outcome = $5, ended_by = $6
		where issue = $1 and generation = $2 and task = $3 and opened_at is not null and ended_at is null returning `+taskRetroColumns,
		issue, int64(generation), task, endedAt, string(outcome), string(cause)))
	if errors.Is(err, pgx.ErrNoRows) {
		return TaskRetro{}, false, nil
	}
	if err != nil {
		return TaskRetro{}, false, fmt.Errorf("end the retro of no phase of task %s of %s run %d: %w", task, issue, generation, err)
	}
	return row, true, nil
}

// RunRetro is the row of the issue's run generation, nil for none.
func (s *Postgres) RunRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*RunRetro, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros r where r.issue = $1 and r.generation = $2`,
		issue, int64(generation)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read run %d of %s: %w", generation, issue, err)
	}
	return &row, nil
}

// NewestRunRetro is the issue's row of its newest run, nil for none: the run a close owes or keeps
// the retro of.
func (s *Postgres) NewestRunRetro(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros r
		where r.issue = $1 order by r.generation desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest run of %s: %w", issue, err)
	}
	return &row, nil
}

// TaskRetro is the retro of task of the issue's run generation, nil where that task's retro step
// never started.
func (s *Postgres) TaskRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (*TaskRetro, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `select `+taskRetroColumns+` from task_retros where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the retro of task %s of run %d of %s: %w", task, generation, issue, err)
	}
	return &row, nil
}

// RetrosOfRun is the retro of each task of the issue's run generation whose retro step started, in
// task order.
func (s *Postgres) RetrosOfRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]TaskRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the retros of run %d of %s", generation, issue),
		`select `+taskRetroColumns+` from task_retros where issue = $1 and generation = $2 order by task`, issue, int64(generation))
}

// OpenRetroOfAgent is the open retro of no phase of the issue's run generation whose agent is
// agent, the one opened first where two tasks' retros share that agent, nil for none: the retro a
// completion, or a start, of that agent's claim serving that run is of.
func (s *Postgres) OpenRetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, generation uint64, agent claim.Token) (*TaskRetro, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `select `+taskRetroColumns+` from task_retros
		where issue = $1 and generation = $2 and agent = $3 and opened_at is not null and ended_at is null
		order by opened_at, task limit 1`, issue, int64(generation), string(agent)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open retro of %s of run %d of %s: %w", agent, generation, issue, err)
	}
	return &row, nil
}

// NewestRetroOfAgent is the retro of no phase of the issue's newest run that holds one whose agent
// is agent, open or ended, the open one first and then the one opened last, nil for none: the retro
// a completion of that agent's claim is read against.
func (s *Postgres) NewestRetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, agent claim.Token) (*TaskRetro, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `select `+taskRetroColumns+` from task_retros
		where issue = $1 and agent = $2 and opened_at is not null
		order by generation desc, (ended_at is null) desc, opened_at desc, task limit 1`, issue, string(agent)))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest retro of %s of %s: %w", agent, issue, err)
	}
	return &row, nil
}

// NewestRetroAfterClose is a retro of no phase of the issue's newest run that holds one, open or
// ended, nil for none: the open one first, then the one opened last.
func (s *Postgres) NewestRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string) (*TaskRetro, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `select `+taskRetroColumns+` from task_retros
		where issue = $1 and opened_at is not null order by generation desc, (ended_at is null) desc, opened_at desc, task limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest retro after a close of %s: %w", issue, err)
	}
	return &row, nil
}

// OpenRetrosOfIssue is the issue's open retros of no phase, after its close or beside a task's
// merge, newest run first, then by opening. They are of one run: the issue's next run ends them
// first (RetroEndTodo, or RetroEndNextChange at a next change).
func (s *Postgres) OpenRetrosOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]TaskRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the open retros after a close of %s", issue),
		`select `+taskRetroColumns+` from task_retros where issue = $1 and opened_at is not null and ended_at is null
		order by generation desc, opened_at, task`, issue)
}

// OpenRetrosOfTree is every open retro after a close of the tree's issues, by bound, then by
// issue, so the first is the one due first.
func (s *Postgres) OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]TaskRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the open retros after a close of tree %s", tree),
		`select `+taskRetroColumns+` from task_retros where tree = $1 and opened_at is not null and ended_at is null
		order by bound_at, issue, generation, task`, tree)
}

// TreeTakesRetroWake is whether the architect of tree's root takes the wake of a retro's finding at
// now, the caller's clock: a retro after the close of an issue of the tree is open, or one ended no
// earlier than pods.RetroWakeWindow before now, whatever the tree's linger (pods.RetroWakeHoldsSQL,
// which the pod gate embeds too). A retro's agent publishes its finding and reports a moment later,
// so the wake of the finding can come after the report ended the tree's last open retro, for as
// long as Envoy keeps the message.
func (s *Postgres) TreeTakesRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var takes bool
	if err := tx.QueryRow(ctx, `select `+pods.RetroWakeHoldsSQL("$1", "$2::timestamptz"), tree, now).Scan(&takes); err != nil {
		return false, fmt.Errorf("read whether the root architect of tree %s takes a retro's wake: %w", tree, err)
	}
	return takes, nil
}

// RetrosOfTreeEndedSince is every retro after a close of the tree's issues that ended at since or
// later, by its end, then by issue: the retros whose claims and workspaces a tree past its linger
// still owes the close of once they have ended (the workflow's closeAfterRetros), with since the
// linger's deadline.
func (s *Postgres) RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]TaskRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the retros after a close of tree %s ended since %s", tree, since.UTC().Format(time.RFC3339)),
		`select `+taskRetroColumns+` from task_retros where tree = $1 and opened_at is not null and ended_at >= $2
		order by ended_at, issue, generation, task`, tree, since)
}

// CarryRunRetro copies the run's start and the line it walks from generation fromGen to toGen of
// the same issue, in toTree, and the retro start of each of its tasks: a carried orphan's run is its
// new tree's from then on, and the bump of its generation must not lose the facts the close and the
// walk read of the run. A run with no row carries nothing, since it never started, and a row toGen
// already holds keeps the earlier start of the two and the line of the one that started first; a
// task's retro keeps its first start. A retro of no phase opened on fromGen is not carried: it stays
// fromGen's, and the next run ends it.
func (s *Postgres) CarryRunRetro(ctx context.Context, tx pgx.Tx, issue string, fromGen, toGen uint64, toTree string) error {
	if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		select issue, $3, $4, started_at, retro_beside_merge, task_attestations from run_retros where issue = $1 and generation = $2
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at),
		retro_beside_merge = case when excluded.started_at < run_retros.started_at
			then excluded.retro_beside_merge else run_retros.retro_beside_merge end,
		task_attestations = case when excluded.started_at < run_retros.started_at
			then excluded.task_attestations else run_retros.task_attestations end`,
		issue, int64(fromGen), int64(toGen), toTree); err != nil {
		return fmt.Errorf("carry run %d of %s to run %d in %s: %w", fromGen, issue, toGen, toTree, err)
	}
	if _, err := tx.Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at)
		select issue, $3, task, $4, retro_started_at from task_retros where issue = $1 and generation = $2
		on conflict (issue, generation, task) do update set tree = excluded.tree,
		retro_started_at = least(task_retros.retro_started_at, excluded.retro_started_at)`,
		issue, int64(fromGen), int64(toGen), toTree); err != nil {
		return fmt.Errorf("carry the retro starts of run %d of %s to run %d in %s: %w", fromGen, issue, toGen, toTree, err)
	}
	return nil
}

// queryTaskRetros is every row query answers, in its order; describe names the read in an error.
func queryTaskRetros(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]TaskRetro, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskRetro, error) { return scanTaskRetro(row) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return out, nil
}

// scanRunRetro reads one row of runRetroColumns, each moment in UTC as the rest of the record
// reads its moments.
func scanRunRetro(row scanner) (RunRetro, error) {
	var r RunRetro
	var generation int64
	if err := row.Scan(&r.Issue, &generation, &r.Tree, &r.StartedAt, &r.RetroStartedAt, &r.RetroBesideMerge, &r.TaskAttestations); err != nil {
		return RunRetro{}, err
	}
	r.Generation = uint64(generation)
	r.StartedAt = r.StartedAt.UTC()
	inUTC(r.RetroStartedAt)
	return r, nil
}

// scanTaskRetro reads one row of taskRetroColumns, each moment in UTC.
func scanTaskRetro(row scanner) (TaskRetro, error) {
	var r TaskRetro
	var generation int64
	var agent, outcome, endedBy string
	if err := row.Scan(&r.Issue, &generation, &r.Task, &r.Tree, &r.RetroStartedAt, &r.OpenedAt, &r.BoundAt,
		&agent, &r.Entry, &r.EndedAt, &outcome, &endedBy); err != nil {
		return TaskRetro{}, err
	}
	r.Generation, r.Agent, r.Outcome, r.EndedBy = uint64(generation), claim.Token(agent), RetroOutcome(outcome), RetroEndCause(endedBy)
	r.RetroStartedAt = r.RetroStartedAt.UTC()
	inUTC(r.OpenedAt)
	inUTC(r.BoundAt)
	inUTC(r.EndedAt)
	return r, nil
}

// inUTC sets the moment at points to, where it points to one, in UTC.
func inUTC(at *time.Time) {
	if at != nil {
		*at = at.UTC()
	}
}
