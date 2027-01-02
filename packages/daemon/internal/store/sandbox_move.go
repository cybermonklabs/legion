package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// SandboxMove is one row of sandbox_moves: the record of one old Agent Sandbox that the project's move
// onto actors takes. Record is package sandboxmove's record, which the store keeps whole.
type SandboxMove struct {
	SandboxUID string
	Project    string
	Sandbox    string
	Kind       string
	Issue      string
	Phase      string
	Record     json.RawMessage
}

// ErrSandboxMoveChanged is a write of a move record that another write changed first.
var ErrSandboxMoveChanged = errors.New("the move record changed before the write")

// ReadSandboxMoves answers the move records of project, in Sandbox name order.
func (s *Store) ReadSandboxMoves(ctx context.Context, project string) ([]SandboxMove, error) {
	return ReadOnly(ctx, s.pool, "read the project's move records", func(ctx context.Context, tx pgx.Tx) ([]SandboxMove, error) {
		rows, err := tx.Query(ctx, `select sandbox_uid, project, sandbox, kind, issue, phase, record from sandbox_moves
			where project = $1 order by sandbox, sandbox_uid`, strings.ToUpper(project))
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (SandboxMove, error) {
			var m SandboxMove
			err := row.Scan(&m.SandboxUID, &m.Project, &m.Sandbox, &m.Kind, &m.Issue, &m.Phase, &m.Record)
			return m, err
		})
	})
}

// WriteSandboxMove writes m when the stored record of m.SandboxUID is at the phase from, or inserts it
// when from is empty and no record of it is stored. Any other stored record refuses the write with an
// error that wraps ErrSandboxMoveChanged, so two daemons that move the same Sandbox never both act on
// one phase.
func (s *Store) WriteSandboxMove(ctx context.Context, m SandboxMove, from string) error {
	m.Project = strings.ToUpper(m.Project)
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var tag pgconn.CommandTag
		var err error
		if from == "" {
			tag, err = tx.Exec(ctx, `insert into sandbox_moves (sandbox_uid, project, sandbox, kind, issue, phase, record)
				values ($1, $2, $3, $4, $5, $6, $7) on conflict (sandbox_uid) do nothing`,
				m.SandboxUID, m.Project, m.Sandbox, m.Kind, m.Issue, m.Phase, m.Record)
		} else {
			tag, err = tx.Exec(ctx, `update sandbox_moves set phase = $3, record = $4, updated_at = clock_timestamp()
				where sandbox_uid = $1 and phase = $2 and project = $5`, m.SandboxUID, from, m.Phase, m.Record, m.Project)
		}
		if err != nil {
			return fmt.Errorf("write the move record of %s: %w", m.Sandbox, err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("%w: %s is not at %q", ErrSandboxMoveChanged, m.Sandbox, from)
		}
		return nil
	})
}

// HasUnfinishedSandboxMove says whether a move record of project is short of deleted: the daemon
// still depends on the old cluster then.
func (s *Store) HasUnfinishedSandboxMove(ctx context.Context, project string) (bool, error) {
	return ReadOnly(ctx, s.pool, "read whether a move is unfinished", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var unfinished bool
		err := tx.QueryRow(ctx, `select exists (select 1 from sandbox_moves where project = $1 and phase <> 'deleted')`,
			strings.ToUpper(project)).Scan(&unfinished)
		return unfinished, err
	})
}
