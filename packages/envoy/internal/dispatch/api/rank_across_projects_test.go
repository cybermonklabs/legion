package api

// TestRankAcrossProjects holds INFRA-8196's c-rows (and c-rank-contention's subtest n): a move
// between neighbours of any project, the one board order rank, created_at, key, and the list
// orders that read it.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRankAcrossProjects(t *testing.T) {
	t.Parallel()
	t.Run("a", testCrossRankConcurrentGap)
	t.Run("b", testCrossRankEqualRun)
	t.Run("c", testCrossRankOwnLock)
	t.Run("d", testCrossRankProjectOrders)
	t.Run("e", testCrossRankEvents)
	t.Run("f", testCrossRankScalePlan)
	t.Run("g", testCrossRankOneNeighbour)
	t.Run("h", testCrossRankRestarts)
	t.Run("i", testCrossRankWaitsForCreate)
	t.Run("j", testCrossRankLists)
	t.Run("k", testCrossRankCollidingKeys)
	t.Run("l", testCrossRankHiddenRun)
	t.Run("m", testCrossRankEarlierProcess)
	t.Run("n", testCrossRankContention)
	t.Run("o", testCrossRankOwnPrivateProject)
	t.Run("p", testCrossRankKeyCollation)
	t.Run("equal run versus a same-project move", testCrossRankEqualVersusOrdinary)
	t.Run("equal run stays visible to incremental reads after a lock wait", testCrossRankUpdatedSince)
	t.Run("equal move with a parent change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "parent")
	})
	t.Run("equal move with a priority change versus a dependency write", func(t *testing.T) {
		testCrossRankEqualVersusDependencyWrite(t, "priority")
	})
	t.Run("equal move lock order", testCrossRankEqualMoveLockOrder)
	t.Run("a move naming one neighbour holds the issue on its other side", testCrossRankLoneNeighbourVersusEqualRun)
}

// crossRankTrace records the statements of each request marked with crossRankMark, with the
// backend that ran each, and holds the first one pause matches at its end until the test lets it
// go: the barrier that stops a write between two of its statements.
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

// TraceBatchStart, TraceBatchQuery and TraceBatchEnd record each statement of a batch a marked
// request sends, as TraceQueryStart records a lone statement: the owner locks go as a batch
// (store.LockOwnersAndRead). A batched statement is never held.
func (r *crossRankTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (r *crossRankTrace) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	name, _ := ctx.Value(crossRankRequest{}).(string)
	if name == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.statements = append(r.statements, crossRankStatement{Request: name, PID: conn.PgConn().PID(), SQL: data.SQL, Args: slices.Clone(data.Args)})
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

// newCrossRankRig is a test server whose statements trace records, so a barrier can watch the
// backend of the request it holds (txBackend); a nil trace records without holding any statement.
func newCrossRankRig(t *testing.T, trace *crossRankTrace) *crossRankRig {
	t.Helper()
	if trace == nil {
		trace = newCrossRankTrace(nil)
	}
	h, db, _ := newTestServer(t, testServerOptions{settle: time.Hour, tracer: trace})
	return &crossRankRig{t: t, h: h, db: db, projects: map[string]bool{}, trace: trace}
}

// txBackend is the backend of the latest transaction the marked request name began, 0 before it
// began one: the one a lock it waits for is waited on, its retry's or its separate wait's included.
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

// awaitBehind waits for the request name's transaction to queue behind a lock holder holds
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
// with its new rank and its whole row, the moved issues naming no cause and every other naming
// one of them, with changed rank alone.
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

// rankKeyWaiter waits for the request name's latest transaction to wait for project's board rank
// key, and answers its backend. It fails the test at once where the request answers first.
func (r *crossRankRig) rankKeyWaiter(project, name string, answer <-chan *httptest.ResponseRecorder) uint32 {
	r.t.Helper()
	key := r.rankKey(project)
	return testwait.Until(r.t, name+" to wait for the board rank key of "+project, func() (uint32, bool) {
		select {
		case early := <-answer:
			r.t.Fatalf("%s answered %d %s before it waited for the board rank key of %s", name, early.Code, early.Body, project)
		default:
		}
		pid := r.trace.txBackend(name)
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

// (a) Two moves at once, of two projects, into the gap between two issues of a third: both are
// held at the first neighbour's owner lock, then let go; each lands between its neighbours.
func testCrossRankConcurrentGap(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b := r.issue("TT", "A", 1), r.issue("TT", "M", 2)
	p, q := r.issue("PP", "z", 3), r.issue("RR", "y", 4)
	before := r.snapshot()
	holder := r.holdOwners(a, b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	moveP := r.send(ctx, "move P", http.MethodPatch, "/api/v1/issues/"+p, crossRankPlace(a, b))
	moveR := r.send(ctx, "move R", http.MethodPatch, "/api/v1/issues/"+q, crossRankPlace(a, b))
	r.awaitBehind(holder, "move P", moveP)
	r.awaitBehind(holder, "move R", moveR)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "move P", moveP, http.StatusOK)
	requireCrossRank(t, "move R", moveR, http.StatusOK)
	r.between(p, a, b, false)
	r.between(q, a, b, false)
	r.keepsOthers(before, p, q)
	r.events(before, p, q)
}

// (b) A move between two issues of two projects with equal ranks, and one where a third issue
// of that rank lies after them, keep every other issue's place.
func testCrossRankEqualRun(t *testing.T) {
	for _, third := range []bool{false, true} {
		t.Run(strconv.FormatBool(third), func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			// One creation time: the keys order the two.
			a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 1)
			if third {
				r.issue("CC", "M", 2)
			}
			r.issue("DD", "N", 3)
			moved := r.issue("PP", "z", 4)
			before := r.snapshot()
			r.move(moved, a, b)
			r.between(moved, a, b, true)
			r.keepsOthers(before, moved)
			r.events(before, moved)
		})
	}
}

// (c) While an ordinary move between issues of another project holds its transaction open, it
// holds no board rank key but its own project's.
func testCrossRankOwnLock(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "A", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	before := r.snapshot()
	holder := r.holdOwners(b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := r.send(ctx, "own lock", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	pid := r.awaitBehind(holder, "own lock", answer)
	if held := r.heldRankProjects(pid, "AA", "BB", "PP"); !slices.Equal(held, []string{"PP"}) {
		t.Fatalf("the move holds the board rank keys of %v, want PP's alone", held)
	}
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "own lock", answer, http.StatusOK)
	r.between(moved, a, b, true)
	r.events(before, moved)
}

// (d) Each project's order, read before and after twenty moves across projects, is the same
// apart from the moved issues; the moves take four of each project's six issues, so two stay
// unmoved in each project and their order can show a reversal; and each move keeps every other
// issue's place.
func testCrossRankProjectOrders(t *testing.T) {
	r := newCrossRankRig(t, nil)
	projects := []string{"AA", "BB", "CC", "DD"}
	ranks := []string{"B", "F", "K", "M", "R", "W"}
	var candidates []string
	for i, project := range projects {
		for j, rank := range ranks {
			key := r.issue(project, rank, i*len(ranks)+j)
			if j%3 != 1 {
				candidates = append(candidates, key)
			}
		}
	}
	before := r.snapshot()
	var moved []string
	for n := range 20 {
		issue := candidates[(n*7)%len(candidates)]
		order := crossRankKeys(r.snapshot().cards, issue)
		at := (n * 5) % (len(order) - 1)
		step := r.snapshot()
		r.move(issue, order[at], order[at+1])
		r.between(issue, order[at], order[at+1], true)
		r.keepsOthers(step, issue)
		r.events(step, issue)
		moved = append(moved, issue)
	}
	after := r.snapshot()
	for _, project := range projects {
		of := func(cards []crossRankCard) []string {
			var out []string
			for _, card := range cards {
				if card.Project == project && !slices.Contains(moved, card.Key) {
					out = append(out, card.Key)
				}
			}
			return out
		}
		if got, want := of(after.cards), of(before.cards); !slices.Equal(got, want) {
			t.Fatalf("project %s's order apart from the moved issues: got %v, want %v", project, got, want)
		}
	}
}

// (e) A move between equal neighbours appends one issue.updated, with its new rank, for each
// issue whose rank it changed, beside the moved issue's own, also with a title in the write.
func testCrossRankEvents(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, c := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("CC", "M", 3)
	moved := r.issue("PP", "z", 4)
	before := r.snapshot()
	response := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved,
		map[string]any{"title": "Moved with a new title", "rank": map[string]string{"after": a, "before": b}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("move with a title: %d %s", response.Code, response.Body)
	}
	r.between(moved, a, b, true)
	r.events(before, moved)
	for _, key := range []string{b, c} {
		var title string
		if err := r.db.Pool.QueryRow(context.Background(), `select payload->>'title' from events where issue_key = $1 and id > $2`, key, before.cursor).Scan(&title); err != nil {
			t.Fatal(err)
		}
		if title == "Moved with a new title" {
			t.Fatalf("the rewrite of %s carries the moved issue's title", key)
		}
	}
}

func testCrossRankUpdatedSince(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, c := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("CC", "M", 3)
	moved := r.issue("PP", "z", 4)
	before := r.snapshot()
	holder := r.holdOwners(b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := r.send(ctx, "equal run after an incremental read", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	r.awaitBehind(holder, "equal run after an incremental read", answer)
	var cut time.Time
	if err := r.db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "equal run after an incremental read", answer, http.StatusOK)
	for _, route := range []struct{ path, parameter string }{
		{"/api/v1/issues?order=rank", "updated_since"},
		{"/api/v2/issues?sort=rank", "updated_from"},
	} {
		target := route.path + "&" + route.parameter + "=" + cut.UTC().Format(time.RFC3339Nano)
		rows, _ := crossRankListed(t, dispatchRequest(t, r.h, http.MethodGet, target, nil, "alice"))
		if got, want := crossRankRowKeys(rows), []string{moved, b, c}; !slices.Equal(got, want) {
			t.Fatalf("%s lists %v, want each rank changed after the read %v", target, got, want)
		}
	}
	r.keepsOthers(before, moved)
	r.events(before, moved)
}

// (g) Moves that name one neighbour, whose next issue in the one order is of another project,
// land directly next to the named neighbour: after only, before only, at both ends of the order,
// and next to a neighbour of equal rank.
func testCrossRankOneNeighbour(t *testing.T) {
	for _, row := range []struct {
		name             string
		after, equal, at bool
	}{
		{name: "after", after: true}, {name: "before"},
		{name: "after-equal", after: true, equal: true}, {name: "before-equal", equal: true},
		{name: "after-the-last", after: true, at: true}, {name: "before-the-first", at: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCrossRankRig(t, nil)
			lower, upper := "F", "R"
			if row.equal {
				upper = lower
			}
			first := r.issue("AA", lower, 1)
			second := r.issue("BB", upper, 2)
			moved := r.issue("PP", "z", 3)
			if !row.at {
				r.issue("CC", "A", 0)
				seedExec(t, r.db, "an issue after the pair", `update issues set rank = 'x' where key = $1`, moved)
				r.issue("DD", "w", 5)
			}
			before := r.snapshot()
			switch {
			case row.after && row.at:
				r.move(moved, second, "")
				r.between(moved, second, "", true)
			case row.at:
				r.move(moved, "", first)
				r.between(moved, "", first, true)
			case row.after:
				r.move(moved, first, "")
				r.between(moved, first, second, true)
			default:
				r.move(moved, "", second)
				r.between(moved, first, second, true)
			}
			r.keepsOthers(before, moved)
			r.events(before, moved)
		})
	}
}

// (h) Two moves at once between equal neighbours, each run holding the other's moved issue,
// both finish; and a move held after it read its run, while a new issue of that rank joins the
// run, reads the run again under its locks and keeps the new issue's place.
func testCrossRankRestarts(t *testing.T) {
	t.Run("two-runs", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a := r.issue("AA", "M", 1)
		x, y := r.issue("PP", "M", 2), r.issue("QQ", "M", 3)
		z := r.issue("RR", "M", 4)
		holder := r.holdOwners(a, x, y, z)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		moveX := r.send(ctx, "equal X", http.MethodPatch, "/api/v1/issues/"+x, crossRankPlace(a, y))
		moveY := r.send(ctx, "equal Y", http.MethodPatch, "/api/v1/issues/"+y, crossRankPlace(a, x))
		r.awaitBehind(holder, "equal X", moveX)
		r.awaitBehind(holder, "equal Y", moveY)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		answers := []*httptest.ResponseRecorder{testwait.Receive(t, "equal X", moveX), testwait.Receive(t, "equal Y", moveY)}
		for _, answer := range answers {
			if answer.Code != http.StatusOK {
				t.Fatalf("a move of the two runs: %d %s", answer.Code, answer.Body)
			}
		}
		keys := crossRankKeys(r.snapshot().cards)
		if slices.Index(keys, a) != 0 || slices.Index(keys, z) != 3 {
			t.Fatalf("the two runs' order: %v; want %s first and %s last", keys, a, z)
		}
	})
	t.Run("new-run-member", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
		c := r.issue("CC", "M", 4)
		moved := r.issue("PP", "z", 5)
		holder := r.holdOwners(c)
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "joining run", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		r.awaitBehind(holder, "joining run", answer)
		joined := r.issue("DD", "M", 3)
		before := r.snapshot()
		// The move must take the owner lock of the issue that joined its run before it rewrites
		// that issue: held here, the move waits for it and answers only once it is free.
		joinedOwner := r.holdOwners(joined)
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		r.awaitBehind(joinedOwner, "joining run", answer)
		// A writer that holds joined's owner lock writes its row, as every writer of an issue does.
		// A move that rewrote joined's rank before it took that owner lock holds the row: this
		// write waits for the move while the move waits for the owner lock, and Postgres ends one
		// of the two as a deadlock.
		rowWrite := testwait.Context(t)
		if _, err := joinedOwner.Exec(rowWrite, `update issues set title = title where key = $1`, joined); err != nil {
			t.Fatalf("a write of %s under its owner lock: %v; the move wrote its row without that lock", joined, err)
		}
		if err := joinedOwner.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "joining run", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.between(joined, b, c, true)
	})
}

// (i) A create in project Q holding Q's rank lock, held after it read Q's last rank, while a move
// between equal neighbours of another project would rewrite Q's last issue: the move waits for
// Q's rank key, and once the create commits no two issues of Q share a rank and the new issue is
// last in Q.
func testCrossRankWaitsForCreate(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "Q create" && strings.Contains(s.SQL, "order by rank desc limit 1")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1, moved := r.issue("AA", "M", 1), r.issue("QQ", "M", 2), r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "Q create", http.MethodPost, "/api/v1/issues", map[string]any{"project": "QQ", "title": "New in Q", "force": true})
	testwait.Receive(t, "the create to read Q's last rank", trace.arrived)
	move := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.rankKeyWaiter("QQ", "equal move", move)
	select {
	case response := <-move:
		t.Fatalf("the move finished without waiting for Q's rank key: %d %s", response.Code, response.Body)
	default:
	}
	trace.Release()
	created := createdIssue(t, "Q create", requireCrossRank(t, "Q create", create, http.StatusCreated))
	requireCrossRank(t, "equal move", move, http.StatusOK)
	r.between(moved, a, q1, true)
	var shared int
	var last string
	if err := r.db.Pool.QueryRow(context.Background(), `select count(*) - count(distinct rank),
		(select key from issues where project_key = 'QQ' order by rank desc limit 1) from issues where project_key = 'QQ'`).Scan(&shared, &last); err != nil {
		t.Fatal(err)
	}
	if shared != 0 || last != created.Key {
		t.Fatalf("Q holds %d shared ranks and %s last, want none and %s", shared, last, created.Key)
	}
}

// crossRankListed is the keys of a list answer: an array, or a page of items.
func crossRankListed(t *testing.T, response *httptest.ResponseRecorder) ([]model.IssueSummary, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body)
	}
	var page struct {
		Items  []model.IssueSummary `json:"items"`
		Issues []model.IssueSummary `json:"issues"`
		Total  int                  `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var rows []model.IssueSummary
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode list: %v: %s", err, response.Body)
		}
		return rows, len(rows)
	}
	if page.Items != nil {
		return page.Items, page.Total
	}
	return page.Issues, page.Total
}

func crossRankRowKeys(rows []model.IssueSummary) []string {
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = row.Key
	}
	return keys
}

// oneOrder sorts rows in the one board order: rank as bytes, created_at, key as bytes.
func oneOrder(rows []model.IssueSummary) []model.IssueSummary {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b model.IssueSummary) int {
		if order := strings.Compare(a.Rank, b.Rank); order != 0 {
			return order
		}
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return sorted
}

// pages reads target page by page with limit 2 and answers the joined rows and the total.
func crossRankPages(t *testing.T, h http.Handler, target string) []model.IssueSummary {
	t.Helper()
	var joined []model.IssueSummary
	for offset := 0; ; offset += 2 {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		rows, total := crossRankListed(t, dispatchRequest(t, h, http.MethodGet, target+separator+"limit=2&offset="+strconv.Itoa(offset), nil, "alice"))
		joined = append(joined, rows...)
		if offset+2 >= total {
			if len(joined) != total {
				t.Fatalf("%s: joined %d rows of a total of %d", target, len(joined), total)
			}
			return joined
		}
	}
}

// (j) Each filter of each list route lists the filtered issues in the one order with the order
// rank, page by page across page boundaries; v1 at a cut lists the order of the cut; v2 refuses
// as_of; each route's default order stays status first; an empty page and the last page hold.
func testCrossRankLists(t *testing.T) {
	handler, database, settle := newIssueAtCutServer(t)
	r := &crossRankRig{t: t, h: handler, db: database, projects: map[string]bool{}}
	parent := r.issue("AA", "C", 1)
	// The fixture sets ranks with SQL, which appends no event; a write after it puts the rank in
	// an event, which the list at a cut reads.
	if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"title": "Parent of the list"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("fixture %s: %d %s", parent, response.Code, response.Body)
	}
	createTestPriority(t, handler, map[string]any{"id": "rank-list-goal", "title": "Rank list goal"}, "alice")
	// fixture is each issue of the list, with what each filter reads of it as the fixture wrote it.
	type listed struct {
		key, project, status, label string
		priority, advances, pinned  bool
	}
	var parentStatus string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, parent).Scan(&parentStatus); err != nil {
		t.Fatal(err)
	}
	fixture := []listed{{key: parent, project: "AA", status: parentStatus}}
	var keys []string
	for i, row := range []struct {
		project, rank, status, label string
	}{
		{"AA", "M", "todo", "red"}, {"BB", "M", "in_progress", ""}, {"CC", "M", "todo", "red"},
		{"BB", "D", "backlog", "red"}, {"AA", "D", "todo", ""}, {"CC", "T", "in_progress", "red"},
		{"BB", "T", "todo", ""}, {"AA", "X", "backlog", "red"}, {"CC", "B", "todo", ""},
		{"BB", "K", "done", ""}, {"CC", "K", "done", "red"},
	} {
		key := r.issue(row.project, row.rank, 10+i)
		fields := map[string]any{"status": row.status, "parent": parent}
		if row.label != "" {
			fields["labels"] = []string{row.label}
		}
		if i%3 == 0 {
			fields["priority"] = 1
		}
		if i%2 == 0 {
			fields["advances"] = []string{"rank-list-goal"}
		}
		if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"); response.Code != http.StatusOK {
			t.Fatalf("fixture %s: %d %s", key, response.Code, response.Body)
		}
		if i%4 == 0 {
			if pinned := dispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
				t.Fatalf("pin %s: %d %s", key, pinned.Code, pinned.Body)
			}
		}
		keys = append(keys, key)
		fixture = append(fixture, listed{key, row.project, row.status, row.label, i%3 == 0, i%2 == 0, i%4 == 0})
	}
	closedWindow := url.QueryEscape("2026-01-01T00:00:00Z")
	// Each filter's expected issues are the fixture's that the filter takes, as the fixture wrote
	// them, in the one order read from the table (r.snapshot), so no route's statement decides
	// what the order rank must list.
	takes := func(filter string, issue listed) bool {
		switch {
		case filter == "":
			return true
		case filter == "status=todo":
			return issue.status == "todo"
		case filter == "status=todo&status=backlog":
			return issue.status == "todo" || issue.status == "backlog"
		case filter == "project=AA":
			return issue.project == "AA"
		case filter == "project=AA&project=CC":
			return issue.project == "AA" || issue.project == "CC"
		case filter == "label=red":
			return issue.label == "red"
		case filter == "parent="+parent:
			return issue.key != parent
		case filter == "open=true":
			return issue.status != "done"
		case filter == "status=in_progress&label=red":
			return issue.status == "in_progress" && issue.label == "red"
		case filter == "priority=1":
			return issue.priority
		case filter == "advances=rank-list-goal", filter == "advances=rank-list-goal&own=true":
			return issue.advances
		case filter == "pinned=true":
			return issue.pinned
		case strings.HasPrefix(filter, "closed_"):
			return issue.status == "done"
		}
		t.Fatalf("no expected membership for filter %q", filter)
		return false
	}
	for _, version := range []string{"v1", "v2"} {
		orderKey, projectFilter := "order", "project=AA"
		if version == "v2" {
			orderKey = "sort"
		}
		closed := "closed_since=" + closedWindow
		if version == "v2" {
			closed = "closed_from=" + closedWindow
		}
		filters := []string{"", "status=todo", "status=todo&status=backlog", projectFilter, "label=red", "parent=" + parent,
			"open=true", "status=in_progress&label=red", "priority=1", "advances=rank-list-goal", "advances=rank-list-goal&own=true",
			"pinned=true", closed}
		if version == "v2" {
			filters = append(filters, "project=AA&project=CC")
		}
		for _, filter := range filters {
			base := "/api/" + version + "/issues"
			if filter != "" {
				base += "?" + filter
			}
			all := crossRankPages(t, handler, base)
			var want []string
			for _, card := range r.snapshot().cards {
				if at := slices.IndexFunc(fixture, func(issue listed) bool { return issue.key == card.Key }); at >= 0 && takes(filter, fixture[at]) {
					want = append(want, card.Key)
				}
			}
			if len(want) == 0 {
				t.Fatalf("%s %q: the fixture holds no issue the filter takes, so the row could not fail", version, filter)
			}
			separator := "?"
			if filter != "" {
				separator = "&"
			}
			if got := crossRankRowKeys(crossRankPages(t, handler, base+separator+orderKey+"=rank")); !slices.Equal(got, want) {
				t.Fatalf("%s %q in the order rank: %v, want %v", version, filter, got, want)
			}
			if version == "v2" {
				got := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-rank"))
				slices.Reverse(want)
				if !slices.Equal(got, want) {
					t.Fatalf("v2 %q sort=-rank: %v, want %v", filter, got, want)
				}
				status := crossRankRowKeys(crossRankPages(t, handler, base))
				reverse := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-status"))
				slices.Reverse(reverse)
				if !slices.Equal(status, reverse) {
					t.Fatalf("v2 %q sort=-status is not the reverse of the default: %v, %v", filter, reverse, status)
				}
			}
			if got, want := crossRankRowKeys(all), crossRankRowKeys(statusFirst(all)); !slices.Equal(got, want) {
				t.Fatalf("%s %q default order: %v, want status first %v", version, filter, got, want)
			}
		}
		empty, total := crossRankListed(t, dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&limit=5&offset=500", nil, "alice"))
		if len(empty) != 0 || total != len(keys)+1 {
			t.Fatalf("%s empty page: %d rows of %d", version, len(empty), total)
		}
		// A page named by its offset alone takes the default page bound and starts at that row of
		// the one order.
		whole := crossRankRowKeys(crossRankPages(t, handler, "/api/"+version+"/issues?"+orderKey+"=rank"))
		offsetOnly, offsetTotal := crossRankListed(t, dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&offset=3", nil, "alice"))
		if got := crossRankRowKeys(offsetOnly); !slices.Equal(got, whole[3:]) || offsetTotal != len(whole) {
			t.Fatalf("%s offset=3 alone: %v of %d, want %v of %d", version, got, offsetTotal, whole[3:], len(whole))
		}
	}
	if refused := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?sort=rank&as_of=2026-01-01T00:00:00Z", nil, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("v2 as_of: %d %s, want 400", refused.Code, refused.Body)
	} else if code, _ := refusalOf(t, refused); code != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("v2 as_of: %s, want QUERY_KEY_UNKNOWN", refused.Body)
	}
	if refused := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?order=priority", nil, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("v1 order=priority: %d %s, want 400", refused.Code, refused.Body)
	}
	settle()
	atCut := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank"))
	var cut time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	awaitGoClockPast(t, "the cut's read", cut)
	r.move(keys[len(keys)-1], keys[0], "")
	settle()
	if got := crossRankRowKeys(crossRankPages(t, handler, withAsOfValue(t, "/api/v1/issues?order=rank", cut.UTC().Format(time.RFC3339Nano)))); !slices.Equal(got, atCut) {
		t.Fatalf("v1 order rank at the cut: %v, want %v", got, atCut)
	}
	if now := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank")); slices.Equal(now, atCut) {
		t.Fatalf("the move changed no order of the present: %v", now)
	}
}

// statusFirst sorts rows as each route's default order does: the lifecycle status, then the
// one order.
func statusFirst(rows []model.IssueSummary) []model.IssueSummary {
	sorted := oneOrder(rows)
	slices.SortStableFunc(sorted, func(a, b model.IssueSummary) int {
		return slices.Index(model.IssueStatuses, a.Status) - slices.Index(model.IssueStatuses, b.Status)
	})
	return sorted
}

// (k) Two projects whose names give one board rank key: moves at once that lock the keys of
// {P, R} and of {R, T} all finish within the test's bound, and the try statement sorts and
// deduplicates its numeric keys before it calls a try.
func testCrossRankCollidingKeys(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	var pair []string
	if err := r.db.Pool.QueryRow(context.Background(), `select array_agg(p order by p collate "C") from (
		select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where hashtext('issue-rank:' || p) = (
			select hashtext('issue-rank:' || ('K' || n)) from generate_series(1, 400000) as n
			group by 1 having count(*) > 1 limit 1)
		limit 2) found`).Scan(&pair); err != nil || len(pair) != 2 {
		t.Fatalf("find two project names of one rank key: %v %v", pair, err)
	}
	// P and T give one rank key; each move's run lies in R, so one move tries the keys of {P, R}
	// and the other those of {R, T}. R's name lies between P's and T's, so an order by name would
	// take P then R in one move and R then T, P's key, in the other: they would cross. In key
	// order, the one key P and T share and R's are taken in one order by both.
	p, tt := pair[0], pair[1]
	if r.rankKey(p) != r.rankKey(tt) {
		t.Fatalf("%s and %s give keys %d and %d", p, tt, r.rankKey(p), r.rankKey(tt))
	}
	var rr string
	if err := r.db.Pool.QueryRow(context.Background(), `select p from (select 'K' || n as p from generate_series(1, 400000) as n) names
		where p collate "C" > $1::text collate "C" and p collate "C" < $2::text collate "C"
			and hashtext('issue-rank:' || p) <> hashtext('issue-rank:' || $1::text)
		order by p collate "C" limit 1`, p, tt).Scan(&rr); err != nil {
		t.Fatalf("find a project name between %s and %s: %v", p, tt, err)
	}
	if !(p < rr && rr < tt) || r.rankKey(rr) == r.rankKey(p) {
		t.Fatalf("R %s is not between %s and %s by name with a key of its own", rr, p, tt)
	}
	a, r1 := r.issue("AA", "M", 1), r.issue(rr, "M", 2)
	c, r2 := r.issue("BB", "N", 3), r.issue(rr, "N", 4)
	movedP, movedT := r.issue(p, "y", 5), r.issue(tt, "z", 6)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	holder := r.holdOwners(a, c)
	first := r.send(ctx, "keys P R", http.MethodPatch, "/api/v1/issues/"+movedP, crossRankPlace(a, r1))
	second := r.send(ctx, "keys R T", http.MethodPatch, "/api/v1/issues/"+movedT, crossRankPlace(c, r2))
	r.awaitBehind(holder, "keys P R", first)
	r.awaitBehind(holder, "keys R T", second)
	if err := holder.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "keys P R", first, http.StatusOK)
	requireCrossRank(t, "keys R T", second, http.StatusOK)
	r.between(movedP, a, r1, true)
	r.between(movedT, c, r2, true)
	var try *crossRankStatement
	for _, s := range trace.of("keys R T") {
		if strings.Contains(s.SQL, "pg_try_advisory_xact_lock") {
			try = &s
		}
	}
	if try == nil {
		t.Fatal("the equal move sent no try statement")
	}
	requireRankTryPlanSortsKeys(t, r.db, *try)
}

// requireRankTryPlanSortsKeys explains the try statement and holds that the window numbering
// the keys sorts them by their numeric key and reads them from a grouping by key, so each key is
// tried once and in key order before any volatile try call runs on it.
func requireRankTryPlanSortsKeys(t *testing.T, database *store.Store, try crossRankStatement) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var raw string
	if err := tx.QueryRow(context.Background(), `explain (verbose, format json) `+try.SQL, try.Args...).Scan(&raw); err != nil {
		t.Fatalf("explain the try statement: %v", err)
	}
	var plans []struct {
		Plan crossRankPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(raw), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the try plan: %v: %s", err, raw)
	}
	var window *crossRankPlanNode
	plans[0].Plan.walk(func(node *crossRankPlanNode) {
		if node.NodeType == "WindowAgg" {
			window = node
		}
	})
	if window == nil {
		t.Fatalf("the try statement numbers no keys in a window: %s", raw)
	}
	sorted, grouped, tries := false, false, false
	window.walk(func(node *crossRankPlanNode) {
		if node.NodeType == "Sort" && len(node.SortKey) > 0 && strings.Contains(node.SortKey[0], "hashtext") {
			sorted = true
		}
		if node.NodeType == "Aggregate" {
			grouped = true
		}
		for _, output := range node.Output {
			tries = tries || strings.Contains(output, "pg_try_advisory_xact_lock")
		}
	})
	if !sorted || !grouped || tries {
		t.Fatalf("the try statement's window sorts by the numeric key %t, groups by it %t, and calls no try below it %t: %s", sorted, grouped, !tries, raw)
	}
}

type crossRankPlanNode struct {
	NodeType string              `json:"Node Type"`
	SortKey  []string            `json:"Sort Key"`
	Output   []string            `json:"Output"`
	Plans    []crossRankPlanNode `json:"Plans"`
}

func (n *crossRankPlanNode) walk(visit func(*crossRankPlanNode)) {
	visit(n)
	for i := range n.Plans {
		n.Plans[i].walk(visit)
	}
}

// (l) An equal run that holds, after the second visible neighbour, an issue of a project C the
// writer may not see: the move succeeds, C's issue keeps its place with a new rank, its event
// names the writer and the moved issue, and nothing the writer reads names C's issue.
func testCrossRankHiddenRun(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	createTestProject(t, rig.handler, "VISIBLE")
	a := rig.issue(t, brokerTestProject, "Visible after", nil)
	b := rig.issue(t, "VISIBLE", "Visible before", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden run issue", nil)
	moved := rig.issue(t, brokerTestProject, "The writer's issue", nil)
	rig.makePrivate(t)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for i, key := range []string{a, b, hidden} {
		seedExec(t, r.db, "visible and hidden equal run", `update issues set rank = 'M', created_at = $2 where key = $1`, key, time.Date(2026, 1, 1, 0, 0, i+1, 0, time.UTC))
	}
	seedExec(t, r.db, "the move's issue outside the run", `update issues set rank = 'z' where key = $1`, moved)
	if denied := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{"title": "Forbidden"}); denied.Code < 400 {
		t.Fatalf("the writer writes C: %d %s", denied.Code, denied.Body)
	}
	unseen := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(hidden, ""))
	missing := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(missingIssue, ""))
	if unseen.Code != http.StatusBadRequest || unseen.Body.String() != missing.Body.String() {
		t.Fatalf("a neighbour of C answers %d %s, a missing one %d %s", unseen.Code, unseen.Body, missing.Code, missing.Body)
	}
	before := r.snapshot()
	answer := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
	if answer.Code != http.StatusOK {
		t.Fatalf("move through a hidden run: %d %s", answer.Code, answer.Body)
	}
	if strings.Contains(answer.Body.String(), hidden) {
		t.Fatalf("the answer names %s: %s", hidden, answer.Body)
	}
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
	r.events(before, moved)
	// The writer is the actor of the moved issue's own event of this write.
	var writer model.Actor
	if err := r.db.Pool.QueryRow(context.Background(), `select actor from events where id > $1 and type = 'issue.updated' and issue_key = $2`,
		before.cursor, moved).Scan(&writer); err != nil {
		t.Fatalf("read the move's own event: %v", err)
	}
	if writer.Kind != "session" || writer.ID != brokerTestSession {
		t.Fatalf("the move's own event names actor %+v, want the scoped token's session", writer)
	}
	rows, err := r.db.Pool.Query(context.Background(), `select issue_key, actor, payload::text from events where id > $1 and type = 'issue.updated'`, before.cursor)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	sawHidden := false
	for rows.Next() {
		var key, raw string
		var actor model.Actor
		if err := rows.Scan(&key, &actor, &raw); err != nil {
			t.Fatal(err)
		}
		if key == hidden {
			sawHidden = true
			if actor.Kind != writer.Kind || actor.ID != writer.ID || !strings.Contains(raw, `"issue": "`+moved+`"`) && !strings.Contains(raw, `"issue":"`+moved+`"`) {
				t.Fatalf("the hidden issue's event names actor %+v and payload %s", actor, raw)
			}
		} else if strings.Contains(raw, hidden) {
			t.Fatalf("the event of %s names %s: %s", key, hidden, raw)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !sawHidden {
		t.Fatal("the hidden issue got no event")
	}
}

// (m) While a live process of a release that records no rank lock order serves, a move between
// equal neighbours answers 409 RANK_CONTENDED and changes nothing, a move between unequal ones
// succeeds, and once that process's heartbeat lapses the equal move succeeds.
func testCrossRankEarlierProcess(t *testing.T) {
	r := newCrossRankRig(t, nil)
	a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
	low, high, other := r.issue("TT", "A", 4), r.issue("TT", "G", 5), r.issue("QQ", "y", 6)
	var earlier string
	if err := r.db.Pool.QueryRow(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour') returning instance::text`, store.OwnerLockProtocol).Scan(&earlier); err != nil {
		t.Fatal(err)
	}
	untouched := r.written()
	refused := dispatchRequest(t, r.h, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b), "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" {
		t.Fatalf("equal move beside an earlier release: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if now := r.written(); now != untouched {
		t.Fatal("the refused move changed issues or events")
	}
	r.move(other, low, high)
	seedExec(t, r.db, "the earlier process's heartbeat lapses", `update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		earlier, (processes.LiveWindow + time.Second).Seconds())
	before := r.snapshot()
	r.move(moved, a, b)
	r.between(moved, a, b, true)
	r.keepsOthers(before, moved)
}

func (r *crossRankRig) written() string {
	r.t.Helper()
	var state string
	if err := r.db.Pool.QueryRow(context.Background(), `select jsonb_build_object(
		'issues', (select jsonb_agg(jsonb_build_array(key, rank, last_seq) order by key) from issues),
		'events', (select count(*) from events))::text`).Scan(&state); err != nil {
		r.t.Fatal(err)
	}
	return state
}

// (n) With barriers, four failed equal-path rank tries on an unchanged placement: during each
// separate wait the abandoned attempt's owners are free, then the move finishes with one event per
// changed issue and no 409; a cancelled wait returns and leaves its backend holding no lock.
func testCrossRankContention(t *testing.T) {
	t.Run("four-collisions", func(t *testing.T) {
		r := newCrossRankRig(t, nil)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		r.issue("TAIL", "zz", 4)
		before := r.snapshot()
		holder := r.holdRankKey("BB")
		ctx, cancel := crossRankContext(t)
		defer cancel()
		answer := r.send(ctx, "four collisions", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		for collision := 1; collision <= 4; collision++ {
			waiter := r.rankKeyWaiter("BB", "four collisions", answer)
			owners, err := r.db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = owners.Rollback(context.Background()) })
			if err := store.LockOwners(ctx, owners, store.IssueOwner(a), store.IssueOwner(b), store.IssueOwner(moved)); err != nil {
				t.Fatalf("collision %d: the owners stay held during the rank wait: %v", collision, err)
			}
			_ = owners.Rollback(context.Background())
			var others int
			if err := r.db.Pool.QueryRow(ctx, `select count(*) from pg_locks where pid = $1 and granted and locktype = 'advisory'`, waiter).Scan(&others); err != nil || others != 0 {
				t.Fatalf("collision %d: the waiting backend holds %d advisory locks (%v)", collision, others, err)
			}
			if collision == 4 {
				break
			}
			next, err := r.db.Pool.Begin(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = next.Rollback(context.Background()) })
			queued := make(chan error, 1)
			go func() {
				_, err := next.Exec(context.Background(), `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "BB")
				queued <- err
			}()
			nextPID := next.Conn().PgConn().PID()
			testwait.Eventually(t, "the next blocker to queue behind the held key", func() bool {
				queued, err := storetest.QueuedBehind(context.Background(), holder, nextPID)
				if err != nil {
					t.Fatal(err)
				}
				return queued
			})
			if err := holder.Commit(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the next blocker to take the key", queued); err != nil {
				t.Fatal(err)
			}
			holder = next
		}
		if err := holder.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
		requireCrossRank(t, "four collisions", answer, http.StatusOK)
		r.between(moved, a, b, true)
		r.keepsOthers(before, moved)
		r.events(before, moved)
	})
	t.Run("cancel-separate-wait", func(t *testing.T) {
		trace := newCrossRankTrace(nil)
		r := newCrossRankRig(t, trace)
		a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
		untouched := r.written()
		r.holdRankKey("BB")
		ctx, cancel := context.WithCancel(testwait.Context(t))
		answer := r.send(ctx, "cancelled wait", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b))
		waiter := r.rankKeyWaiter("BB", "cancelled wait", answer)
		var traced uint32
		for _, s := range trace.of("cancelled wait") {
			if strings.Contains(s.SQL, "pg_advisory_xact_lock($1::bigint)") {
				traced = s.PID
			}
		}
		if traced != waiter {
			t.Fatalf("the traced separate wait ran on backend %d, the waiter is %d", traced, waiter)
		}
		cancel()
		testwait.Receive(t, "the cancelled move to return", answer)
		testwait.Eventually(t, "the cancelled wait's backend to hold and wait for no lock", func() bool {
			var locks int
			err := r.db.Pool.QueryRow(context.Background(), `select count(*) from pg_locks where pid = $1 and locktype = 'advisory'`, waiter).Scan(&locks)
			return err == nil && locks == 0
		})
		if now := r.written(); now != untouched {
			t.Fatal("the cancelled move changed issues or events")
		}
	})
}

// (o) In a private project, a writer whose credential lists no project, which the access rule
// therefore does not let see that project, moves an issue directly after another of it; it is
// refused naming the issue itself as before; and an issue of another private project answers as
// a key that does not exist.
func testCrossRankOwnPrivateProject(t *testing.T) {
	const sealed, unlisted = "SEALED", "a-token-naming-no-project"
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	answer := liveNamedToken(rig.caller.jkt)
	answer.Projects = nil
	rig.broker.Says(unlisted, answer)
	createTestProject(t, rig.handler, sealed)
	first := rig.issue(t, privateTestProject, "Own neighbour", nil)
	moved := rig.issue(t, privateTestProject, "Own move", nil)
	rig.issue(t, privateTestProject, "Own later issue", nil)
	hidden := rig.issue(t, sealed, "Another private project's issue", nil)
	rig.makePrivate(t)
	seedExec(t, rig.database, "make another project private", `update projects set owner = $2, visibility = 'private' where key = $1`, sealed, brokerTestPerson)
	r := &crossRankRig{t: t, h: rig.handler, db: rig.database}
	for _, version := range []string{"v1", "v2"} {
		seedExec(t, r.db, "the move from the end", `update issues set rank = 'y' where key = $1`, moved)
		before := r.snapshot()
		if response := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(first, "")); response.Code != http.StatusOK {
			t.Fatalf("%s: move after an issue of its own private project: %d %s", version, response.Code, response.Body)
		}
		r.between(moved, first, "", true)
		r.keepsOthers(before, moved)
		self := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(moved, ""))
		if code, text := refusalOf(t, self); self.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor must name another issue" {
			t.Fatalf("%s: naming itself: %d %s", version, self.Code, self.Body)
		}
		unseen := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(hidden, ""))
		missing := rig.send(t, unlisted, http.MethodPatch, "/api/"+version+"/issues/"+moved, crossRankPlace(missingIssue, ""))
		if code, text := refusalOf(t, missing); missing.Code != http.StatusBadRequest || code != "RANK_INPUT" || text != "rank neighbor does not exist" || unseen.Body.String() != missing.Body.String() {
			t.Fatalf("%s: another private project's issue %d %s, a missing key %d %s", version, unseen.Code, unseen.Body, missing.Code, missing.Body)
		}
	}
}

// An equal move rewriting an issue of project Q and an ordinary move inside Q, at once, with
// the ordinary move holding Q's rank lock while it waits for an owner the equal move holds:
// both finish, with no deadlock, and both placements hold.
func testCrossRankEqualVersusOrdinary(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "same-project move" && strings.Contains(s.SQL, "pg_advisory_xact_lock(hashtext('issue-rank:'")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, q1 := r.issue("AA", "M", 1), r.issue("QQ", "M", 2)
	q2, q3 := r.issue("QQ", "R", 3), r.issue("QQ", "W", 4)
	moved := r.issue("PP", "z", 5)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	ordinary := r.send(ctx, "same-project move", http.MethodPatch, "/api/v1/issues/"+q3, crossRankPlace(q1, q2))
	testwait.Receive(t, "the same-project move to take Q's rank lock", trace.arrived)
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, q1))
	r.rankKeyWaiter("QQ", "equal move", equal)
	trace.Release()
	requireCrossRank(t, "same-project move", ordinary, http.StatusOK)
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	r.between(moved, a, q1, true)
	r.between(q3, q1, q2, false)
}

// A move that names one neighbour lands next to the issue on that neighbour's other side, which
// it did not name. An equal move held after it wrote its run, which ends with that issue, holds
// the issue's owner lock: the one-neighbour move waits for it, plans again once the equal move
// commits, and lands directly before its neighbour. A move that did not lock that issue would read
// its old rank, answer while the equal move is held, and tie with the run's new ranks in front of
// the rest of the run.
func testCrossRankLoneNeighbourVersusEqualRun(t *testing.T) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "equal move" && strings.Contains(s.SQL, "as w(key, rank)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	c, d := r.issue("CC", "M", 3), r.issue("DD", "N", 5)
	equalMoved, loneMoved := r.issue("PP", "z", 6), r.issue("RR", "y", 7)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	equal := r.send(ctx, "equal move", http.MethodPatch, "/api/v1/issues/"+equalMoved, crossRankPlace(a, b))
	testwait.Receive(t, "the equal move to write its run", trace.arrived)
	holder := trace.txBackend("equal move")
	lone := r.send(ctx, "lone move", http.MethodPatch, "/api/v1/issues/"+loneMoved, crossRankPlace("", d))
	testwait.Until(t, "the move before "+d+" to wait for the equal move", func() (uint32, bool) {
		select {
		case early := <-lone:
			t.Fatalf("the move before %s answered %d %s while the equal move held %s, the issue on its neighbour's other side", d, early.Code, early.Body, c)
		default:
		}
		pid := trace.txBackend("lone move")
		var blocked bool
		if err := r.db.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, holder, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0 && blocked
	})
	trace.Release()
	requireCrossRank(t, "equal move", equal, http.StatusOK)
	requireCrossRank(t, "lone move", lone, http.StatusOK)
	r.between(equalMoved, a, b, true)
	r.between(loneMoved, c, d, true)
}

// An equal move that also changes the issue's parent or priority takes its project's dependency
// lock first, as every dependency write does, before any owner lock. A create in the moved issue's
// project under the moved issue, held right after it took that project's dependency lock, then
// needs its parent's owner lock, the moved issue's: a move that held that owner lock while it waited
// for the dependency lock would close a cycle, which Postgres ends as a deadlock (SQLSTATE 40P01).
// Here the move waits for the dependency lock holding nothing, both writes finish, and both hold.
func testCrossRankEqualVersusDependencyWrite(t *testing.T, field string) {
	trace := newCrossRankTrace(func(s crossRankStatement) bool {
		return s.Request == "create under a parent" && strings.Contains(s.SQL, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
	})
	defer trace.Release()
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	moved := r.issue("PP", "z", 4)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	create := r.send(ctx, "create under a parent", http.MethodPost, "/api/v1/issues", map[string]any{"project": "PP", "title": "Child of the moved issue", "parent": moved, "force": true})
	testwait.Receive(t, "the create to take PP's dependency lock", trace.arrived)
	body := crossRankPlace(a, b)
	if field == "parent" {
		body["parent"] = a
	} else {
		body["priority"] = 2
	}
	move := r.send(ctx, "combined move", http.MethodPatch, "/api/v1/issues/"+moved, body)
	testwait.Eventually(t, "the combined move to wait for PP's dependency lock", func() bool {
		select {
		case early := <-move:
			t.Fatalf("the combined move answered %d %s before it waited for PP's dependency lock", early.Code, early.Body)
		default:
		}
		pid := r.trace.txBackend("combined move")
		var waiting bool
		if err := r.db.Pool.QueryRow(context.Background(), `select exists (select from pg_locks where not granted and pid = $1
			and locktype = 'advisory' and objsubid = 2
			and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('dispatch-issue-dependencies')::oid and objid = hashtext('PP')::oid)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return pid != 0 && waiting
	})
	trace.Release()
	child := createdIssue(t, "create under a parent", requireCrossRank(t, "create under a parent", create, http.StatusCreated))
	response := requireCrossRank(t, "combined move", move, http.StatusOK)
	r.between(moved, a, b, true)
	if child.Parent == nil || *child.Parent != moved {
		t.Fatalf("the create's parent: %v, want %s", child.Parent, moved)
	}
	issue := decodeBody[model.Issue](t, response)
	if field == "parent" && (issue.Parent == nil || *issue.Parent != a) {
		t.Fatalf("the combined move's parent: %v, want %s", issue.Parent, a)
	}
	if field == "priority" && (issue.Priority == nil || *issue.Priority != 2) {
		t.Fatalf("the combined move's priority: %v, want 2", issue.Priority)
	}
}

// The lock census of a move between equal neighbours that also changes the issue's priority: it
// takes the dependency lock of its project, then every owner lock in one statement, then tries the
// board rank keys, then writes the run's ranks and the issue's, and commits; the priority_members
// lock that a rank update takes comes from the deferred trigger issues_priority_members_rank, so
// at the commit, after every other lock (migration 20261206095643).
func testCrossRankEqualMoveLockOrder(t *testing.T) {
	trace := newCrossRankTrace(nil)
	r := newCrossRankRig(t, trace)
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	moved := r.issue("PP", "z", 3)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	body := crossRankPlace(a, b)
	body["priority"] = 2
	requireCrossRank(t, "census move", r.send(ctx, "census move", http.MethodPatch, "/api/v1/issues/"+moved, body), http.StatusOK)
	first := func(matches func(string) bool) int {
		for at, statement := range trace.of("census move") {
			if matches(statement.SQL) {
				return at
			}
		}
		return -1
	}
	steps := []struct {
		name    string
		matches func(string) bool
	}{
		{"the dependency lock", func(sql string) bool {
			return strings.Contains(sql, "hashtext('dispatch-issue-dependencies'), hashtext($1)")
		}},
		{"the owner locks", func(sql string) bool { return sql == store.OwnerLockStatement }},
		{"the board rank key tries", func(sql string) bool { return strings.Contains(sql, "pg_try_advisory_xact_lock") }},
		{"the run's rank write", func(sql string) bool { return strings.Contains(sql, "update issues set rank = w.rank") }},
		{"the commit", func(sql string) bool { return strings.EqualFold(strings.TrimSpace(sql), "commit") }},
	}
	previous := -1
	for _, step := range steps {
		at := first(step.matches)
		if at < 0 || at <= previous {
			var sent []string
			for _, statement := range trace.of("census move") {
				sent = append(sent, strings.Join(strings.Fields(statement.SQL), " "))
			}
			t.Fatalf("%s is statement %d, want after statement %d; the move sent:\n%s", step.name, at, previous, strings.Join(sent, "\n"))
		}
		previous = at
	}
	var deferred bool
	if err := r.db.Pool.QueryRow(context.Background(), `select tgdeferrable and tginitdeferred from pg_trigger
		where tgname = 'issues_priority_members_rank' and tgrelid = 'issues'::regclass`).Scan(&deferred); err != nil || !deferred {
		t.Fatalf("issues_priority_members_rank is deferred %t (%v), want it deferred to the commit", deferred, err)
	}
}
