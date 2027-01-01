//go:build testhooks

package testserver

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type sentStatements struct{ RoundTrips }

func (s *sentStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *sentStatements) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.Record(ctx, data.SQL)
}
