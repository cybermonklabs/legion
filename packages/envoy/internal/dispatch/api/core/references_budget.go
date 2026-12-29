package core

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func (s *Server) InSettingsRead(ctx context.Context, settings string, read func(tx pgx.Tx) error) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, settings); err != nil {
		return err
	}
	return read(tx)
}

type RefusedRow struct {
	Err error `json:"-" dispatch:"private"`
}

func (r RefusedRow) Scan(...any) error { return r.Err }
