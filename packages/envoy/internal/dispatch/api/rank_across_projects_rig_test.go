package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type crossRankTrace struct {
	mu         sync.Mutex
	statements []crossRankStatement
	pause      func(crossRankStatement) bool
	paused     bool
	arrived    chan crossRankStatement
	released   chan struct{}
	release    sync.Once
}

type crossRankStatement struct {
	Request string
	PID     uint32
	SQL     string
	Args    []any
}

type crossRankRequest struct{}
type crossRankPaused struct{}

func crossRankMark(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, crossRankRequest{}, name)
}

func newCrossRankTrace(pause func(crossRankStatement) bool) *crossRankTrace {
	return &crossRankTrace{pause: pause, arrived: make(chan crossRankStatement, 1), released: make(chan struct{})}
}

func (r *crossRankTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" {
		return ctx
	}
	s := crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: data.SQL, Args: slices.Clone(data.Args)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, s)
	if r.pause != nil && !r.paused && r.pause(s) {
		r.paused = true
		return context.WithValue(ctx, crossRankPaused{}, s)
	}
	return ctx
}

func (r *crossRankTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" || data.Batch == nil {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		s := crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: queued.SQL, Args: slices.Clone(queued.Arguments)}
		r.statements = append(r.statements, s)
		if r.pause != nil && !r.paused && r.pause(s) {
			r.paused = true
			ctx = context.WithValue(ctx, crossRankPaused{}, s)
		}
	}
	return ctx
}

func (r *crossRankTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *crossRankTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	s, ok := ctx.Value(crossRankPaused{}).(crossRankStatement)
	if !ok || data.Err != nil {
		return
	}
	r.arrived <- s
	select {
	case <-r.released:
	case <-ctx.Done():
	}
}

func (r *crossRankTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s, ok := ctx.Value(crossRankPaused{}).(crossRankStatement)
	if !ok || data.Err != nil {
		return
	}
	r.arrived <- s
	select {
	case <-r.released:
	case <-ctx.Done():
	}
}

func (r *crossRankTrace) Release() { r.release.Do(func() { close(r.released) }) }

func (r *crossRankTrace) of(name string) []crossRankStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []crossRankStatement
	for _, s := range r.statements {
		if s.Request == name {
			out = append(out, s)
		}
	}
	return out
}

type statementHook struct {
	request, sql  string
	before, after func()
}

type statementHooked struct{}

func (h *statementHook) names(ctx context.Context, sql string) bool {
	request, _ := ctx.Value(crossRankRequest{}).(string)
	return request == h.request && strings.Contains(sql, h.sql)
}

func (h *statementHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.names(ctx, data.SQL) {
		return ctx
	}
	if h.before != nil {
		h.before()
	}
	return context.WithValue(ctx, statementHooked{}, true)
}

func (h *statementHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(statementHooked{}) != nil && h.after != nil {
		h.after()
	}
}

func (h *statementHook) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	named := slices.ContainsFunc(data.Batch.QueuedQueries, func(queued *pgx.QueuedQuery) bool { return h.names(ctx, queued.SQL) })
	if named && h.before != nil {
		h.before()
	}
	return ctx
}

func (*statementHook) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*statementHook) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (h *statementHook) on(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(crossRankMark(r.Context(), h.request)))
	})
}

type crossRankRig struct {
	t        *testing.T
	h        http.Handler
	db       *store.Store
	projects map[string]bool
	trace    *crossRankTrace
}

func newCrossRankRig(t *testing.T, trace *crossRankTrace) *crossRankRig {
	t.Helper()
	if trace == nil {
		trace = newCrossRankTrace(nil)
	}
	h, db, _ := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})
	return &crossRankRig{t: t, h: h, db: db, projects: map[string]bool{}, trace: trace}
}

func (r *crossRankRig) elsewhere() *crossRankRig {
	r.t.Helper()
	other := *r
	other.h, _, _ = newTestServer(r.t, testServerOptions{store: storetest.Reopened(r.t, r.db, func(*pgxpool.Config) {}), settle: time.Hour})
	return &other
}

func (r *crossRankTrace) txBackend(name string) uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	var pid uint32
	for _, s := range r.statements {
		if s.Request == name && strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SQL)), "begin") {
			pid = s.PID
		}
	}
	return pid
}

func (r *crossRankRig) awaitBehind(holder pgx.Tx, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	return testwait.Until(r.t, name+" to queue behind the held lock", func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it queued behind the held lock", name, early.Code, early.Body)
		default:
		}
		pid := r.trace.txBackend(name)
		if pid == 0 {
			return 0, false
		}
		queued, err := storetest.QueuedBehind(context.Background(), holder, pid)
		if err != nil {
			r.t.Fatal(err)
		}
		return pid, queued
	})
}

func (r *crossRankRig) issue(project, rank string, ordinal int) string {
	r.t.Helper()
	if !r.projects[project] {
		createTestProject(r.t, r.h, project)
		r.projects[project] = true
	}
	key := createOutcomeIssue(r.t, r.h, project, fmt.Sprintf("Card %s %d", project, ordinal))
	seedExec(r.t, r.db, "board rank fixture", `update issues set rank = $2, created_at = $3 where key = $1`,
		key, rank, time.Date(2026, 1, 1, 0, 0, ordinal, 0, time.UTC))
	return key
}

type crossRankCard struct {
	Key, Project, Rank string
}

type crossRankSnapshot struct {
	cards  []crossRankCard
	cursor int64
}

func (r *crossRankRig) snapshot() crossRankSnapshot {
	r.t.Helper()
	rows, err := r.db.Pool.Query(context.Background(), `select key, project_key, rank from issues order by rank, created_at, key collate "C"`)
	if err != nil {
		r.t.Fatal(err)
	}
	cards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[crossRankCard])
	if err != nil {
		r.t.Fatal(err)
	}
	var cursor int64
	if err := r.db.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&cursor); err != nil {
		r.t.Fatal(err)
	}
	return crossRankSnapshot{cards, cursor}
}

func crossRankKeys(cards []crossRankCard, exclude ...string) []string {
	keys := make([]string, 0, len(cards))
	for _, card := range cards {
		if !slices.Contains(exclude, card.Key) {
			keys = append(keys, card.Key)
		}
	}
	return keys
}

func (r *crossRankRig) keepsOthers(before crossRankSnapshot, moved ...string) {
	r.t.Helper()
	if got, want := crossRankKeys(r.snapshot().cards, moved...), crossRankKeys(before.cards, moved...); !slices.Equal(got, want) {
		r.t.Fatalf("order apart from moved %v: got %v, want %v", moved, got, want)
	}
}

func (r *crossRankRig) between(moved, after, before string, adjacent bool) {
	r.t.Helper()
	keys := crossRankKeys(r.snapshot().cards)
	at := slices.Index(keys, moved)
	if after != "" {
		index := slices.Index(keys, after)
		if index < 0 || index >= at || (adjacent && index+1 != at) {
			r.t.Fatalf("%s did not land after %s (adjacent %t): %v", moved, after, adjacent, keys)
		}
	}
	if before != "" {
		index := slices.Index(keys, before)
		if index < 0 || index <= at || (adjacent && at+1 != index) {
			r.t.Fatalf("%s did not land before %s (adjacent %t): %v", moved, before, adjacent, keys)
		}
	}
}

func crossRankPlace(after, before string) map[string]any {
	place := map[string]string{}
	if after != "" {
		place["after"] = after
	}
	if before != "" {
		place["before"] = before
	}
	return map[string]any{"rank": place}
}

func (r *crossRankRig) send(ctx context.Context, name, method, target string, body any) <-chan *httptest.ResponseRecorder {
	r.t.Helper()
	request := newDispatchRequest(r.t, method, target, body, "alice").WithContext(crossRankMark(ctx, name))
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.h.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func (r *crossRankRig) move(moved, after, before string) *httptest.ResponseRecorder {
	r.t.Helper()
	response := dispatchRequest(r.t, r.h, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(after, before), "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("move %s after %q before %q: %d %s", moved, after, before, response.Code, response.Body)
	}
	return response
}

func (r *crossRankRig) events(before crossRankSnapshot, moved ...string) {
	r.t.Helper()
	old, changed := map[string]string{}, map[string]string{}
	for _, card := range before.cards {
		old[card.Key] = card.Rank
	}
	for _, card := range r.snapshot().cards {
		if rank, exists := old[card.Key]; exists && rank != card.Rank {
			changed[card.Key] = card.Rank
		}
	}
	rows, err := r.db.Pool.Query(context.Background(), `select issue_key, payload from events where id > $1 and type = 'issue.updated' order by id`, before.cursor)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			r.t.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			r.t.Fatal(err)
		}
		seen[key]++
		if expected, ok := changed[key]; !ok || payload.Rank != expected || payload.Key != key || payload.Title == "" || !slices.Contains(payload.Changed, "rank") {
			r.t.Errorf("event on %s = %s; want one whole row with changed rank %q", key, raw, expected)
		}
		if want := r.chain(key); payload.Ancestors == nil || !slices.Equal(payload.Ancestors, want) {
			r.t.Errorf("event on %s names ancestors %v, want its parent chain %v: %s", key, payload.Ancestors, want, raw)
		}
		if slices.Contains(moved, key) {
			if payload.Cause != nil {
				r.t.Errorf("moved issue %s names a cause: %+v", key, payload.Cause)
			}
		} else if payload.Cause == nil || payload.Cause.Kind != model.IssueEventCauseRank || !slices.Contains(moved, payload.Cause.Issue) || !slices.Equal(payload.Changed, []string{"rank"}) {
			r.t.Errorf("rewrite of %s names no rank cause of %v with changed rank alone: %s", key, moved, raw)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatal(err)
	}
	for key := range changed {
		if seen[key] != 1 {
			r.t.Errorf("%s changed rank and got %d issue.updated, want 1", key, seen[key])
		}
	}
	for key := range seen {
		if _, ok := changed[key]; !ok {
			r.t.Errorf("issue.updated on %s, whose rank did not change", key)
		}
	}
}

func (r *crossRankRig) chain(key string) []string {
	r.t.Helper()
	chain := []string{}
	for {
		var parent *string
		if err := r.db.Pool.QueryRow(context.Background(), `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
			r.t.Fatal(err)
		}
		if parent == nil {
			return chain
		}
		chain = append(chain, *parent)
		key = *parent
	}
}

func (r *crossRankRig) rankKey(project string) int64 {
	r.t.Helper()
	var key int64
	if err := r.db.Pool.QueryRow(context.Background(), `select hashtext('issue-rank:' || $1)::bigint`, project).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *crossRankRig) holdRankKey(project string) pgx.Tx {
	r.t.Helper()
	tx, err := r.db.Pool.Begin(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	testcleanup.Add(r.t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		r.t.Fatal(err)
	}
	return tx
}

func (r *crossRankRig) holdOwners(keys ...string) pgx.Tx {
	r.t.Helper()
	tx, err := r.db.Pool.Begin(context.Background())
	if err != nil {
		r.t.Fatal(err)
	}
	testcleanup.Add(r.t, func() { _ = tx.Rollback(context.Background()) })
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.IssueOwner(key)
	}
	if err := store.LockOwners(context.Background(), tx, owners...); err != nil {
		r.t.Fatal(err)
	}
	return tx
}

func (r *crossRankTrace) rankTries(name, project string) int {
	tries := 0
	for _, s := range r.of(name) {
		named := slices.ContainsFunc(s.Args, func(arg any) bool {
			projects, _ := arg.([]string)
			return slices.Contains(projects, project)
		})
		if named && strings.Contains(s.SQL, "issue-rank:") {
			tries++
		}
	}
	return tries
}

func (r *crossRankRig) awaitRankTries(project, name string, answer <-chan *httptest.ResponseRecorder) {
	r.t.Helper()
	before := r.trace.rankTries(name, project)
	testwait.Until(r.t, name+" to find the board rank key of "+project+" held and try it again", func() (int, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s while the board rank key of %s was held", name, early.Code, early.Body, project)
		default:
		}
		tries := r.trace.rankTries(name, project) - before
		return tries, tries >= 2
	})
}

func (r *crossRankRig) awaitBlockedBy(name, by string, answer <-chan *httptest.ResponseRecorder) {
	r.t.Helper()
	testwait.Until(r.t, name+" to wait for a lock of "+by, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it waited for %s", name, early.Code, early.Body, by)
		default:
		}
		pid := r.trace.txBackend(name)
		var blocked bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, r.trace.txBackend(by), pid).Scan(&blocked); err != nil {
			r.t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
}

func crossRankContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithCancel(testwait.Context(t))
}

func requireCrossRank(t *testing.T, what string, answer <-chan *httptest.ResponseRecorder, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := testwait.Receive(t, what+" to finish", answer)
	if response.Code != status {
		t.Fatalf("%s: %d %s, want %d", what, response.Code, response.Body, status)
	}
	return response
}
