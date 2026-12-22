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
// the workflow, its task's leaving its merge, or the start of a next change of the issue. It is ""
// while the retro is open, and in a row that holds no retro of no phase.
type RetroOutcome string

const (
	RetroOutcomePassed  RetroOutcome = "passed"
	RetroOutcomeStopped RetroOutcome = "stopped"
)

// RetroEndCause is what ended a retro of no phase: its report (RetroEndReport), its bound
// (RetroEndBound), the issue's return to `todo` (RetroEndTodo), a move of its task out of its merge
// (RetroEndReturn, RetroEndRestart, RetroEndMergeMoved), or the start of a next change of the
// issue, which takes it into a new generation while an earlier run's retro, beside the merge or
// after the close, is open (RetroEndNextChange). It is "" exactly where the outcome is, while the
// retro is open.
type RetroEndCause string

const (
	RetroEndReport RetroEndCause = "report"
	RetroEndBound  RetroEndCause = "bound"
	RetroEndTodo   RetroEndCause = "todo"
	// RetroEndReturn is the end of a retro beside the merge at the merger's move of the issue back
	// out of merging into its steps (workflow's transition).
	RetroEndReturn RetroEndCause = "return"
	// RetroEndRestart is the end of a retro beside the merge when its task, stopped at its merge,
	// starts again at its first step, or waits at no act for a need, at a person's todo or a later
	// version of the plan (workflow's startAtFirstStep).
	RetroEndRestart RetroEndCause = "restart"
	// RetroEndMergeMoved is the end of a retro beside the merge when a later version of the plan
	// moves the merge away from its task, by removing that task or by making another task need it
	// (workflow's writeVersion).
	RetroEndMergeMoved RetroEndCause = "merge_moved"
	// RetroEndNextChange is the end of a run's open retro of no phase at the start of the issue's
	// next change (workflow's StartNextChange), which takes the issue into a new generation whose
	// issue takes no task of that retro (RetroTaskHolds), as RetroEndReturn is the end of a retro
	// beside the merge at the merger's return out of merging. The retro it ends is the one beside
	// the merge where the change leaves verifying, or the one after the close where a request for
	// new work starts the change at done.
	RetroEndNextChange RetroEndCause = "next_change"
)

// RunRetro is the one row of table run_retros for an issue and a run (its generation): when the
// run started, when its retro started, and, for a retro of no phase, opened after the issue's close
// or beside its merge, the moment it opened, its bound, the claim of its agent, its end and how it
// ended. It is the one source of the rule that an issue whose last run had its retro gets none after its
// close and of every fence that rule's retro stands behind: the outbox start, the completion
// route, the linger and the pod gate. Migration 20261126164240_run_retros adds the table and
// fills each recorded issue's current run from what the database held then; from then on the
// methods below are its one writer and its one reader.
//
// StartedAt is when the run first started: its own first phase, or the first phase of an issue
// beneath it, or the start of its retro step where the record held no row of the run then (the
// record a release before wrote of a run that runs at the release), or, where the record held
// merges of the issue's set at that start while the run had no start, the earliest known merged_at
// among them, so each merge the run counted then stays a merge of the run (workflow's runStart).
// A merge with no merged_at counts at any start and does not move it.
// RetroStartedAt is when a retro step of the run first started, whatever its result and whether
// before the close or after, and nil while none has. OpenedAt, BoundAt, Agent and Entry belong to
// the retro of no phase, opened after the close or beside the merge. OpenedAt is when it opened,
// BoundAt is RetroAfterCloseBound after the retro step's start, and Agent is the claim token of
// its agent. Entry is the phase entry of a retro already running at the close (its completion is
// taken on that entry), 0 otherwise. EndedAt, Outcome and EndedBy are set together when it ends.
// The table's checks hold each of these pairings, so a row that breaks one is refused at its
// write rather than read back.
//
// RetroBesideMerge is the line the run walks (migration 20261201090000_run_retro_beside_merge):
// true where the pass of its task's last step moves the issue into merging and gives the retro to
// its agent beside the merger, as a task of no phase on this row, which the retro after a close
// takes too; false where that pass moves the issue into retro, whose completion moves it into
// merging. The migration wrote false on every row it found. A run's start writes true where its
// first phase starts it, and false where the start of its retro step writes it for a run with no
// row (MarkRunStarted).
type RunRetro struct {
	Issue            string
	Generation       uint64
	Tree             string
	StartedAt        time.Time
	RetroStartedAt   *time.Time
	OpenedAt         *time.Time
	BoundAt          *time.Time
	Agent            claim.Token
	Entry            int64
	EndedAt          *time.Time
	Outcome          RetroOutcome
	EndedBy          RetroEndCause
	RetroBesideMerge bool
	TaskAttestations bool
}

// RetroHad is whether a retro step of the run has started: the fact the close reads to decide
// that the run's retro was held. It does not say the retro was after a close.
func (r RunRetro) RetroHad() bool { return r.RetroStartedAt != nil }

// AfterClose is whether the row carries a retro of no phase Legion opened, after the issue's close
// or beside its merge (OpenRetroAfterClose opens both).
func (r RunRetro) AfterClose() bool { return r.OpenedAt != nil }

// Open is whether the retro of no phase, after the close or beside the merge, is open: opened and
// not ended. The pod gate, the linger and the completion route all ask it.
func (r RunRetro) Open() bool { return r.OpenedAt != nil && r.EndedAt == nil }

// EndedHow is how the retro of no phase of an ended row ended, as a refusal of a report that came
// after its end names it: by its report, at its bound (that moment, in UTC) with no report, when
// the issue was set back to todo, when the merger sent the work back, when its task stopped at its
// merge started again, when a later version of the plan moved the merge away from its task, or
// when a next change of the issue started.
func (r RunRetro) EndedHow() string {
	switch r.EndedBy {
	case RetroEndBound:
		return fmt.Sprintf("at its bound, %s, with no report", r.BoundAt.UTC().Format(time.RFC3339))
	case RetroEndTodo:
		return "when the issue was set back to todo"
	case RetroEndReturn:
		return "when the merger sent the work back"
	case RetroEndRestart:
		return "when its task, stopped at its merge, started again"
	case RetroEndMergeMoved:
		return "when a later version of the plan moved the merge away from its task"
	case RetroEndNextChange:
		return "when a next change of the issue started"
	}
	return "by its report"
}

// RetroTaskOf is the task of the newest retro run of issue's run run, "" where that run has none.
func RetroTaskOf(ctx context.Context, tx pgx.Tx, issue string, run uint64) (string, error) {
	var task string
	err := tx.QueryRow(ctx, `select task from step_starts where issue = $1 and generation = $2 and kind = $3
		order by starts desc limit 1`, issue, int64(run), PlaceRetro).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the task of the retro of %s run %d: %w", issue, run, err)
	}
	return task, nil
}

// runRetroColumns is every column of run_retros in the order scanRunRetro reads them.
const runRetroColumns = `issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry,
	ended_at, outcome, ended_by, retro_beside_merge, task_attestations`

// MarkRunStarted records that the run (issue, generation) of tree started at at, keeping the
// earliest start the row already holds; a row that already holds that tree and a start no later
// is left unwritten. Its callers are the workflow's transition out of `admitted` and each
// ancestor of the issue that moved, and the start of a retro step of a run the record holds no
// row of, which writes that run's start before its retro's (workflow's markRunStartedAtRetro). A
// row it inserts walks the line besideMerge names (RunRetro.RetroBesideMerge): the retro beside
// the merge for a run its first phase starts, and the line of the release before for a run whose
// retro step starts with no row, which stands in that retro now. Its completion rules
// (RunRetro.TaskAttestations) are, for a run its first phase starts, the rules its plan carried
// from the run before (CarryRunRules, issue_plans.carried_task_attestations) where a next change
// carried them, else the column's default, the task attestations as migration 20261206214137 sets
// it; and false for a run whose retro step starts with no row, a run of the release before, which
// keeps that release's rules. A row it finds keeps its line and its rules, which only the run's
// first write chooses.
func (s *Postgres) MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time, besideMerge bool) error {
	const conflict = `
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at)
		where run_retros.tree is distinct from excluded.tree or excluded.started_at < run_retros.started_at`
	query := `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, $2, $3, $4, $5)` + conflict
	if !besideMerge {
		query = `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		values ($1, $2, $3, $4, $5, false)` + conflict
	} else {
		// The rules a next change carried, where it carried any, go in first; the insert below then
		// finds the row and keeps them.
		carried := `with carried as (select bool_or(carried_task_attestations) as attests from issue_plans
			where issue = $1 and generation = $2)
		insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		select $1::text, $2::bigint, $3::text, $4::timestamptz, $5::boolean, carried.attests from carried where carried.attests is not null` + conflict
		if _, err := tx.Exec(ctx, carried, issue, int64(generation), tree, at, besideMerge); err != nil {
			return fmt.Errorf("mark run %d of %s started with its carried rules: %w", generation, issue, err)
		}
	}
	if _, err := tx.Exec(ctx, query, issue, int64(generation), tree, at, besideMerge); err != nil {
		return fmt.Errorf("mark run %d of %s started: %w", generation, issue, err)
	}
	return nil
}

// CarryRunRules writes, on every version row of the plan of issue at generation to, the
// completion rules of the run at generation from (run_retros.task_attestations, false for a run
// with no row), as issue_plans.carried_task_attestations: a next change that carried the plan of
// from with its run state (workflow's carryVersion) keeps the rules that run judged its tasks by.
// The plan reads them where its own run has no row yet (record's planTaskAttestations), and that
// run's row takes them at its start (MarkRunStarted). A generation whose plan the record does not
// hold writes nothing.
func (s *Postgres) CarryRunRules(ctx context.Context, tx pgx.Tx, issue string, from, to uint64) error {
	if _, err := tx.Exec(ctx, `update issue_plans set carried_task_attestations = coalesce(
		(select task_attestations from run_retros where issue = $1 and generation = $2), false)
		where issue = $1 and generation = $3`, issue, int64(from), int64(to)); err != nil {
		return fmt.Errorf("carry the rules of run %d of %s to its plan at generation %d: %w", from, issue, to, err)
	}
	noteRecordWrite(ctx)
	return nil
}

// MarkRetroStarted records that a retro step of the run started at at, keeping the first start
// the row already holds. It is written in the transaction that writes the retro's step start,
// after the run's own start, which the workflow writes first where the record holds no row of the
// run (workflow's markRunStartedAtRetro, by the rule of a first phase's start, MarkRunStarted), so
// it records the retro's start alone and writes no start of the run: a run with no row is
// refused.
func (s *Postgres) MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error {
	tag, err := tx.Exec(ctx, `update run_retros set retro_started_at = coalesce(retro_started_at, $3)
		where issue = $1 and generation = $2`,
		issue, int64(generation), at)
	if err != nil {
		return fmt.Errorf("mark the retro of run %d of %s started: %w", generation, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark the retro of run %d of %s started: the record holds no row of that run", generation, issue)
	}
	return nil
}

// OpenRetroAfterClose opens the retro of no phase on the run's row, after the issue's close or
// beside its merge: openedAt, the bound it ends at, the claim token of its agent and the entry of
// a retro already running at the close (0 otherwise). A run opens one such retro at most, and only
// once its row holds the retro's start (MarkRetroStarted, which the bound counts from): a run with
// no row, and one whose retro of no phase was opened already, are refused, and the table refuses a
// row with no retro start.
func (s *Postgres) OpenRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string,
	openedAt, boundAt time.Time, agent claim.Token, entry int64) error {
	tag, err := tx.Exec(ctx, `update run_retros set tree = $3, opened_at = $4, bound_at = $5, agent = $6, entry = $7
		where issue = $1 and generation = $2 and opened_at is null`,
		issue, int64(generation), tree, openedAt, boundAt, string(agent), entry)
	if err != nil {
		return fmt.Errorf("open the retro of no phase of %s run %d: %w", issue, generation, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("open the retro of no phase of %s run %d: the record holds no row of that run, or its retro of no phase was opened already", issue, generation)
	}
	return nil
}

// DropRetroQueued deletes every queued retro_bound row and every queued supervise start naming run
// generation of issue from the outbox: called when the merger's return stops an open retro beside
// the merge, so no bound or start for that stopped retro stays queued.
func (s *Postgres) DropRetroQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and (
		(kind = 'retro_bound' and payload->>'generation' = $2)
		or (kind = 'supervise' and payload->>'op' = 'start' and payload->>'retroRun' = $2)
	)`, issue, fmt.Sprintf("%d", generation)); err != nil {
		return fmt.Errorf("drop queued retro rows of %s run %d: %w", issue, generation, err)
	}
	return nil
}

// RetroTaskHolds is whether issue, as the record holds it, takes the task of the open retro of its
// run run, a task of no phase: out of the workflow, the retro after its close; or standing in
// merging or verifying at that run's generation (StandsIn), the retro beside the merge, which goes
// on while a hold keeps the issue in merging until the merge goes on, and after the merge while
// the issue waits in verifying for its close, which the retro does not hold. Anywhere else in the
// workflow the issue takes no retro task: a return out of merging stops the open retro beside the
// merge (verifying has no move back), a todo into a new run ends any open retro, and a later run,
// a next change's among them, takes no task of an earlier run's retro.
func RetroTaskHolds(issue Issue, run uint64) bool {
	return !InWorkflow(issue) || StandsIn(issue, phase.Merging, phase.Verifying) && issue.Generation == run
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

// EndRetroAfterClose ends the open retro of no phase, after a close or beside the merge, with
// outcome and cause. It answers the row it ended and true, or the zero row and false where the
// retro is not open (already ended, or never opened), which a repeat of the same end is.
func (s *Postgres) EndRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64,
	endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `update run_retros set ended_at = $3, outcome = $4, ended_by = $5
		where issue = $1 and generation = $2 and opened_at is not null and ended_at is null returning `+runRetroColumns,
		issue, int64(generation), endedAt, string(outcome), string(cause)))
	if errors.Is(err, pgx.ErrNoRows) {
		return RunRetro{}, false, nil
	}
	if err != nil {
		return RunRetro{}, false, fmt.Errorf("end the retro of no phase of %s run %d: %w", issue, generation, err)
	}
	return row, true, nil
}

// RunRetro is the row of the issue's run generation, nil for none.
func (s *Postgres) RunRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*RunRetro, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros where issue = $1 and generation = $2`,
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
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros
		where issue = $1 order by generation desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest run of %s: %w", issue, err)
	}
	return &row, nil
}

// NewestRetroAfterClose is the issue's row of its newest run that holds a retro after a close
// (RunRetro.AfterClose), open or ended, nil for none.
func (s *Postgres) NewestRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros
		where issue = $1 and opened_at is not null order by generation desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the newest retro after a close of %s: %w", issue, err)
	}
	return &row, nil
}

// OpenRetroOfIssue is the issue's open retro after a close, nil for none. An issue holds one at
// most: the close opens one only on its newest run, and the issue's next run ends it first
// (RetroEndTodo, or RetroEndNextChange at a next change); were there two, the newest run's is the
// one answered.
func (s *Postgres) OpenRetroOfIssue(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `select `+runRetroColumns+` from run_retros
		where issue = $1 and opened_at is not null and ended_at is null order by generation desc limit 1`, issue))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the open retro after a close of %s: %w", issue, err)
	}
	return &row, nil
}

// OpenRetrosOfTree is every open retro after a close of the tree's issues, by bound, then by
// issue, so the first is the one due first.
func (s *Postgres) OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the open retros after a close of tree %s", tree),
		`select `+runRetroColumns+` from run_retros where tree = $1 and opened_at is not null and ended_at is null
		order by bound_at, issue, generation`, tree)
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
func (s *Postgres) RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the retros after a close of tree %s ended since %s", tree, since.UTC().Format(time.RFC3339)),
		`select `+runRetroColumns+` from run_retros where tree = $1 and opened_at is not null and ended_at >= $2
		order by ended_at, issue, generation`, tree, since)
}

// CarryRunRetro copies the run's start, its retro's start and the line it walks from generation
// fromGen to toGen of the same issue, in toTree: a carried orphan's run is its new tree's from then
// on, and the bump of its generation must not lose the facts the close and the walk read of the
// run. A run with no row carries nothing, since it never started, and a row toGen already holds
// keeps the earlier start and the first retro start of the two, and the line of the one that
// started first.
func (s *Postgres) CarryRunRetro(ctx context.Context, tx pgx.Tx, issue string, fromGen, toGen uint64, toTree string) error {
	if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_started_at, retro_beside_merge, task_attestations)
		select issue, $3, $4, started_at, retro_started_at, retro_beside_merge, task_attestations from run_retros where issue = $1 and generation = $2
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at),
		retro_started_at = coalesce(run_retros.retro_started_at, excluded.retro_started_at),
		retro_beside_merge = case when excluded.started_at < run_retros.started_at
			then excluded.retro_beside_merge else run_retros.retro_beside_merge end,
		task_attestations = case when excluded.started_at < run_retros.started_at
			then excluded.task_attestations else run_retros.task_attestations end`,
		issue, int64(fromGen), int64(toGen), toTree); err != nil {
		return fmt.Errorf("carry run %d of %s to run %d in %s: %w", fromGen, issue, toGen, toTree, err)
	}
	return nil
}

// queryRunRetros is every row query answers, in its order; describe names the read in an error.
func queryRunRetros(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]RunRetro, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunRetro, error) { return scanRunRetro(row) })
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
	var agent, outcome, endedBy string
	if err := row.Scan(&r.Issue, &generation, &r.Tree, &r.StartedAt, &r.RetroStartedAt, &r.OpenedAt, &r.BoundAt,
		&agent, &r.Entry, &r.EndedAt, &outcome, &endedBy, &r.RetroBesideMerge, &r.TaskAttestations); err != nil {
		return RunRetro{}, err
	}
	r.Generation, r.Agent, r.Outcome, r.EndedBy = uint64(generation), claim.Token(agent), RetroOutcome(outcome), RetroEndCause(endedBy)
	r.StartedAt = r.StartedAt.UTC()
	inUTC(r.RetroStartedAt)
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
