package graph

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const jitOff = "set local jit = off"

func (s *Server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	return s.InSettingsRead(ctx, tag+jitOff, read)
}
