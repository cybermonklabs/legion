//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func HoldMeaningStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return HoldLock(t, database, "lock table embeddings in access exclusive mode")
}

func AliceSearch(ctx context.Context, path, query string) *http.Request {
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, path+"?"+query, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	return request
}

func SearchBeforeTheBinaryDeadline(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	testwait.Returns(t, "the search to answer", func() { handler.ServeHTTP(recorder, request) })
	return recorder
}

func RequireSearchTimedOut(t *testing.T, answer *httptest.ResponseRecorder, bound time.Duration, found string) {
	t.Helper()
	if answer.Code != http.StatusServiceUnavailable {
		t.Fatalf("search under a statement the server ends: status=%d body=%s, want 503 SEARCH_TIMEOUT",
			answer.Code, answer.Body.String())
	}
	refusal := DecodeBody[ApiErrorBody](t, answer)
	if want := "the search did not finish within its " + bound.String() + " bound, so its result is unknown: this is not an empty result"; refusal.Code != apicode.SearchTimeout.V1Name() || !strings.Contains(refusal.Error, want) {
		t.Fatalf("search under a statement the server ends answered %s, want the code SEARCH_TIMEOUT and an error "+
			"naming the %s bound in force and saying its result is unknown (%q)", answer.Body.String(), bound, want)
	}
	if strings.Contains(strings.ToLower(refusal.Error), "try again") {
		t.Fatalf("search under a statement the server ends answered %q, want no advice to try again: a refusal every caller repeats multiplies the load that caused it", refusal.Error)
	}
	if strings.Contains(answer.Body.String(), found) {
		t.Fatalf("search under a statement the server ends answered results: %s", answer.Body.String())
	}
}

func SearchTransactionBegins(sql string) bool {
	text := strings.ToLower(strings.TrimSpace(sql))
	return text == "begin" || strings.HasPrefix(text, "begin ") || strings.HasPrefix(text, "start transaction")
}

func SearchTransactionEnds(sql string) bool {
	switch strings.ToLower(strings.TrimSpace(sql)) {
	case "commit", "rollback", "end", "abort":
		return true
	}
	return false
}

type BackendStatement struct {
	Pid uint32
	Sql string
}

type BackendStatements struct {
	mu   sync.Mutex
	seen []BackendStatement
}

func (b *BackendStatements) Record(conn *pgx.Conn, sql string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seen = append(b.seen, BackendStatement{Pid: conn.PgConn().PID(), Sql: sql})
}

func (b *BackendStatements) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.Record(conn, data.SQL)
	return ctx
}

func (b *BackendStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *BackendStatements) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (b *BackendStatements) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	b.Record(conn, data.SQL)
}

func (b *BackendStatements) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (b *BackendStatements) Statements() []BackendStatement {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.seen)
}

type RefusingQueryEmbedder struct {
	*FakeEmbedder
	Refused string
}

func (e RefusingQueryEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if inputType == embed.InputQuery && slices.Contains(texts, e.Refused) {
		return nil, errors.New("the model service did not answer")
	}
	return e.FakeEmbedder.Embed(ctx, texts, inputType)
}

type StatementTraceEvent struct {
	Ended bool
	Pid   uint32
	Sql   string
	Err   error
}

// String is the event as a failure prints it: its text cut to its first 60 characters, since a
// search statement runs to kilobytes.
func (e StatementTraceEvent) String() string {
	what, text := "start", strings.Join(strings.Fields(e.Sql), " ")
	if e.Ended {
		what = "end"
	}
	if len(text) > 60 {
		text = text[:60] + "…"
	}
	if e.Err != nil {
		return fmt.Sprintf("%s on %d of %q: %v", what, e.Pid, text, e.Err)
	}
	return fmt.Sprintf("%s on %d of %q", what, e.Pid, text)
}

type statementTraceKey struct{}

type statementTraceHold struct {
	arrived, gate chan struct{}
	arrive, open  sync.Once
	first         uint32
}

func NewStatementTraceHold(t *testing.T) *statementTraceHold {
	hold := &statementTraceHold{arrived: make(chan struct{}), gate: make(chan struct{})}
	testcleanup.Add(t, hold.Release)
	return hold
}

func (h *statementTraceHold) Reached() <-chan struct{} { return h.arrived }

func (h *statementTraceHold) FirstBackend() uint32 {
	<-h.arrived
	return h.first
}

func (h *statementTraceHold) Wait(pid uint32) {
	h.arrive.Do(func() {
		h.first = pid
		close(h.arrived)
	})
	<-h.gate
}

func (h *statementTraceHold) Release() { h.open.Do(func() { close(h.gate) }) }

type StatementTrace struct {
	Mu         sync.Mutex
	Events     []StatementTraceEvent
	starts     map[string]*statementTraceHold
	bounds     map[string]time.Duration
	rollbacks  map[string]*statementTraceHold
	rollbackOf map[uint32]*statementTraceHold
}

func (s *StatementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	started := StatementTraceEvent{Pid: conn.PgConn().PID(), Sql: data.SQL}
	s.Mu.Lock()
	hold := s.starts[data.SQL]
	bound, bounded := s.bounds[data.SQL]
	if rollback := s.rollbacks[data.SQL]; rollback != nil {
		s.rollbackOf[started.Pid] = rollback
	}
	s.Mu.Unlock()
	if hold != nil {
		hold.Wait(started.Pid)
	}
	if bounded {
		_, _ = conn.Exec(ctx, store.StatementTimeoutSetting(bound))
	}
	s.Mu.Lock()
	s.Events = append(s.Events, started)
	s.Mu.Unlock()
	return context.WithValue(ctx, statementTraceKey{}, started)
}

func (s *StatementTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	started, _ := ctx.Value(statementTraceKey{}).(StatementTraceEvent)
	var hold *statementTraceHold
	if strings.EqualFold(strings.TrimSpace(started.Sql), "rollback") {
		s.Mu.Lock()
		hold = s.rollbackOf[started.Pid]
		delete(s.rollbackOf, started.Pid)
		s.Mu.Unlock()
	}
	if hold != nil {
		hold.Wait(started.Pid)
	}
	s.Mu.Lock()
	s.Events = append(s.Events, StatementTraceEvent{Ended: true, Pid: started.Pid, Sql: started.Sql, Err: data.Err})
	s.Mu.Unlock()
}

func (s *StatementTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	pid := conn.PgConn().PID()
	for _, queued := range data.Batch.QueuedQueries {
		s.Mu.Lock()
		hold := s.starts[queued.SQL]
		s.Mu.Unlock()
		if hold != nil {
			hold.Wait(pid)
		}
	}
	s.Mu.Lock()
	defer s.Mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		s.Events = append(s.Events, StatementTraceEvent{Pid: pid, Sql: queued.SQL})
	}
	return ctx
}

func (s *StatementTrace) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	pid := conn.PgConn().PID()
	s.Mu.Lock()
	s.Events = append(s.Events, StatementTraceEvent{Ended: true, Pid: pid, Sql: data.SQL, Err: data.Err})
	s.Mu.Unlock()
}

func (s *StatementTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *StatementTrace) HoldStart(t *testing.T, sql string) *statementTraceHold {
	t.Helper()
	hold := NewStatementTraceHold(t)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.starts == nil {
		s.starts = map[string]*statementTraceHold{}
	}
	s.starts[sql] = hold
	return hold
}

func (s *StatementTrace) BoundStart(sql string, bound time.Duration) {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.bounds == nil {
		s.bounds = map[string]time.Duration{}
	}
	s.bounds[sql] = bound
}

func (s *StatementTrace) HoldRollbackAfter(t *testing.T, sql string) *statementTraceHold {
	t.Helper()
	hold := NewStatementTraceHold(t)
	s.Mu.Lock()
	defer s.Mu.Unlock()
	if s.rollbacks == nil {
		s.rollbacks, s.rollbackOf = map[string]*statementTraceHold{}, map[uint32]*statementTraceHold{}
	}
	s.rollbacks[sql] = hold
	return hold
}

func (s *StatementTrace) Recorded() []StatementTraceEvent {
	s.Mu.Lock()
	defer s.Mu.Unlock()
	return slices.Clone(s.Events)
}

const HedgeQuery = "navigation"
