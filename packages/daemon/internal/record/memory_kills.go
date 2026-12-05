package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

// KeepMemoryKill keeps report in memory_kills; Store.KeepMemoryKill says what it keeps and forgets.
// Only a newly inserted row counts toward RecordsWritten.
func (s *Postgres) KeepMemoryKill(ctx context.Context, tx pgx.Tx, project string, report shimwire.LauncherMemoryKill, now time.Time) error {
	tag, err := tx.Exec(ctx, `insert into memory_kills (project, guard, sequence, at, cause, no_role) values ($1, $2, $3, $4, $5, $6)
		on conflict (project, guard, sequence) do nothing`,
		project, report.Guard, int64(report.Sequence), report.At, string(report.Cause), report.NoRole)
	if err != nil {
		return fmt.Errorf("keep the memory kill %s:%d of %s: %w", report.Guard, report.Sequence, project, err)
	}
	noteRowsWritten(ctx, tag)
	if _, err := tx.Exec(ctx, "delete from memory_kills where project = $1 and at <= $2", project, now.Add(-signals.KillSpan)); err != nil {
		return fmt.Errorf("forget the memory kills of %s an hour before %s: %w", project, now, err)
	}
	return nil
}

// MemoryKillsAfter reads project's memory_kills after after in UTC; Store.MemoryKillsAfter states the contract.
func (s *Postgres) MemoryKillsAfter(ctx context.Context, tx pgx.Tx, project string, after time.Time) ([]time.Time, error) {
	rows, err := tx.Query(ctx, "select at from memory_kills where project = $1 and at > $2 order by at", project, after)
	if err != nil {
		return nil, fmt.Errorf("read the memory kills of %s after %s: %w", project, after, err)
	}
	kills, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (time.Time, error) {
		var at time.Time
		err := row.Scan(&at)
		return at.UTC(), err
	})
	if err != nil {
		return nil, fmt.Errorf("read the memory kills of %s after %s: %w", project, after, err)
	}
	return kills, nil
}

// BeginSignalInput records project's kept_since for input; Store.BeginSignalInput states the contract.
// Only a newly inserted row counts toward RecordsWritten.
func (s *Postgres) BeginSignalInput(ctx context.Context, tx pgx.Tx, project, input string, at time.Time) error {
	tag, err := tx.Exec(ctx, `insert into signal_inputs (project, input, kept_since) values ($1, $2, $3)
		on conflict (project, input) do nothing`, project, input, at)
	if err != nil {
		return fmt.Errorf("record that %s keeps %s from %s: %w", project, input, at, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}
