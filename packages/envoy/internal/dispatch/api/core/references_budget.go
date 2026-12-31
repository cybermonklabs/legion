package core

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) InSettingsRead(ctx context.Context, settings string, read func(tx pgx.Tx) error) error {
	return s.InSettingsReadWith(ctx, pgx.TxOptions{}, settings, read)
}

func (s *Server) InSettingsReadWith(ctx context.Context, options pgx.TxOptions, settings string, read func(tx pgx.Tx) error) error {
	tx, err := s.beginWith(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), store.AbortedStatementBound)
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
