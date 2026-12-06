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
// the workflow, or the merger's return of the issue out of merging. It is "" while the retro is
// open, and in a row that holds no retro of no phase.
type RetroOutcome string

const (
	RetroOutcomePassed  RetroOutcome = "passed"
	RetroOutcomeStopped RetroOutcome = "stopped"
)

// RetroEndCause is what ended a retro of no phase: its report (RetroEndReport), its bound
// (RetroEndBound), the issue's return to `todo` (RetroEndTodo), the merger's return of the issue
// out of merging (RetroEndReturn), or the start of a next change of the issue, which takes it into
// a new generation while an earlier run's retro beside the merge is open (RetroEndNextChange). It
// is "" exactly where the outcome is, while the retro is open.
type RetroEndCause string

const (
	RetroEndReport RetroEndCause = "report"
	RetroEndBound  RetroEndCause = "bound"
	RetroEndTodo   RetroEndCause = "todo"
	RetroEndReturn RetroEndCause = "return"
	// RetroEndNextChange is the end of a run's open retro beside the merge at the start of the
	// issue's next change (workflow's StartNextChange), which leaves verifying for a new generation
	// whose issue takes no task of that retro (RetroTaskHolds), as RetroEndReturn is the end of one
	// at the merger's return out of merging.
	RetroEndNextChange RetroEndCause = "next_change"
)

// RunRetro is the one row of table run_retros for an issue and a run (its generation): when the
// run started, when its retro started, and, for the retro Legion runs after the issue's close, the
// moment that retro opened, its bound, the claim of its agent, its end and how it ended. It is
// the one source of the rule that an issue whose last run had its retro gets none after its
// close and of every fence that rule's retro stands behind: the outbox start, the completion
// route, the issue's own cleanup and the pod gate. Migration 20261126164240_run_retros adds the
// table and fills each recorded issue's current run from what the database held then; from then
// on the methods below are its one writer and its one reader.
//
// StartedAt is when the run first started: its own first phase, or the first phase of an issue
// beneath it on its Dispatch chain. RetroStartedAt is when a retro step of the run first started,
// whatever its result and whether before the close or after, and nil while none has. OpenedAt,
// BoundAt, Agent and Entry belong to the retro after a close: OpenedAt is when the close opened
// it, BoundAt is RetroAfterCloseBound after the retro step's start, Agent is the claim token of
// the agent that does it, and Entry is the phase entry of a retro that was already running at the
// close (its completion is taken on that entry), 0 for every other row. EndedAt, Outcome and
// EndedBy are set together when it ends. The table's checks hold each of these pairings, so a row
// that breaks one is refused at its write rather than read back.
//
// RetroBesideMerge is the line the run walks (migration 20261201090000_run_retro_beside_merge):
// true where the pass of its task's last step moves the issue into merging and gives the retro to
// its agent beside the merger, as a task of no phase on this row, which the retro after a close
// takes too; false where that pass moves the issue into retro, whose completion moves it into
// merging. The migration wrote false on every row it found, and so does the start of a retro for a
// run with no row (MarkRetroStarted); a run's start writes true (MarkRunStarted).
//
// The table's tree column is written for the release before, which reads it, from the tree the
// issue's record stores (Issue.Tree), and this release reads it for nothing (R15 and R22 of
// dispatch://INFRA-3320), so the row carries no tree: which gate root an issue's retro answers to
// is read on the Dispatch chain (RetroWakes).
type RunRetro struct {
	Issue            string
	Generation       uint64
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
}

// RetroHad is whether a retro step of the run has started: the fact the close reads to decide
// that the run's retro was held. It does not say the retro was after a close.
func (r RunRetro) RetroHad() bool { return r.RetroStartedAt != nil }

// AfterClose is whether the row carries a retro of no phase Legion opened, after the issue's close
// or beside its merge (OpenRetroAfterClose opens both).
func (r RunRetro) AfterClose() bool { return r.OpenedAt != nil }

// Open is whether the retro of no phase, after the close or beside the merge, is open: opened and
// not ended. The pod gate, the issue's own cleanup and the completion route all ask it.
func (r RunRetro) Open() bool { return r.OpenedAt != nil && r.EndedAt == nil }

// EndedHow is how the retro of no phase of an ended row ended, as a refusal of a report that came
// after its end names it: by its report, at its bound (that moment, in UTC) with no report, when
// the issue was set back to todo, when the merger sent the work back, or when a next change of the
// issue started.
func (r RunRetro) EndedHow() string {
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

// runRetroColumns is every column of run_retros this release reads, in the order scanRunRetro
// reads them: all but tree, which is the release before's.
const runRetroColumns = `issue, generation, started_at, retro_started_at, opened_at, bound_at, agent, entry,
	ended_at, outcome, ended_by, retro_beside_merge`

// MarkRunStarted records that the run (issue, generation) started at at, keeping the earliest
// start the row already holds; a row that already holds that tree and a start no later is left
// unwritten. tree is the tree the issue's record stores, written for the release before alone. Its
// callers are the workflow's transition out of `admitted` and each issue above the issue that
// moved on its Dispatch chain. A row it inserts takes the column's default for the line the run
// walks, the retro beside the merge (RunRetro.RetroBesideMerge), and a row it finds keeps its
// line, which only the run's first write chooses.
func (s *Postgres) MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at) values ($1, $2, $3, $4)
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at)
		where run_retros.tree is distinct from excluded.tree or excluded.started_at < run_retros.started_at`,
		issue, int64(generation), tree, at); err != nil {
		return fmt.Errorf("mark run %d of %s started: %w", generation, issue, err)
	}
	return nil
}

// MarkRetroStarted records that a retro step of the run started at at, keeping the first start
// the row already holds, which it leaves unwritten. It is written in the transaction that writes
// the retro's step start. A run with no row yet is one whose start no write recorded, and the
// retro's start is the earliest moment the record knows it ran, so the row it writes starts the
// run there too. With no row the run walks the line whose last step moves its issue into retro
// (StoredPlan.RetroBesideMerge), and it stands in that retro now, so the row keeps that line
// (RunRetro.RetroBesideMerge false). tree is written for the release before, as MarkRunStarted
// writes it.
func (s *Postgres) MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time) error {
	if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_started_at, retro_beside_merge)
		values ($1, $2, $3, $4, $4, false)
		on conflict (issue, generation) do update set retro_started_at = excluded.retro_started_at
		where run_retros.retro_started_at is null`,
		issue, int64(generation), tree, at); err != nil {
		return fmt.Errorf("mark the retro of run %d of %s started: %w", generation, issue, err)
	}
	return nil
}

// OpenRetroAfterClose opens the retro of no phase on the run's row, after the issue's close or
// beside its merge: openedAt, the bound it ends at, the claim token of its agent and the entry of
// a retro already running at the close (0 otherwise). A run opens one such retro at most, and only
// once its row holds the retro's start (MarkRetroStarted, which the bound counts from): a run with
// no row, and one whose retro of no phase was opened already, are refused, and the table refuses a
// row with no retro start. tree is written for the release before, as MarkRunStarted writes it.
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
// run run, a task of no phase: out of Legion's work (InLegionsWork), the retro after its close or
// beside a merge its stop left; or standing in merging or verifying at that run's generation
// (StandsIn), the retro beside the merge, which goes on while a hold keeps the issue in merging
// until the merge goes on, and after the merge while the issue waits in verifying for its close,
// which the retro does not hold. Anywhere else in Legion's work the issue takes no retro task: a
// return out of merging stops the open retro beside the merge (verifying has no move back), a todo
// into a new run ends any open retro, and a later run, a next change's among them, takes no task of
// an earlier run's retro.
func RetroTaskHolds(issue Issue, run uint64) bool {
	return !InLegionsWork(issue) || StandsIn(issue, phase.Merging, phase.Verifying) && issue.Generation == run
}

// RetroName is what each text an agent or an operator reads calls the retro of no phase of run
// run of issue, the record as the caller read it: while issue is still at that run's generation,
// the retro beside the merge while it is in Legion's work (InLegionsWork), and the retro after the
// close once it has left it. Once a todo took issue into a later run its record says nothing of
// where it stood in run run, which ended either kind of retro, so the name is the one true of
// both: the retro of no phase.
func RetroName(issue Issue, run uint64) string {
	switch {
	case issue.Generation != run:
		return "retro of no phase"
	case InLegionsWork(issue):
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

// RetroWake is one retro after a close that holds the architect of its issue's gate root to the
// wake of a retro's finding (RetroWakes): the issue it is of, and the moment that hold ends,
// pods.RetroWakeWindow after the retro's end, or after its bound while it is open.
type RetroWake struct {
	Issue string
	Until time.Time
}

// RetroWakes is every retro after a close of an issue of project that holds the architect of its
// issue's gate root to the wake of a retro's finding at now, the caller's clock: one open, or one
// that ended no earlier than pods.RetroWakeWindow before now (pods.RetroWakeSQL, which the pod
// gate reads too), by issue. A retro's agent publishes its finding and reports a moment later, so
// the wake of the finding can come after the report ended the retro, for as long as Envoy keeps
// the message. Which gate root each issue answers to is read on the Dispatch chain by the caller
// (the workflow's TakesRetroWake), never from a stored tree.
func (s *Postgres) RetroWakes(ctx context.Context, tx pgx.Tx, project string, now time.Time) ([]RetroWake, error) {
	rows, err := tx.Query(ctx, `select w.issue, max(w.wake_until) from (`+pods.RetroWakeSQL("$2::timestamptz")+`) w
		join issues i on i.key = w.issue where i.project = $1 group by w.issue order by w.issue`, project, now)
	if err != nil {
		return nil, fmt.Errorf("read the retros after a close of %s that hold a wake: %w", project, err)
	}
	wakes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RetroWake, error) {
		var wake RetroWake
		err := row.Scan(&wake.Issue, &wake.Until)
		wake.Until = wake.Until.UTC()
		return wake, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the retros after a close of %s that hold a wake: %w", project, err)
	}
	return wakes, nil
}

// scanRunRetro reads one row of runRetroColumns, each moment in UTC as the rest of the record
// reads its moments.
func scanRunRetro(row scanner) (RunRetro, error) {
	var r RunRetro
	var generation int64
	var agent, outcome, endedBy string
	if err := row.Scan(&r.Issue, &generation, &r.StartedAt, &r.RetroStartedAt, &r.OpenedAt, &r.BoundAt,
		&agent, &r.Entry, &r.EndedAt, &outcome, &endedBy, &r.RetroBesideMerge); err != nil {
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
