package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// OperatorFault keeps an episode independently of the delivery of its notice.
type OperatorFault struct {
	Kind, Issue, Dedupe string
	NoticeRow           *int64
	Evidence            ControllerNotice
	OpenedAt            time.Time
}

// PostgreSQL queues delivery on insert rather than in this function so an older
// writer cannot leave an unqueued fault during a rolling upgrade.
func (s *Postgres) RecordOperatorFault(ctx context.Context, tx pgx.Tx, f OperatorFault, post bool) (bool, error) {
	isIssue := claim.IsIssueKey(f.Issue)
	if !isIssue && !claim.IsProjectKey(f.Issue) {
		return false, fmt.Errorf("invalid operator fault issue or project %q", f.Issue)
	}
	if f.Kind == "" || f.Dedupe == "" || f.OpenedAt.IsZero() {
		return false, fmt.Errorf("operator fault on %s needs a kind, dedupe key and opening time", f.Issue)
	}
	f.Evidence = storetext.Strings(f.Evidence)
	inserted, err := tx.Exec(ctx, `insert into operator_faults (project, issue, kind, dedupe, notice_row, evidence, opened_at)
		values ($1, $2, $3, $4, $5, $6, $7) on conflict do nothing`, claim.ProjectOfKey(f.Issue), f.Issue, f.Kind, f.Dedupe, f.NoticeRow, f.Evidence, f.OpenedAt)
	if err != nil {
		return false, fmt.Errorf("record %s fault on %s: %w", f.Kind, f.Issue, err)
	}
	if inserted.RowsAffected() == 0 {
		return false, nil
	}
	if post && isIssue {
		row, err := NewOutboxRow(f.Issue, MessagePost{Body: f.Evidence.Reason}, f.OpenedAt)
		if err != nil {
			return false, err
		}
		if err := s.Enqueue(ctx, tx, row); err != nil {
			return false, err
		}
	}
	return true, nil
}

// A minute can name 100 errors. The operator can use the intake IDs to find the original records.
const giveUpFaultErrorRunes = 200

func (s *Postgres) CountIntakeGiveUpFault(ctx context.Context, tx pgx.Tx, project string, giveUp NoticeGiveUp, now time.Time) error {
	const kind = IntakeGaveUpNotice
	dedupe := fmt.Sprintf("%s:%s:%d", kind, project, now.Truncate(time.Minute).Unix())
	giveUp.LastError = redact.Runes(giveUp.LastError, giveUpFaultErrorRunes)
	evidence := ControllerNotice{
		Kind: kind, Count: 1, GiveUps: []NoticeGiveUp{storetext.Strings(giveUp)},
		Reason: "The daemon stopped trying to apply these intake messages. Read the open give-ups in `legion state`. Use `legion intake replay` or `legion intake discard` after you check the failure.",
	}
	// An upsert serializes counts from the consumers without a read before the write.
	_, err := tx.Exec(ctx, `insert into operator_faults (project, issue, kind, dedupe, evidence, opened_at)
		values ($1, $1, $2, $3, $4, $5)
		on conflict (dedupe) do update set evidence = operator_faults.evidence || jsonb_build_object(
			'count', (operator_faults.evidence->>'count')::bigint + 1,
			'giveUps', case when jsonb_array_length(operator_faults.evidence->'giveUps') < $6
				then (operator_faults.evidence->'giveUps') || (excluded.evidence->'giveUps')
				else operator_faults.evidence->'giveUps' end)`, project, string(kind), dedupe, evidence, now, giveUpNoticeNames)
	if err != nil {
		return fmt.Errorf("count an intake give-up fault for %s: %w", project, err)
	}
	return nil
}

// Intake give-ups wrote minute faults and a separate, delayed controller batch.
// A batch may span minutes, and its payload caps the IDs it can name. Use the
// original intake rows to prove each whole minute was counted before skipping it.
func IntakeGiveUpNoticeAlreadyCounted(ctx context.Context, tx pgx.Tx, project string, row int64, count int) (bool, error) {
	if count <= 0 {
		return false, nil
	}
	var covered bool
	err := tx.QueryRow(ctx, `with linked as materialized (
		select given_up_at from intake_failures where project = $1 and notice_id = $2 and given_up_at is not null
	), minutes as (
		select date_trunc('minute', given_up_at, 'UTC') as start_at, min(given_up_at) as first_linked_at
		from linked group by 1
	)
	select (select count(*) from linked) = $3 and not exists (
		select 1 from minutes m
		left join operator_faults f on f.project = $1
			and f.dedupe = 'intake-gave-up:' || $1 || ':' || extract(epoch from m.start_at)::bigint
		where f.opened_at is null or m.first_linked_at < f.opened_at or coalesce((f.evidence->>'count')::bigint, 0) < (
			select count(*) from intake_failures i where i.project = $1
				and i.given_up_at >= m.start_at and i.given_up_at < m.start_at + interval '1 minute'
		)
	)`, project, row, count).Scan(&covered)
	if err != nil {
		return false, fmt.Errorf("check the intake give-ups of notice %d: %w", row, err)
	}
	return covered, nil
}

func (s *Postgres) OperatorFaults(ctx context.Context, tx pgx.Tx, project string, limit int) ([]OperatorFault, error) {
	return s.operatorFaults(ctx, tx, project, time.Time{}, limit)
}

func (s *Postgres) OperatorFaultsSince(ctx context.Context, tx pgx.Tx, project string, since time.Time) ([]OperatorFault, error) {
	return s.operatorFaults(ctx, tx, project, since, 0)
}

func (s *Postgres) operatorFaults(ctx context.Context, tx pgx.Tx, project string, since time.Time, limit int) ([]OperatorFault, error) {
	rows, err := tx.Query(ctx, `select kind, issue, dedupe, notice_row, evidence, opened_at from operator_faults
		where project = $1 and opened_at >= $2 order by opened_at desc, id desc limit nullif($3::integer, 0)`, project, since, limit)
	if err != nil {
		return nil, fmt.Errorf("read operator faults for %s: %w", project, err)
	}
	faults, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorFault, error) {
		var fault OperatorFault
		err := row.Scan(&fault.Kind, &fault.Issue, &fault.Dedupe, &fault.NoticeRow, &fault.Evidence, &fault.OpenedAt)
		return fault, err
	})
	if err != nil {
		return nil, fmt.Errorf("read operator faults for %s: %w", project, err)
	}
	return faults, nil
}
