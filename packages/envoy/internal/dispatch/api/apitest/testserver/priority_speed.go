//go:build testhooks

package testserver

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

type SpeedTrace struct {
	RoundTrips
	Settings bool
	sent     []apitest.SpeedStatement
}

func (s *SpeedTrace) Take() ([]apitest.SpeedStatement, int) {
	roundTrips := len(s.RoundTrips.Take())
	s.Mu.Lock()
	defer s.Mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent, roundTrips
}

func (s *SpeedTrace) Peek() []apitest.SpeedStatement {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *SpeedTrace) keep(ctx context.Context, sql string, arguments []any) {
	if ctx.Value(apitest.CountedRead{}) == nil || !s.Settings && (apitest.SettingSelect.MatchString(sql) || apitest.TransactionEdge.MatchString(sql)) {
		return
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.sent = append(s.sent, apitest.SpeedStatement{Sent: sql, Sql: apitest.CursorQuery(sql), Arguments: arguments})
}

func (s *SpeedTrace) TraceQueryStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.keep(ctx, data.SQL, data.Args)
	return s.RoundTrips.TraceQueryStart(ctx, connection, data)
}

func (s *SpeedTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.keep(ctx, data.SQL, data.Args)
}
