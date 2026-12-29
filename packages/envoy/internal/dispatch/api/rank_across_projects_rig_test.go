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

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type crossRankTrace struct {
	mu         sync.Mutex
	statements []crossRankStatement
	running    map[uint32]*crossRankExecution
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

type crossRankExecution struct {
	request string
	sql     []string
}

type crossRankActive struct {
	pids       []int32
	statements []string
	executions map[uint32]*crossRankExecution
}

type crossRankRequest struct{}
type crossRankPaused struct{}

func crossRankMark(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, crossRankRequest{}, name)
}

func newCrossRankTrace(pause func(crossRankStatement) bool) *crossRankTrace {
	return &crossRankTrace{
		running: make(map[uint32]*crossRankExecution), pause: pause,
		arrived: make(chan crossRankStatement, 1), released: make(chan struct{}),
	}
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
	r.running[s.PID] = &crossRankExecution{request: name, sql: []string{data.SQL}}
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
	execution := &crossRankExecution{request: name}
	r.running[conn.PgConn().PID()] = execution
	for _, queued := range data.Batch.QueuedQueries {
		s := crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: queued.SQL, Args: slices.Clone(queued.Arguments)}
		r.statements = append(r.statements, s)
		execution.sql = append(execution.sql, s.SQL)
		if r.pause != nil && !r.paused && r.pause(s) {
			r.paused = true
			ctx = context.WithValue(ctx, crossRankPaused{}, s)
		}
	}
	return ctx
}

func (r *crossRankTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *crossRankTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	r.finished(conn)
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

func (r *crossRankTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.finished(conn)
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

func (r *crossRankTrace) finished(conn *pgx.Conn) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.running, conn.PgConn().PID())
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

func (r *crossRankTrace) backends(name string) []int32 {
	var pids []int32
	for _, statement := range r.of(name) {
		pid := int32(statement.PID)
		if !slices.Contains(pids, pid) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r *crossRankTrace) activeStatements(name string) crossRankActive {
	r.mu.Lock()
	defer r.mu.Unlock()
	active := crossRankActive{executions: make(map[uint32]*crossRankExecution)}
	for pid, running := range r.running {
		if running.request != name {
			continue
		}
		active.executions[pid] = running
		for _, statement := range running.sql {
			active.pids = append(active.pids, int32(pid))
			active.statements = append(active.statements, statement)
		}
	}
	return active
}

func (r *crossRankTrace) stillRunning(pid uint32, active crossRankActive) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	execution := active.executions[pid]
	return execution != nil && execution == r.running[pid]
}

func (r *crossRankRig) awaitBehind(holder pgx.Tx, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	return r.awaitBackendBehind(holder.Conn().PgConn().PID(), name, answer)
}

func (r *crossRankRig) awaitBackendBehind(holder uint32, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	return testwait.Until(r.t, name+" to queue behind the held lock", func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it queued behind the held lock", name, early.Code, early.Body)
		default:
		}
		pid := r.backendBehind(holder, name)
		return pid, pid != 0
	})
}

func (r *crossRankRig) backendBehind(holder uint32, name string) uint32 {
	r.t.Helper()
	return r.backendBehindDuring(holder, r.trace.activeStatements(name))
}

func (r *crossRankRig) backendBehindDuring(holder uint32, active crossRankActive) uint32 {
	r.t.Helper()
	var pid uint32
	err := r.db.Pool.QueryRow(context.Background(), `with recursive blockers(request_pid, pid) as (
		select activity.pid, unnest(pg_blocking_pids(activity.pid))
		from unnest($2::int[], $3::text[]) request(pid, sql) join pg_stat_activity activity using (pid)
		where activity.pid <> $1 and activity.state = 'active'
			and starts_with(request.sql, activity.query)
		union
		select request_pid, unnest(pg_blocking_pids(blockers.pid)) from blockers
	) select coalesce((select request_pid from blockers where pid = $1 order by request_pid limit 1), 0)`,
		holder, active.pids, active.statements).Scan(&pid)
	if err != nil {
		r.t.Fatal(err)
	}
	if !r.trace.stillRunning(pid, active) {
		return 0
	}
	return pid
}

func requireReadOnlyIssueHold(t *testing.T, tx pgx.Tx, key string) {
	t.Helper()
	var hasXID, holdsOwner bool
	err := tx.QueryRow(t.Context(), `select pg_current_xact_id_if_assigned() is not null, exists (
		select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted
			and objsubid = 2 and classid = $1::int::oid and objid = hashtext('issue:' || $2)::oid
	)`, store.OwnerLockNamespace, key).Scan(&hasXID, &holdsOwner)
	if err != nil || hasXID || !holdsOwner {
		t.Fatalf("owner control on %s has xid=%v, holds owner=%v, error=%v; want false, true", key, hasXID, holdsOwner, err)
	}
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

const crossRankKeyLock = `locktype = 'advisory' and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())
	and classid = ((($1::bigint) >> 32) & 4294967295)::oid and objid = (($1::bigint) & 4294967295)::oid`

func (r *crossRankRig) rankKeyWaiter(project, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	key := r.rankKey(project)
	return testwait.Until(r.t, name+" to wait for the board rank key of "+project, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it waited for the board rank key of %s", name, early.Code, early.Body, project)
		default:
		}
		var pid uint32
		active := r.trace.activeStatements(name)
		if err := r.db.Pool.QueryRow(context.Background(), `select coalesce((select lock.pid
			from pg_locks lock join pg_stat_activity activity using (pid)
			join unnest($2::int[], $3::text[]) request(pid, sql) using (pid)
			where not granted and activity.state = 'active'
				and starts_with(request.sql, activity.query) and `+crossRankKeyLock+` order by lock.pid limit 1), 0)`,
			key, active.pids, active.statements).Scan(&pid); err != nil {
			r.t.Fatal(err)
		}
		return pid, r.trace.stillRunning(pid, active)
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
