package record

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func (s *Postgres) StartHandout(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues i set declared_seq = null, declared_at = null, caught_up_seq = coalesce(i.caught_up_seq, 0),
		handout_seq = greatest(i.handout_seq, i.last_dispatch_seq,
		coalesce(i.awaiting_since_seq, 0),
		coalesce((select c.claim_seq from dispatch_claims c where c.key = i.key), 0),
		coalesce((select max(greatest(a.seq, a.waiting_on_seq, a.closed_seq, a.person_seq, a.person_answer_seq)) from root_asks a where a.issue = i.key), 0),
		-- max over the issue's gate rows, one for each step it gates: the handout takes in the
		-- newest review the record holds of any of them, and a scalar subquery of several rows
		-- would refuse the handout instead. A person's approval a basis holds apart
		-- (kept_person_seq) is one of them; the basis's own approval is a place in the
		-- ancestor's event log, not this issue's, and is no part of it.
		coalesce((select max(greatest(coalesce(g.approved_seq, 0), coalesce(g.told_changes_seq, 0), coalesce(g.kept_person_seq, 0))) from design_gates g where g.issue = i.key), 0))
		where i.key = $1`, issue)
	if err != nil {
		return fmt.Errorf("start a handout to %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) RestartCaughtUp(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set caught_up_seq = 0 where key = $1`, issue)
	if err != nil {
		return fmt.Errorf("restart the catch-up cursor of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) Declare(ctx context.Context, tx pgx.Tx, issue string, mark EventMark) error {
	if mark.Seq <= 0 {
		return fmt.Errorf("declare a hand-back of %s: the hand-back has no sequence", issue)
	}
	var at any
	if !mark.At.IsZero() {
		at = mark.At
	}
	tag, err := tx.Exec(ctx, `update issues set declared_seq = greatest(coalesce(declared_seq, $2), $2),
		declared_at = case when declared_seq is null or $2 > declared_seq then $3::timestamptz
			when $2 = declared_seq then coalesce($3::timestamptz, declared_at) else declared_at end
		where key = $1`, issue, mark.Seq, at)
	if err != nil {
		return fmt.Errorf("declare a hand-back of %s at %d: %w", issue, mark.Seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) TakeInThrough(ctx context.Context, tx pgx.Tx, issue string, seq int64) error {
	tag, err := tx.Exec(ctx, `update issues set handout_seq = greatest(handout_seq, $2),
		declared_at = case when declared_seq <= $2 then null else declared_at end,
		declared_seq = case when declared_seq <= $2 then null else declared_seq end
		where key = $1`, issue, seq)
	if err != nil {
		return fmt.Errorf("take in the hand-backs of %s through %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) ClearDeclared(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update issues set declared_seq = null, declared_at = null where key = $1`, issue)
	if err != nil {
		return fmt.Errorf("clear the hand-back of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CaughtUpSeq(ctx context.Context, tx pgx.Tx, issue string) (int64, bool, error) {
	var seq *int64
	if err := tx.QueryRow(ctx, `select caught_up_seq from issues where key = $1`, issue).Scan(&seq); err != nil {
		return 0, false, fmt.Errorf("read the catch-up cursor of %s: %w", issue, err)
	}
	if seq == nil {
		return 0, false, nil
	}
	return *seq, true, nil
}

func (s *Postgres) SetCaughtUp(ctx context.Context, tx pgx.Tx, issue string, seq int64) error {
	if seq < 0 {
		return fmt.Errorf("set the catch-up cursor of %s: sequence %d is negative", issue, seq)
	}
	tag, err := tx.Exec(ctx, `update issues set caught_up_seq = greatest(coalesce(caught_up_seq, 0), $2) where key = $1`, issue, seq)
	if err != nil {
		return fmt.Errorf("set the catch-up cursor of %s at %d: %w", issue, seq, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) CheckStatesSeqs(ctx context.Context, tx pgx.Tx, issues []string) (map[string]int64, error) {
	cursors := make(map[string]int64, len(issues))
	if len(issues) == 0 {
		return cursors, nil
	}
	rows, err := tx.Query(ctx, `select key, coalesce(check_states_seq, 0) from issues where key = any($1)`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the check states cursors of %d issues: %w", len(issues), err)
	}
	var key string
	var seq int64
	if _, err := pgx.ForEachRow(rows, []any{&key, &seq}, func() error {
		cursors[key] = seq
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the check states cursors of %d issues: %w", len(issues), err)
	}
	return cursors, nil
}

func (s *Postgres) SetCheckStatesSeq(ctx context.Context, tx pgx.Tx, issue string, seq int64) error {
	if seq < 0 {
		return fmt.Errorf("set the check states cursor of %s: sequence %d is negative", issue, seq)
	}
	if _, err := tx.Exec(ctx, `update issues set check_states_seq = greatest(coalesce(check_states_seq, 0), $2) where key = $1`, issue, seq); err != nil {
		return fmt.Errorf("set the check states cursor of %s at %d: %w", issue, seq, err)
	}
	return nil
}

const (
	setCheckStatesSerial = `update issues set check_states_seq = greatest(coalesce(check_states_seq, 0), $2),
		check_states_serial = greatest(check_states_serial, $3) where key = $1`
	raiseCheckStatesSerial = setCheckStatesSerial + ` and $3::bigint > 0 and check_states_serial >= $3::bigint - 1`
)

func (s *Postgres) SetCheckStatesSerial(ctx context.Context, tx pgx.Tx, issue string, seq, serial int64) error {
	return writeCheckStatesSerial(ctx, tx, setCheckStatesSerial, issue, seq, serial)
}

func (s *Postgres) RaiseCheckStatesSerial(ctx context.Context, tx pgx.Tx, issue string, seq, serial int64) error {
	return writeCheckStatesSerial(ctx, tx, raiseCheckStatesSerial, issue, seq, serial)
}

func writeCheckStatesSerial(ctx context.Context, tx pgx.Tx, statement, issue string, seq, serial int64) error {
	if seq < 0 || serial < 0 {
		return fmt.Errorf("set the check states cursor of %s: sequence %d or serial %d is negative", issue, seq, serial)
	}
	if _, err := tx.Exec(ctx, statement, issue, seq, serial); err != nil {
		return fmt.Errorf("set the check states cursor of %s at %d, serial %d: %w", issue, seq, serial, err)
	}
	return nil
}
