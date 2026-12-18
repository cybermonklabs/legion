package api

// The rig of TestRankAcrossProjects (rank_across_projects_test.go): a test server whose statements
// a trace records and can hold, the issues it files at chosen ranks, and the checks of the one order
// and of the events a move appends.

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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// crossRankTrace records the statements of each request marked with crossRankMark, with the
// backend that ran each, and holds the first one pause matches at its end until the test lets it
// go: the barrier that stops a write between two of its statements. waits records, as each is
// sent, every begin of a transaction and every try of a session-level lock a hold makes before its
// transaction begins, whose result, and so its statements' record, comes only once the wait ends.
type crossRankTrace struct {
	mu         sync.Mutex
	statements []crossRankStatement
	waits      []crossRankStatement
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
	// At is when the statement was sent, or for a batched one when its result was read.
	At time.Time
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
	s := crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: data.SQL, Args: slices.Clone(data.Args), At: time.Now()}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, s)
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.SQL)), "begin") {
		r.waits = append(r.waits, s)
	}
	if r.pause != nil && !r.paused && r.pause(s) {
		r.paused = true
		return context.WithValue(ctx, crossRankPaused{}, s)
	}
	return ctx
}

// TraceBatchStart, TraceBatchQuery and TraceBatchEnd record each statement of a batch a marked
// request sends, as TraceQueryStart records a lone statement: the owner locks go as a batch
// (store.LockOwnersAndRead). A batched statement is never held. A batch that tries a session-level
// lock (store.WaitForSessionLock, `select pg_advisory_lock...`) is a wait as it is sent.
func (r *crossRankTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" || data.Batch == nil {
		return ctx
	}
	for _, query := range data.Batch.QueuedQueries {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(query.SQL)), "select pg_advisory_lock") {
			r.mu.Lock()
			r.waits = append(r.waits, crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: query.SQL, At: time.Now()})
			r.mu.Unlock()
		}
	}
	return ctx
}

func (r *crossRankTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: data.SQL, Args: slices.Clone(data.Args), At: time.Now()})
}

func (r *crossRankTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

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

// of is every statement the request name sent, in order.
func (r *crossRankTrace) of(name string) []crossRankStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return requestStatements(r.statements, name)
}

// waitsOf is every wait the request name began, in order (crossRankTrace.waits).
func (r *crossRankTrace) waitsOf(name string) []crossRankStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return requestStatements(r.waits, name)
}

func requestStatements(statements []crossRankStatement, name string) []crossRankStatement {
	var out []crossRankStatement
	for _, s := range statements {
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

// newCrossRankRig is a test server whose statements trace records, so a barrier can watch the
// backend of the request it holds (waitBackend); a nil trace records without holding any statement.
func newCrossRankRig(t *testing.T, trace *crossRankTrace) *crossRankRig {
	t.Helper()
	if trace == nil {
		trace = newCrossRankTrace(nil)
	}
	h, db, _ := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})
	return &crossRankRig{t: t, h: h, db: db, projects: map[string]bool{}, trace: trace}
}

// waitBackend is the backend of the latest wait the marked request name began (waitsOf), 0 before
// it began one: a transaction's begin, or a hold's try of a session-level lock, which a held
// transaction (store.Pool.BeginHolding) and a wait for a board rank key alone (boardrank.WaitKey)
// make before they begin. That backend is the one a lock it waits for is waited on, its retry's or
// its separate wait's included.
func (r *crossRankTrace) waitBackend(name string) uint32 {
	waits := r.waitsOf(name)
	if len(waits) == 0 {
		return 0
	}
	return waits[len(waits)-1].PID
}

// awaitBehind waits for the request name's wait to queue behind a lock holder holds
// (storetest.QueuedBehind on that request's own backend), and fails the test at once where the
// request answers first: it never waited there.
func (r *crossRankRig) awaitBehind(holder pgx.Tx, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	return testwait.Until(r.t, name+" to queue behind the held lock", func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it queued behind the held lock", name, early.Code, early.Body)
		default:
		}
		pid := r.trace.waitBackend(name)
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

// issue files an issue of project and sets its rank and its creation time, the second ordinal
// of 2026: two issues of one ordinal tie on created_at, and their keys order them.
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

// send serves one marked request on a goroutine of its own, bounded by ctx, and answers its
// recorder on the channel it returns.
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

// events holds that every issue whose rank changed since before got exactly one issue.updated
// with its new rank, its whole row and its parent chain as its ancestors ([] for a root), the moved
// issues naming no cause and every other naming one of them, with changed rank alone.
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

// chain is the parent chain of the issue key, parent first up to the root, read a link at a time
// from parent_key, so it is no copy of the walk the server runs.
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

// rankKey is project's board rank key, hashtext('issue-rank:' || project).
func (r *crossRankRig) rankKey(project string) int64 {
	r.t.Helper()
	var key int64
	if err := r.db.Pool.QueryRow(context.Background(), `select hashtext('issue-rank:' || $1)::bigint`, project).Scan(&key); err != nil {
		r.t.Fatal(err)
	}
	return key
}

// holdRankKey takes project's board rank key in a transaction of the test's, rolled back at the
// end of the test unless the test ends it first.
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

// holdOwners takes the owner locks of keys in a transaction of the test's.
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

// crossRankKeyLock matches a board rank key's lock in this test's own database: advisory locks
// are per database, and other tests' databases share the server.
const crossRankKeyLock = `locktype = 'advisory' and objsubid = 1
	and database = (select oid from pg_database where datname = current_database())
	and classid = ((($1::bigint) >> 32) & 4294967295)::oid and objid = (($1::bigint) & 4294967295)::oid`

// rankKeyWaiter waits for the request name's latest wait (waitBackend) to wait for project's board
// rank key, and answers its backend. It fails the test at once where the request answers first.
func (r *crossRankRig) rankKeyWaiter(project, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	key := r.rankKey(project)
	return testwait.Until(r.t, name+" to wait for the board rank key of "+project, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it waited for the board rank key of %s", name, early.Code, early.Body, project)
		default:
		}
		pid := r.trace.waitBackend(name)
		var waiting bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $2 and `+crossRankKeyLock+`)`,
			key, pid).Scan(&waiting); err != nil {
			r.t.Fatal(err)
		}
		return pid, pid != 0 && waiting
	})
}

// heldRankProjects is which of projects pid holds the board rank key of.
func (r *crossRankRig) heldRankProjects(pid uint32, projects ...string) []string {
	r.t.Helper()
	var held []string
	for _, project := range projects {
		var holds bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where granted and pid = $2 and `+crossRankKeyLock+`)`,
			r.rankKey(project), pid).Scan(&holds); err != nil {
			r.t.Fatal(err)
		}
		if holds {
			held = append(held, project)
		}
	}
	return held
}

// crossRankContext is a request's context: the test binary's deadline, which a barrier, not a
// machine-speed bound, orders.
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
