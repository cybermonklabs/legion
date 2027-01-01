package graph

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
)

const jitOff = "set local jit = off"

func (s *Server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	return graphkit.Of(s.Server).InSettingsRead(ctx, tag+jitOff, read)
}
