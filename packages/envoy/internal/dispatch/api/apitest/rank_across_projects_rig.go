//go:build testhooks

package apitest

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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type CrossRankTrace struct {
	mu         sync.Mutex
	statements []CrossRankStatement
	pause      func(CrossRankStatement) bool
	paused     bool
	Arrived    chan CrossRankStatement
	released   chan struct{}
	release    sync.Once
	Each       func(CrossRankStatement)
}

type CrossRankStatement struct {
	Request string
	PID     uint32
	SQL     string
	Args    []any
}

type crossRankRequest struct{}
type crossRankPaused struct{}

func CrossRankMark(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, crossRankRequest{}, name)
}

func NewCrossRankTrace(pause func(CrossRankStatement) bool) *CrossRankTrace {
	return &CrossRankTrace{pause: pause, Arrived: make(chan CrossRankStatement, 1), released: make(chan struct{})}
}

func (r *CrossRankTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" {
		return ctx
	}
	s := CrossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: data.SQL, Args: slices.Clone(data.Args)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, s)
	if r.Each != nil {
		r.Each(s)
	}
	if r.pause != nil && !r.paused && r.pause(s) {
		r.paused = true
		return context.WithValue(ctx, crossRankPaused{}, s)
	}
	return ctx
}

func (r *CrossRankTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" || data.Batch == nil {
		return ctx
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, queued := range data.Batch.QueuedQueries {
		s := CrossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: queued.SQL, Args: slices.Clone(queued.Arguments)}
		r.statements = append(r.statements, s)
		if r.pause != nil && !r.paused && r.pause(s) {
			r.paused = true
			ctx = context.WithValue(ctx, crossRankPaused{}, s)
		}
	}
	return ctx
}

func (r *CrossRankTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *CrossRankTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	s, ok := ctx.Value(crossRankPaused{}).(CrossRankStatement)
	if !ok || data.Err != nil {
		return
	}
	r.Arrived <- s
	select {
	case <-r.released:
	case <-ctx.Done():
	}
}

func (r *CrossRankTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s, ok := ctx.Value(crossRankPaused{}).(CrossRankStatement)
	if !ok || data.Err != nil {
		return
	}
	r.Arrived <- s
	select {
	case <-r.released:
	case <-ctx.Done():
	}
}

func (r *CrossRankTrace) Release() { r.release.Do(func() { close(r.released) }) }

func (r *CrossRankTrace) Of(name string) []CrossRankStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []CrossRankStatement
	for _, s := range r.statements {
		if s.Request == name {
			out = append(out, s)
		}
	}
	return out
}

type StatementHook struct {
	Request, SQL  string
	Before, After func()
}

type statementHooked struct{}

func (h *StatementHook) names(ctx context.Context, sql string) bool {
	request, _ := ctx.Value(crossRankRequest{}).(string)
	return request == h.Request && strings.Contains(sql, h.SQL)
}

func (h *StatementHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.names(ctx, data.SQL) {
		return ctx
	}
	if h.Before != nil {
		h.Before()
	}
	return context.WithValue(ctx, statementHooked{}, true)
}

func (h *StatementHook) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(statementHooked{}) != nil && h.After != nil {
		h.After()
	}
}

func (h *StatementHook) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	named := slices.ContainsFunc(data.Batch.QueuedQueries, func(queued *pgx.QueuedQuery) bool { return h.names(ctx, queued.SQL) })
	if named && h.Before != nil {
		h.Before()
	}
	return ctx
}

func (*StatementHook) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*StatementHook) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (h *StatementHook) On(handler http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(CrossRankMark(r.Context(), h.Request)))
	})
}

type CrossRankRig struct {
	T        *testing.T
	H        http.Handler
	Db       *store.Store
	Projects map[string]bool
	Trace    *CrossRankTrace
	Metrics  *metrics.Registry
}

func (r *CrossRankTrace) TxBackend(name string) uint32 {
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

func (r *CrossRankRig) AwaitBehind(holder pgx.Tx, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.T.Helper()
	return testwait.Until(r.T, name+" to queue behind the held lock", func() (uint32, bool) {
		select {
		case early := <-answer:
			r.T.Fatalf("%s answered %d %s before it queued behind the held lock", name, early.Code, early.Body)
		default:
		}
		pid := r.Trace.TxBackend(name)
		if pid == 0 {
			return 0, false
		}
		queued, err := storetest.QueuedBehind(context.Background(), holder, pid)
		if err != nil {
			r.T.Fatal(err)
		}
		return pid, queued
	})
}

func (r *CrossRankRig) Issue(project, rank string, ordinal int) string {
	r.T.Helper()
	if !r.Projects[project] {
		CreateTestProject(r.T, r.H, project)
		r.Projects[project] = true
	}
	key := CreateOutcomeIssue(r.T, r.H, project, fmt.Sprintf("Card %s %d", project, ordinal))
	SeedExec(r.T, r.Db, "board rank fixture", `update issues set rank = $2, created_at = $3 where key = $1`,
		key, rank, time.Date(2026, 1, 1, 0, 0, ordinal, 0, time.UTC))
	return key
}

type CrossRankCard struct {
	Key, Project, Rank string
}

type crossRankSnapshot struct {
	Cards  []CrossRankCard
	Cursor int64
}

func (r *CrossRankRig) Snapshot() crossRankSnapshot {
	r.T.Helper()
	rows, err := r.Db.Pool.Query(context.Background(), `select key, project_key, rank from issues order by rank, created_at, key collate "C"`)
	if err != nil {
		r.T.Fatal(err)
	}
	cards, err := pgx.CollectRows(rows, pgx.RowToStructByPos[CrossRankCard])
	if err != nil {
		r.T.Fatal(err)
	}
	var cursor int64
	if err := r.Db.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&cursor); err != nil {
		r.T.Fatal(err)
	}
	return crossRankSnapshot{cards, cursor}
}

func CrossRankKeys(cards []CrossRankCard, exclude ...string) []string {
	keys := make([]string, 0, len(cards))
	for _, card := range cards {
		if !slices.Contains(exclude, card.Key) {
			keys = append(keys, card.Key)
		}
	}
	return keys
}

func (r *CrossRankRig) KeepsOthers(before crossRankSnapshot, moved ...string) {
	r.T.Helper()
	if got, want := CrossRankKeys(r.Snapshot().Cards, moved...), CrossRankKeys(before.Cards, moved...); !slices.Equal(got, want) {
		r.T.Fatalf("order apart from moved %v: got %v, want %v", moved, got, want)
	}
}

func (r *CrossRankRig) Between(moved, after, before string, adjacent bool) {
	r.T.Helper()
	keys := CrossRankKeys(r.Snapshot().Cards)
	at := slices.Index(keys, moved)
	if after != "" {
		index := slices.Index(keys, after)
		if index < 0 || index >= at || (adjacent && index+1 != at) {
			r.T.Fatalf("%s did not land after %s (adjacent %t): %v", moved, after, adjacent, keys)
		}
	}
	if before != "" {
		index := slices.Index(keys, before)
		if index < 0 || index <= at || (adjacent && at+1 != index) {
			r.T.Fatalf("%s did not land before %s (adjacent %t): %v", moved, before, adjacent, keys)
		}
	}
}

func CrossRankPlace(after, before string) map[string]any {
	place := map[string]string{}
	if after != "" {
		place["after"] = after
	}
	if before != "" {
		place["before"] = before
	}
	return map[string]any{"rank": place}
}

func (r *CrossRankRig) Send(ctx context.Context, name, method, target string, body any) <-chan *httptest.ResponseRecorder {
	r.T.Helper()
	request := NewDispatchRequest(r.T, method, target, body, "alice").WithContext(CrossRankMark(ctx, name))
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.H.ServeHTTP(response, request)
		answer <- response
	}()
	return answer
}

func (r *CrossRankRig) Move(moved, after, before string) *httptest.ResponseRecorder {
	r.T.Helper()
	response := DispatchRequest(r.T, r.H, http.MethodPatch, "/api/v2/issues/"+moved, CrossRankPlace(after, before), "alice")
	if response.Code != http.StatusOK {
		r.T.Fatalf("move %s after %q before %q: %d %s", moved, after, before, response.Code, response.Body)
	}
	return response
}

func (r *CrossRankRig) Events(before crossRankSnapshot, moved ...string) {
	r.T.Helper()
	old, changed := map[string]string{}, map[string]string{}
	for _, card := range before.Cards {
		old[card.Key] = card.Rank
	}
	for _, card := range r.Snapshot().Cards {
		if rank, exists := old[card.Key]; exists && rank != card.Rank {
			changed[card.Key] = card.Rank
		}
	}
	rows, err := r.Db.Pool.Query(context.Background(), `select issue_key, payload from events where id > $1 and type = 'issue.updated' order by id`, before.Cursor)
	if err != nil {
		r.T.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]int{}
	for rows.Next() {
		var key string
		var raw []byte
		if err := rows.Scan(&key, &raw); err != nil {
			r.T.Fatal(err)
		}
		var payload model.IssueEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			r.T.Fatal(err)
		}
		seen[key]++
		if expected, ok := changed[key]; !ok || payload.Rank != expected || payload.Key != key || payload.Title == "" || !slices.Contains(payload.Changed, "rank") {
			r.T.Errorf("event on %s = %s; want one whole row with changed rank %q", key, raw, expected)
		}
		if want := r.Chain(key); payload.Ancestors == nil || !slices.Equal(payload.Ancestors, want) {
			r.T.Errorf("event on %s names ancestors %v, want its parent chain %v: %s", key, payload.Ancestors, want, raw)
		}
		if slices.Contains(moved, key) {
			if payload.Cause != nil {
				r.T.Errorf("moved issue %s names a cause: %+v", key, payload.Cause)
			}
		} else if payload.Cause == nil || payload.Cause.Kind != model.IssueEventCauseRank || !slices.Contains(moved, payload.Cause.Issue) || !slices.Equal(payload.Changed, []string{"rank"}) {
			r.T.Errorf("rewrite of %s names no rank cause of %v with changed rank alone: %s", key, moved, raw)
		}
	}
	if err := rows.Err(); err != nil {
		r.T.Fatal(err)
	}
	for key := range changed {
		if seen[key] != 1 {
			r.T.Errorf("%s changed rank and got %d issue.updated, want 1", key, seen[key])
		}
	}
	for key := range seen {
		if _, ok := changed[key]; !ok {
			r.T.Errorf("issue.updated on %s, whose rank did not change", key)
		}
	}
}

func (r *CrossRankRig) Chain(key string) []string {
	r.T.Helper()
	chain := []string{}
	for {
		var parent *string
		if err := r.Db.Pool.QueryRow(context.Background(), `select parent_key from issues where key = $1`, key).Scan(&parent); err != nil {
			r.T.Fatal(err)
		}
		if parent == nil {
			return chain
		}
		chain = append(chain, *parent)
		key = *parent
	}
}

func (r *CrossRankRig) RankKey(project string) int64 {
	r.T.Helper()
	var key int64
	if err := r.Db.Pool.QueryRow(context.Background(), `select hashtext('issue-rank:' || $1)::bigint`, project).Scan(&key); err != nil {
		r.T.Fatal(err)
	}
	return key
}

func (r *CrossRankRig) HoldRankKey(project string) pgx.Tx {
	r.T.Helper()
	tx, err := r.Db.Pool.Begin(context.Background())
	if err != nil {
		r.T.Fatal(err)
	}
	testcleanup.Add(r.T, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(testwait.Context(r.T), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, project); err != nil {
		r.T.Fatalf("hold the board rank key of %s: %v", project, err)
	}
	return tx
}

func (r *CrossRankRig) Begin() pgx.Tx {
	r.T.Helper()
	tx, err := r.Db.Pool.Begin(context.Background())
	if err != nil {
		r.T.Fatal(err)
	}
	testcleanup.Add(r.T, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (r *CrossRankRig) HoldOwners(keys ...string) pgx.Tx {
	r.T.Helper()
	tx := r.Begin()
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.IssueOwner(key)
	}
	if err := store.LockOwners(context.Background(), tx, owners...); err != nil {
		r.T.Fatal(err)
	}
	return tx
}

const crossRankKeyLock = `locktype = 'advisory' and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())
	and classid = ((($1::bigint) >> 32) & 4294967295)::oid and objid = (($1::bigint) & 4294967295)::oid`

func (r *CrossRankRig) RenumberKey() int64 {
	r.T.Helper()
	var key int64
	if err := r.Db.Pool.QueryRow(context.Background(), `select hashtext('issue-rank-renumber')::bigint`).Scan(&key); err != nil {
		r.T.Fatal(err)
	}
	return key
}

func (r *CrossRankRig) HoldsKeyAlone(pid uint32, key int64) bool {
	r.T.Helper()
	var held bool
	if err := r.Db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where granted and mode = 'ExclusiveLock' and pid = $2 and `+crossRankKeyLock+`)`,
		key, pid).Scan(&held); err != nil {
		r.T.Fatal(err)
	}
	return held
}

func (r *CrossRankRig) RankKeyWaiter(project, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.T.Helper()
	key := r.RankKey(project)
	return testwait.Until(r.T, name+" to wait for the board rank key of "+project, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.T.Fatalf("%s answered %d %s before it waited for the board rank key of %s", name, early.Code, early.Body, project)
		default:
		}
		pid := r.Trace.TxBackend(name)
		var waiting bool
		if err := r.Db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $2 and `+crossRankKeyLock+`)`,
			key, pid).Scan(&waiting); err != nil {
			r.T.Fatal(err)
		}
		return pid, pid != 0 && waiting
	})
}

func (r *CrossRankRig) AwaitBlockedBy(name, by string, answer <-chan *httptest.ResponseRecorder) {
	r.T.Helper()
	testwait.Until(r.T, name+" to wait for a lock of "+by, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.T.Fatalf("%s answered %d %s before it waited for %s", name, early.Code, early.Body, by)
		default:
		}
		pid := r.Trace.TxBackend(name)
		var blocked bool
		if err := r.Db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, r.Trace.TxBackend(by), pid).Scan(&blocked); err != nil {
			r.T.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
}
