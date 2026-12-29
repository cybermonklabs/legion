package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// MarkSelectedClaimTree refreshes the root and issues whose claim visibility depends on it.
func (s *Postgres) MarkSelectedClaimTree(ctx context.Context, tx pgx.Tx, root string) error {
	_, err := tx.Exec(ctx, `select selected_claims_mark_issue($1, true)`, root)
	return err
}

// SelectedClaimIssues reads the issues whose selector inputs this transaction changed.
func (s *Postgres) SelectedClaimIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	var dirty bool
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.selected_claims_dirty', true), '') = 'on'`).Scan(&dirty); err != nil || !dirty {
		return nil, err
	}
	rows, err := tx.Query(ctx, `with marked as materialized (
		select issue as key, descendants from pg_temp.legion_selected_claim_issues)
		select key from marked
		union select i.key from marked m join issues i on i.tree = m.key where m.descendants and i.project = $1
		union select b.issue from marked m join selected_claim_states b on b.project = $1
			and b.trees @> array[m.key] where m.descendants
		order by 1`, project)
	if err != nil {
		return nil, fmt.Errorf("read changed selected claims of %s: %w", project, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SelectedClaimBaseline locks and advances an issue's publication revision even when its state is unchanged.
func (s *Postgres) SelectedClaimBaseline(ctx context.Context, tx pgx.Tx, project, issue string) (map[claim.Role]supervise.ClaimState, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `insert into selected_claim_states as baseline (project, issue, revision)
		values ($1, $2, 1) on conflict (project, issue) do update set revision = baseline.revision + 1
		returning states`, project, issue).Scan(&raw)
	if err != nil {
		return nil, fmt.Errorf("order the selected claims of %s: %w", issue, err)
	}
	var states map[claim.Role]supervise.ClaimState
	if err := json.Unmarshal(raw, &states); err != nil {
		return nil, fmt.Errorf("decode the selected claims of %s: %w", issue, err)
	}
	return states, nil
}

// PutSelectedClaimBaseline saves the last projected role values in their source transaction.
func (s *Postgres) PutSelectedClaimBaseline(ctx context.Context, tx pgx.Tx, project, issue string, states map[claim.Role]supervise.ClaimState, trees []string) error {
	raw, err := json.Marshal(states)
	if err != nil {
		return err
	}
	if trees == nil {
		trees = []string{}
	}
	_, err = tx.Exec(ctx, `update selected_claim_states set states = $3, trees = $4 where project = $1 and issue = $2`, project, issue, raw, trees)
	return err
}

// SelectedClaimBaselineIssues reads all the issues that have a publication baseline.
func (s *Postgres) SelectedClaimBaselineIssues(ctx context.Context, tx pgx.Tx, project string) ([]string, error) {
	rows, err := tx.Query(ctx, `select issue from selected_claim_states where project = $1 order by issue`, project)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ClearSelectedClaimMarks clears only this transaction's selector marks.
func (s *Postgres) ClearSelectedClaimMarks(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `select set_config('legion.selected_claims_dirty', '', true)`)
	return err
}

// SelectedClaimRefresh schedules a visibility read without changing any source state.
type SelectedClaimRefresh struct {
	DueAt time.Time `json:"dueAt"`
}

func (SelectedClaimRefresh) OutboxKind() OutboxKind { return OutboxKindSelectedClaimRefresh }

// ScheduleSelectedClaimRefresh keeps one pending timer for each root's current linger deadline.
func (s *Postgres) ScheduleSelectedClaimRefresh(ctx context.Context, tx pgx.Tx, project string, issues []string, now time.Time) error {
	_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select 'selected_claims_refresh', i.key, jsonb_build_object('dueAt', i.linger_until), 0, i.linger_until, ''
		from issues i where i.project = $1 and i.key = i.tree and i.key = any($3) and i.linger_until > $2
		and not exists (select 1 from outbox o where o.kind = 'selected_claims_refresh' and o.issue = i.key
			and o.payload = jsonb_build_object('dueAt', i.linger_until))`, project, now, issues)
	return err
}
