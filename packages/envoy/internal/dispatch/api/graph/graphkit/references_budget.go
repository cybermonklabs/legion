package graphkit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func (s *Server) InSettingsRead(ctx context.Context, settings string, read func(tx pgx.Tx) error) error {
	return s.InSettingsReadWith(ctx, pgx.TxOptions{}, settings, read)
}

func (s *Server) InSettingsReadWith(ctx context.Context, options pgx.TxOptions, settings string, read func(tx pgx.Tx) error) error {
	tx, err := s.BeginWith(ctx, options)
	if err != nil {
		return err
	}
	defer store.RollbackDetached(ctx, tx)
	if _, err := tx.Exec(ctx, settings); err != nil {
		return err
	}
	return read(tx)
}
