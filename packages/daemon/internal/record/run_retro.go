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

type RetroOutcome string

const (
	RetroOutcomePassed  RetroOutcome = "passed"
	RetroOutcomeStopped RetroOutcome = "stopped"
)

type RetroEndCause string

const (
	RetroEndReport     RetroEndCause = "report"
	RetroEndBound      RetroEndCause = "bound"
	RetroEndTodo       RetroEndCause = "todo"
	RetroEndReturn     RetroEndCause = "return"
	RetroEndRestart    RetroEndCause = "restart"
	RetroEndMergeMoved RetroEndCause = "merge_moved"
	RetroEndNextChange RetroEndCause = "next_change"
)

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

func (r RunRetro) RetroHad() bool { return r.RetroStartedAt != nil }

func (r RunRetro) AfterClose() bool { return r.OpenedAt != nil }

func (r RunRetro) Open() bool { return r.OpenedAt != nil && r.EndedAt == nil }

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

const runRetroColumns = `issue, generation, tree, started_at, retro_started_at, opened_at, bound_at, agent, entry,
	ended_at, outcome, ended_by, retro_beside_merge, task_attestations`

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

func (s *Postgres) CarryRunRules(ctx context.Context, tx pgx.Tx, issue string, from, to uint64) error {
	if _, err := tx.Exec(ctx, `update issue_plans set carried_task_attestations = coalesce(
		(select task_attestations from run_retros where issue = $1 and generation = $2), false)
		where issue = $1 and generation = $3`, issue, int64(from), int64(to)); err != nil {
		return fmt.Errorf("carry the rules of run %d of %s to its plan at generation %d: %w", from, issue, to, err)
	}
	noteRecordWrite(ctx)
	return nil
}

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

func (s *Postgres) DropRetroQueued(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and (
		(kind = 'retro_bound' and payload->>'generation' = $2)
		or (kind = 'supervise' and payload->>'op' = 'start' and payload->>'retroRun' = $2)
	)`, issue, fmt.Sprintf("%d", generation)); err != nil {
		return fmt.Errorf("drop queued retro rows of %s run %d: %w", issue, generation, err)
	}
	return nil
}

func RetroTaskHolds(issue Issue, run uint64) bool {
	return !InWorkflow(issue) || StandsIn(issue, phase.Merging, phase.Verifying) && issue.Generation == run
}

func RetroName(issue Issue, run uint64) string {
	switch {
	case issue.Generation != run:
		return "retro of no phase"
	case InWorkflow(issue):
		return "retro beside the merge"
	}
	return "retro after the close"
}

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

func (s *Postgres) OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the open retros after a close of tree %s", tree),
		`select `+runRetroColumns+` from run_retros where tree = $1 and opened_at is not null and ended_at is null
		order by bound_at, issue, generation`, tree)
}

func (s *Postgres) TreeTakesRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var takes bool
	if err := tx.QueryRow(ctx, `select `+pods.RetroWakeHoldsSQL("$1", "$2::timestamptz"), tree, now).Scan(&takes); err != nil {
		return false, fmt.Errorf("read whether the root architect of tree %s takes a retro's wake: %w", tree, err)
	}
	return takes, nil
}

func (s *Postgres) RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the retros after a close of tree %s ended since %s", tree, since.UTC().Format(time.RFC3339)),
		`select `+runRetroColumns+` from run_retros where tree = $1 and opened_at is not null and ended_at >= $2
		order by ended_at, issue, generation`, tree, since)
}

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

func inUTC(at *time.Time) {
	if at != nil {
		*at = at.UTC()
	}
}
