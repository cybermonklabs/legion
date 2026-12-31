package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
	"github.com/jackc/pgx/v5"
)

const productionCheckColumns = `issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, role, looks, look_open,
	look_wake_at, last_wake_kind, last_wake_detail, last_wake_at, wake_at, last, closed_at, outcome, failed_looks,
	coalesce(look_id, ''), coalesce(look_id_look, 0), look_id_opened_at, coalesce(opened_generation, 0), relook_seq, generation, task,
	result_floor, owed_closes, retry_not_before`

func (s *Postgres) ProductionCheckAt(ctx context.Context, tx pgx.Tx, issue string, openedAt time.Time) (*ProductionCheck, error) {
	if openedAt.IsZero() {
		check, err := s.NewestProductionCheck(ctx, tx, issue)
		if check != nil && !check.NamedBy(openedAt) {
			return nil, err
		}
		return check, err
	}
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 and opened_at = $2", issue, openedAt)
	return readProductionCheck(row, issue)
}

func (s *Postgres) NewestProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error) {
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 order by opened_at desc limit 1", issue)
	return readProductionCheck(row, issue)
}

func (s *Postgres) NewestOpenProductionCheck(ctx context.Context, tx pgx.Tx, issue string) (*ProductionCheck, error) {
	row := tx.QueryRow(ctx, "select "+productionCheckColumns+" from production_checks where issue = $1 and closed_at is null order by opened_at desc limit 1", issue)
	return readProductionCheck(row, issue)
}

func readProductionCheck(row pgx.Row, issue string) (*ProductionCheck, error) {
	check, err := scanProductionCheck(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read production check of %s: %w", issue, err)
	}
	return check, nil
}

func (s *Postgres) ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]ProductionCheck, error) {
	if generation > maxInt64 {
		return nil, fmt.Errorf("list production checks of %s: generation %d does not fit a bigint", issue, generation)
	}
	return listProductionChecks(ctx, tx, "where issue = $1 and generation = $2 order by opened_at",
		fmt.Sprintf("list production checks of %s generation %d", issue, generation), issue, int64(generation))
}

func (s *Postgres) ProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, "where issue = $1 order by opened_at",
		"list production checks of "+issue, issue)
}

func (s *Postgres) OpenProductionChecksOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, "where issue = $1 and closed_at is null order by opened_at",
		"list open production checks of "+issue, issue)
}

func (s *Postgres) PutProductionCheck(ctx context.Context, tx pgx.Tx, check ProductionCheck) error {
	if check.Generation > maxInt64 {
		return fmt.Errorf("put production check of %s: generation %d does not fit a bigint", check.Issue, check.Generation)
	}
	if check.OpenedGeneration > maxInt64 {
		return fmt.Errorf("put production check of %s: opened generation %d does not fit a bigint", check.Issue, check.OpenedGeneration)
	}
	var lookIDOpenedAt any
	if !check.LookIDOpenedAt.IsZero() {
		lookIDOpenedAt = check.LookIDOpenedAt
	}
	if check.ResultFloor < 0 {
		return fmt.Errorf("put production check of %s: result floor %d is negative", check.Issue, check.ResultFloor)
	}
	owedCloses := []byte("[]")
	if len(check.OwedCloses) > 0 {
		var err error
		if owedCloses, err = json.Marshal(check.OwedCloses); err != nil {
			return fmt.Errorf("put production check of %s: encode the closes that owe a judgement: %w", check.Issue, err)
		}
	}
	_, err := tx.Exec(ctx, `insert into production_checks (issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at,
		role, looks, look_open, look_wake_at, last_wake_kind, last_wake_detail, last_wake_at, wake_at,
		last, closed_at, outcome, failed_looks, look_id, look_id_look, look_id_opened_at, opened_generation, relook_seq, generation, task,
		result_floor, owed_closes, retry_not_before)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, nullif($19::text, ''), $20,
		nullif($21::text, ''), nullif($22::integer, 0), $23, nullif($24::bigint, 0), $25, $26, $27, $28, $29, $30)
		on conflict (issue, opened_at) do update set project = excluded.project, tree = excluded.tree, repo = excluded.repo,
		pr_number = excluded.pr_number, merge_sha = excluded.merge_sha, bound_at = excluded.bound_at,
		role = excluded.role, looks = excluded.looks, look_open = excluded.look_open, look_wake_at = excluded.look_wake_at,
		last_wake_kind = excluded.last_wake_kind, last_wake_detail = excluded.last_wake_detail, last_wake_at = excluded.last_wake_at,
		wake_at = excluded.wake_at, last = excluded.last, closed_at = excluded.closed_at, outcome = excluded.outcome,
		failed_looks = excluded.failed_looks, retry_not_before = excluded.retry_not_before,
		look_id = excluded.look_id, look_id_look = excluded.look_id_look,
		look_id_opened_at = excluded.look_id_opened_at, opened_generation = excluded.opened_generation,
		relook_seq = excluded.relook_seq, generation = excluded.generation, task = excluded.task,
		result_floor = greatest(production_checks.result_floor, excluded.result_floor), owed_closes = excluded.owed_closes`,
		check.Issue, check.Project, check.Tree, check.Repo, check.Number, check.MergeSHA, check.OpenedAt, check.BoundAt,
		string(check.Role), check.Looks, check.LookOpen, check.LookWakeAt, check.LastWakeKind, check.LastWakeDetail, check.LastWakeAt,
		check.WakeAt, check.Last, check.ClosedAt, string(check.Outcome), check.FailedLooks,
		check.LookID, check.LookIDLook, lookIDOpenedAt, int64(check.OpenedGeneration), check.RelookSeq, int64(check.Generation), check.Task,
		check.ResultFloor, owedCloses, check.RetryNotBefore,
	)
	if err != nil {
		return fmt.Errorf("put production check of %s: %w", check.Issue, err)
	}
	return nil
}

func (s *Postgres) SetProductionCheckWake(ctx context.Context, tx pgx.Tx, issue, project string, openedAt, wakeAt time.Time) error {
	tag, err := tx.Exec(ctx, `update production_checks set wake_at = $4 where issue = $1 and project = $2 and opened_at = $3`,
		issue, project, openedAt, wakeAt)
	if err != nil {
		return fmt.Errorf("set the wake of %s's production check: %w", issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("set the wake of %s's production check: the check opened at %s is missing", issue, openedAt)
	}
	return nil
}

// MarkCheckWakeOverride records the last accepted override separately from the check and its evidence.
func (s *Postgres) MarkCheckWakeOverride(ctx context.Context, tx pgx.Tx, check ProductionCheck, at time.Time, cooldown time.Duration) (bool, error) {
	const source = "production-check-wake-override"
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id, processed_at) values ($1, $2, $3)
		on conflict (source, event_id) do update set processed_at = excluded.processed_at
		where processed_events.processed_at <= $4`, source, check.Issue+":"+check.ID(), at, at.Add(-cooldown))
	if err != nil {
		return false, fmt.Errorf("mark %s's check wake override: %w", check.Issue, err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *Postgres) CarryProductionChecks(ctx context.Context, tx pgx.Tx, issue, tree string, from, to uint64) error {
	if from > maxInt64 || to > maxInt64 {
		return fmt.Errorf("carry the production checks of %s from generation %d to %d: a generation does not fit a bigint", issue, from, to)
	}
	if _, err := tx.Exec(ctx, `update production_checks set tree = $2, generation = $4 where issue = $1 and generation = $3`,
		issue, tree, int64(from), int64(to)); err != nil {
		return fmt.Errorf("carry the production checks of %s from generation %d to %d: %w", issue, from, to, err)
	}
	return nil
}

func (s *Postgres) OpenProductionChecks(ctx context.Context, tx pgx.Tx) ([]ProductionCheck, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return listProductionChecks(ctx, tx, `where closed_at is null order by opened_at, issue`, "list the open production checks")
}

func (s *Postgres) OpenProductionChecksOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]ProductionCheck, error) {
	return listProductionChecks(ctx, tx, `where closed_at is null and tree = $1 order by opened_at, issue`,
		fmt.Sprintf("list the open production checks of tree %s", tree), tree)
}

func listProductionChecks(ctx context.Context, tx pgx.Tx, clause, describe string, values ...any) ([]ProductionCheck, error) {
	rows, err := tx.Query(ctx, "select "+productionCheckColumns+" from production_checks "+clause, values...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	defer rows.Close()
	checks := []ProductionCheck{}
	for rows.Next() {
		check, err := scanProductionCheck(rows)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", describe, err)
		}
		checks = append(checks, *check)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return checks, nil
}

func scanProductionCheck(row scanner) (*ProductionCheck, error) {
	var check ProductionCheck
	var outcome *string
	var role string
	var lookIDOpenedAt *time.Time
	var openedGeneration int64
	var generation int64
	var owedCloses []byte
	if err := row.Scan(&check.Issue, &check.Project, &check.Tree, &check.Repo, &check.Number, &check.MergeSHA, &check.OpenedAt, &check.BoundAt,
		&role, &check.Looks, &check.LookOpen, &check.LookWakeAt, &check.LastWakeKind, &check.LastWakeDetail, &check.LastWakeAt,
		&check.WakeAt, &check.Last, &check.ClosedAt, &outcome, &check.FailedLooks,
		&check.LookID, &check.LookIDLook, &lookIDOpenedAt, &openedGeneration, &check.RelookSeq, &generation, &check.Task,
		&check.ResultFloor, &owedCloses, &check.RetryNotBefore); err != nil {
		return nil, err
	}
	if string(owedCloses) != "[]" {
		if err := json.Unmarshal(owedCloses, &check.OwedCloses); err != nil {
			return nil, fmt.Errorf("the production check of %s: decode the closes that owe a judgement: %w", check.Issue, err)
		}
	}
	if generation < 0 {
		return nil, fmt.Errorf("the production check of %s has negative generation %d", check.Issue, generation)
	}
	check.Generation = uint64(generation)
	check.Role = claim.Role(role)
	if outcome != nil {
		check.Outcome = CheckOutcome(*outcome)
	}
	if lookIDOpenedAt != nil {
		check.LookIDOpenedAt = *lookIDOpenedAt
	}
	if openedGeneration < 0 {
		return nil, fmt.Errorf("the production check of %s has negative opened generation %d", check.Issue, openedGeneration)
	}
	check.OpenedGeneration = uint64(openedGeneration)
	return &check, nil
}
