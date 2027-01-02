//go:build testhooks

package apitest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// HoldMeaningStatements holds embeddings, which the meaning half of a search reads before its
// keyword statement: at a past time its meaning statement, and in the present the lock phase of its
// meaning queue, which reads embeddings and the tables of its meaning arms in the search's
// transaction before the page statement. A meaning half held there ends where the search's bound
// ends. StatementTrace.HoldMeaningPage holds the page statement of the present instead.
func HoldMeaningStatements(t *testing.T, database *store.Store) (release func()) {
	t.Helper()
	return HoldLock(t, database, "lock table embeddings in access exclusive mode")
}

const meaningPageTable = "message_blocks"

const meaningPageLockWait = 10 * time.Second

type statementLockHold struct {
	t       *testing.T
	matches func(sql string) bool
	begin   func(context.Context) (pgx.Tx, error)
	fired   bool
	mu      sync.Mutex
	closed  bool
	taken   pgx.Tx
}

type statementLockEnd struct {
	hold *statementLockHold
	pid  uint32
	sql  string
}

// HoldMeaningPage makes the first statement that page matches, the page statement of a search of
// the present, wait on a lock until its bound or a cancel ends it. As that statement starts, a
// transaction of the hold takes message_blocks in access exclusive mode, and it ends as that
// statement ends: the page's snippets read message_blocks, no statement of the search's
// transaction reads it before the page, and the keyword fallback after the page reads it freely.
// The hold fails the test where the search's transaction read message_blocks before the page, and
// at its release where no statement that page matches started.
func (s *StatementTrace) HoldMeaningPage(t *testing.T, database *store.Store, page func(sql string) bool) (release func()) {
	t.Helper()
	conn, err := database.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire the connection that holds the meaning page: %v", err)
	}
	hold := &statementLockHold{t: t, matches: page, begin: conn.Begin}
	s.Mu.Lock()
	s.lockHold = hold
	s.Mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			s.Mu.Lock()
			if s.lockHold == hold {
				s.lockHold = nil
			}
			fired := hold.fired
			s.Mu.Unlock()
			hold.mu.Lock()
			hold.closed = true
			hold.mu.Unlock()
			hold.let()
			conn.Release()
			if !fired {
				t.Errorf("no statement the meaning page hold matches started, so it held nothing")
			}
		})
	}
	testcleanup.Add(t, release)
	return release
}

func (h *statementLockHold) claim(sql string) *statementLockHold {
	if h == nil || h.fired || !h.matches(sql) {
		return nil
	}
	h.fired = true
	return h
}

func (h *statementLockHold) take(pid uint32) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false
	}
	ctx := context.Background()
	tx, err := h.begin(ctx)
	if err != nil {
		h.t.Errorf("begin the transaction that holds the meaning page: %v", err)
		return false
	}
	var read bool
	if _, err = tx.Exec(ctx, store.LocalSettingSQL, "lock_timeout", strconv.FormatInt(meaningPageLockWait.Milliseconds(), 10)); err == nil {
		err = tx.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and locktype = 'relation' and relation = to_regclass($2))`,
			int64(pid), meaningPageTable).Scan(&read)
	}
	if err == nil && read {
		err = fmt.Errorf("backend %d read %s in its transaction before the page statement, so no other transaction can hold that statement on it", pid, meaningPageTable)
	}
	if err == nil {
		_, err = tx.Exec(ctx, "lock table "+meaningPageTable+" in access exclusive mode")
	}
	if err != nil {
		_ = tx.Rollback(ctx)
		h.t.Errorf("hold the meaning page on %s: %v", meaningPageTable, err)
		return false
	}
	h.taken = tx
	return true
}

func (h *statementLockHold) let() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.taken != nil {
		_ = h.taken.Rollback(context.Background())
		h.taken = nil
	}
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
	refusal := DecodeBody[RefusalAnswer](t, answer)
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
}

func NewStatementTraceHold(t *testing.T) *statementTraceHold {
	hold := &statementTraceHold{arrived: make(chan struct{}), gate: make(chan struct{})}
	testcleanup.Add(t, hold.Release)
	return hold
}

func (h *statementTraceHold) Reached() <-chan struct{} { return h.arrived }

func (h *statementTraceHold) Wait() {
	h.arrive.Do(func() { close(h.arrived) })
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
	lockHold   *statementLockHold
	lockEnd    statementLockEnd
}

func (s *StatementTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	started := StatementTraceEvent{Pid: conn.PgConn().PID(), Sql: data.SQL}
	s.Mu.Lock()
	hold := s.starts[data.SQL]
	bound, bounded := s.bounds[data.SQL]
	if rollback := s.rollbacks[data.SQL]; rollback != nil {
		s.rollbackOf[started.Pid] = rollback
	}
	lock := s.lockHold.claim(data.SQL)
	s.Mu.Unlock()
	if hold != nil {
		hold.Wait()
	}
	if lock != nil && lock.take(started.Pid) {
		s.Mu.Lock()
		s.lockEnd = statementLockEnd{hold: lock, pid: started.Pid, sql: data.SQL}
		s.Mu.Unlock()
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
		hold.Wait()
	}
	s.Mu.Lock()
	var lock *statementLockHold
	if end := s.lockEnd; end.hold != nil && end.pid == started.Pid && end.sql == started.Sql {
		lock, s.lockEnd = end.hold, statementLockEnd{}
	}
	s.Mu.Unlock()
	if lock != nil {
		lock.let()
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
			hold.Wait()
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

const MeaningQuery = "navigation"
