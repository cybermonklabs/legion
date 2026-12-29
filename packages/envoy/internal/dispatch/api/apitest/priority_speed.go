//go:build testhooks

package apitest

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

type SpeedWork struct {
	Name     string
	Nodes    int
	Walks    int
	Answered float64
	Rows     float64
	Buffers  float64
}

func (w SpeedWork) String() string {
	return fmt.Sprintf("%s: %.0f rows and %.0f buffer accesses over %d plan nodes", w.Name, w.Rows, w.Buffers, w.Nodes)
}

type SpeedTrace struct {
	RoundTrips
	sent []SpeedStatement
}

type SpeedStatement struct {
	Sent      string
	Sql       string
	Arguments []any
}

func (s *SpeedTrace) Take() ([]SpeedStatement, int) {
	roundTrips := len(s.RoundTrips.Take())
	s.Mu.Lock()
	defer s.Mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent, roundTrips
}

var transactionEdge = regexp.MustCompile(`(?i)^\s*(begin|commit|rollback)\b`)

func (s *SpeedTrace) keep(ctx context.Context, sql string, arguments []any) {
	if ctx.Value(CountedRead{}) == nil || SettingSelect.MatchString(sql) || transactionEdge.MatchString(sql) {
		return
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	s.sent = append(s.sent, SpeedStatement{Sent: sql, Sql: cursorQuery(sql), Arguments: arguments})
}

func cursorQuery(sent string) string {
	if query, ok := SplitCursorDeclare(sent); ok {
		return query
	}
	return sent
}

func (s *SpeedTrace) TraceQueryStart(ctx context.Context, connection *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.keep(ctx, data.SQL, data.Args)
	return s.RoundTrips.TraceQueryStart(ctx, connection, data)
}

func (s *SpeedTrace) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.keep(ctx, data.SQL, data.Args)
}
