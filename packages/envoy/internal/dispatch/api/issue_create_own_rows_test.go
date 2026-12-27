package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ownRowsProject = "OWNROWS"

type ownRowsRig struct {
	database *store.Store
	deps     Deps
	sent     *storetest.SentStatements
	seeded   *seedMoments
	last     *lastContext
	handler  http.Handler
	pid      uint32
}

type seedMoments struct {
	docs.API
	sent *storetest.SentStatements
	at   []int
}

type lastContext struct {
	mu  sync.Mutex
	ctx context.Context
}

func (l *lastContext) note(ctx context.Context) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ctx = ctx
	return ctx
}

func (l *lastContext) read() context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ctx
}

func (l *lastContext) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return l.note(ctx)
}
func (l *lastContext) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (l *lastContext) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return l.note(ctx)
}
func (l *lastContext) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (l *lastContext) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (d *seedMoments) SeedText(ctx context.Context, artifactID, markdown string, actor model.Actor) (docs.Stored, error) {
	stored, err := d.API.SeedText(ctx, artifactID, markdown, actor)
	d.at = append(d.at, len(d.sent.Statements()))
	return stored, err
}

func (d *seedMoments) IndexDocumentReferences(ctx context.Context, artifactID string, version int, markdown string) (model.ReferenceChanges, graphstore.Uncaused, error) {
	changes, blocks, err := d.API.IndexDocumentReferences(ctx, artifactID, version, markdown)
	d.at = append(d.at, len(d.sent.Statements()))
	return changes, blocks, err
}

func newOwnRowsRig(t *testing.T) *ownRowsRig {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": ownRowsProject, "name": "Own rows"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", ownRowsProject, created.Code, created.Body.String())
	}
	return ownRowsRigOn(t, database, deps)
}

func ownRowsRigOn(t *testing.T, database *store.Store, deps Deps) *ownRowsRig {
	t.Helper()
	rig := &ownRowsRig{database: database, sent: new(storetest.SentStatements), last: new(lastContext)}
	recorded := storetest.SentStore(t, database, rig.sent, storetest.SentStoreWithMaxConns(1))
	rig.seeded = &seedMoments{API: deps.Docs, sent: rig.sent}
	deps.Docs = rig.seeded
	rig.deps = deps
	config := recorded.Pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, rig.last)
	rig.handler, rig.pid = oneConnectionHandlerOn(t, deps, config)
	return rig
}

func (r *ownRowsRig) send(request *http.Request) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func (r *ownRowsRig) createIssue(t *testing.T, title string) *http.Request {
	t.Helper()
	return newDispatchRequest(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": ownRowsProject, "title": title, "spec": "# Spec\n\nIts own text.", "force": true,
	}, "alice")
}

func (r *ownRowsRig) transaction(t *testing.T, from int, is func(storetest.SentStatement) bool) (statements []storetest.SentStatement, places []int) {
	t.Helper()
	all := r.sent.Statements()
	open := map[int][]int{}
	for index := from; index < len(all); index++ {
		connection, sql := all[index].Connection, strings.ToLower(strings.TrimSpace(all[index].SQL))
		if strings.HasPrefix(sql, "begin") {
			open[connection] = nil
		}
		open[connection] = append(open[connection], index)
		if !strings.HasPrefix(sql, "commit") {
			continue
		}
		statements = statements[:0]
		for _, place := range open[connection] {
			statements = append(statements, all[place])
		}
		if slices.ContainsFunc(statements, is) {
			return statements, open[connection]
		}
		delete(open, connection)
	}
	t.Fatalf("no committed transaction among %d statements holds the one looked for", len(all)-from)
	return nil, nil
}

func sentFor(statement storetest.SentStatement, value string) bool {
	for index := range 24 {
		if text, ok := statement.Text(index); ok && text == value {
			return true
		}
		if values, ok := statement.Strings(index); ok && slices.Contains(values, value) {
			return true
		}
	}
	return false
}

func takesAdvisoryLock(statement storetest.SentStatement) bool {
	sql := strings.ToLower(statement.SQL)
	return strings.Contains(sql, "pg_advisory") || strings.Contains(sql, "pg_try_advisory") || strings.Contains(sql, "owner_lock(")
}

func locksOf(statements []storetest.SentStatement, value string) []int {
	var at []int
	for index, statement := range statements {
		if takesAdvisoryLock(statement) && sentFor(statement, value) {
			at = append(at, index)
		}
	}
	return at
}

func isNumberUpdate(statement storetest.SentStatement) bool {
	return strings.Contains(statement.SQL, "set next_number = next_number + 1")
}

func shown(statements []storetest.SentStatement, at []int) []string {
	if at == nil {
		for index := range statements {
			at = append(at, index)
		}
	}
	texts := make([]string, len(at))
	for index, place := range at {
		texts[index] = strings.Join(strings.Fields(statements[place].SQL), " ")
	}
	return texts
}

func (r *ownRowsRig) specOf(t *testing.T, issue string) string {
	t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue).Scan(&id); err != nil {
		t.Fatalf("read the spec of %s: %v", issue, err)
	}
	return id
}

func requireEventsOnce(t *testing.T, database *store.Store, issue string, want ...string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `select type, xmin::text from events where issue_key = $1 order by id`, issue)
	if err != nil {
		t.Fatal(err)
	}
	var types, writers []string
	var eventType, writer string
	if _, err := pgx.ForEachRow(rows, []any{&eventType, &writer}, func() error {
		types = append(types, eventType)
		if !slices.Contains(writers, writer) {
			writers = append(writers, writer)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the events of %s: %v", issue, err)
	}
	if !slices.Equal(types, want) {
		t.Errorf("the events of %s are %v, want %v, each once", issue, types, want)
	}
	if len(writers) != 1 {
		t.Errorf("the events of %s come from %d transactions, want one", issue, len(writers))
	}
}

// A create takes no lock on the issue that it numbers or on that issue's spec, so it answers while
// another transaction holds the owner lock of the next issue key. The spec's id is random, so no
// other transaction can wait for its room: only the statements show that the create does not lock it.
func TestACreateTakesNoLockOnWhatItCreates(t *testing.T) {
	t.Parallel()
	rig := newOwnRowsRig(t)
	const next = ownRowsProject + "-1"
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: next + "'s owner lock"}, store.IssueOwner(next))
	from := len(rig.sent.Statements())
	answer := requireAnsweredWhileHeld(t, hold, rig.pid, rig.send(rig.createIssue(t, "No lock on itself")), "a create of "+next)
	hold.Release()
	if answer.Code != http.StatusCreated {
		t.Fatalf("the create answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	if created := decodeBody[model.Issue](t, answer); created.Key != next {
		t.Fatalf("the create numbered %s, want %s", created.Key, next)
	}
	requireEventsOnce(t, rig.database, next, "issue.created")
	statements, _ := rig.transaction(t, from, isNumberUpdate)
	if at := locksOf(statements, store.IssueOwner(next).LockKey()); len(at) != 0 {
		t.Errorf("the create took the owner lock of the issue it created: %q", shown(statements, at))
	}
	if at := locksOf(statements, rig.specOf(t, next)); len(at) != 0 {
		t.Errorf("the create took the room lock of the spec it created: %q", shown(statements, at))
	}
	if at := locksOf(statements, store.ProjectOwner(ownRowsProject).LockKey()); len(at) == 0 {
		t.Error("the record shows no take of the project's owner lock, so it would not show the others either")
	}
}

// An outage's create appends two events on its new issue in one transaction, and waits for neither.
func TestAnOutagesCreateTakesNoLockOnItsIssue(t *testing.T) {
	t.Parallel()
	outage := newOutageRig(t)
	rig := ownRowsRigOn(t, outage.database, outage.deps)
	next := brokerTestProject + "-1"
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: next + "'s owner lock"}, store.IssueOwner(next))
	request := outage.caller.presenting(t, http.MethodPost, outage.path, "daemon", outageJoin(1, 11, "A/x", "launch refused: no pod"))
	request.Header.Set(contracts.IdempotencyKeyHeader, "own-rows-outage")
	from := len(rig.sent.Statements())
	answer := requireAnsweredWhileHeld(t, hold, rig.pid, rig.send(request), "the join that opens "+next)
	hold.Release()
	if answer.Code != http.StatusOK || decodeBody[legionOutageRecord](t, answer).Issue != next {
		t.Fatalf("the join answered %d %s, want 200 and %s", answer.Code, answer.Body.String(), next)
	}
	requireEventsOnce(t, rig.database, next, "issue.created", "comment.created")
	statements, _ := rig.transaction(t, from, isNumberUpdate)
	if at := locksOf(statements, store.IssueOwner(next).LockKey()); len(at) != 0 {
		t.Errorf("the join took the owner lock of the issue it created: %q", shown(statements, at))
	}
}

// A create takes the project's rank lock directly before the update of the project's next number,
// after all its work on the new spec, so it waits for the lock with no transaction id and keeps no
// other create waiting behind a parse or a render.
func TestACreateTakesTheRankLockDirectlyBeforeItsNumber(t *testing.T) {
	t.Parallel()
	rig := newOwnRowsRig(t)
	hold := &lockstep.Hold{Name: ownRowsProject + "'s rank lock"}
	lockstep.Begin(t, rig.database, hold)
	if err := boardrank.Lock(t.Context(), hold.Tx, ownRowsProject); err != nil {
		t.Fatal(err)
	}
	from := len(rig.sent.Statements())
	answered := rig.send(rig.createIssue(t, "Ranked last"))
	requireQueuedBehind(t, hold, rig.pid, answered, "a create")
	holds, err := storetest.HoldsTransactionID(t.Context(), rig.database, rig.pid)
	if err != nil {
		t.Fatal(err)
	}
	if holds {
		t.Error("the create holds a transaction id while it waits for the rank lock")
	}
	hold.Release()
	answer := <-answered
	if answer.Code != http.StatusCreated {
		t.Fatalf("the create answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	key := decodeBody[model.Issue](t, answer).Key
	statements, places := rig.transaction(t, from, isNumberUpdate)
	number := slices.IndexFunc(statements, isNumberUpdate)
	ranks := slices.DeleteFunc(locksOf(statements, ownRowsProject), func(at int) bool {
		return !strings.Contains(statements[at].SQL, "issue-rank:")
	})
	if len(ranks) != 1 {
		t.Fatalf("the create took the rank lock %d times, want once: %q", len(ranks), shown(statements, ranks))
	}
	rank := ranks[0]
	if rank > number {
		t.Fatalf("the create took the rank lock %d statements after the update of the number", rank-number)
	}
	for _, between := range statements[rank+1 : number] {
		if !strings.Contains(strings.ToLower(between.SQL), "statement_timeout") {
			t.Errorf("a statement stands between the rank lock and the number's update: %s", between.SQL)
		}
	}
	spec := rig.specOf(t, key)
	for _, after := range statements[rank:] {
		sql := strings.ToLower(strings.TrimSpace(after.SQL))
		if sentFor(after, spec) && (takesAdvisoryLock(after) || strings.HasPrefix(sql, "select") && strings.Contains(sql, "from doc_")) {
			t.Errorf("the create locks or reads its spec's room after the rank lock: %s", after.SQL)
		}
	}
	if len(rig.seeded.at) == 0 {
		t.Fatal("the create seeded no document, so the test saw none of its work")
	}
	for _, at := range rig.seeded.at {
		if at > places[rank] {
			t.Errorf("work on the spec's text came back after statement %d, and the rank lock is statement %d", at, places[rank])
		}
	}
}

// A new project document takes its owner lock and then its room, as every later write of it does.
func TestANewProjectDocumentTakesItsOwnerBeforeItsRoom(t *testing.T) {
	t.Parallel()
	rig := newOwnRowsRig(t)
	from := len(rig.sent.Statements())
	answer := multipartRequest(t, rig.handler, "/api/v1/projects/"+ownRowsProject+"/artifacts", map[string]string{"name": "notes.md"}, "notes.md", "text/markdown", []byte("# Notes\n\nOf the project."), "alice")
	if answer.Code != http.StatusCreated && answer.Code != http.StatusOK {
		t.Fatalf("the upload answered %d %s", answer.Code, answer.Body.String())
	}
	var id string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where project_key = $1 and issue_key is null and name = 'notes.md'`, ownRowsProject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	statements, _ := rig.transaction(t, from, func(statement storetest.SentStatement) bool {
		return strings.Contains(statement.SQL, "insert into artifacts") && sentFor(statement, id)
	})
	owner, room := locksOf(statements, store.ArtifactOwner(id).LockKey()), locksOf(statements, id)
	if len(owner) == 0 || len(room) == 0 {
		t.Fatalf("the upload took its document's owner lock %d times and its room %d times, want each: %q", len(owner), len(room), shown(statements, nil))
	}
	if owner[0] > room[0] {
		t.Errorf("the upload took its document's room at statement %d, before its owner lock at statement %d", room[0], owner[0])
	}
}

// What a create made is unlocked in the create's transaction alone. After the commit, another
// transaction waits for the new issue's owner lock before it appends an event to the issue, on the
// context of the last statement that the create's handler sends, after its commit.
func TestALaterTransactionOnACreatesContextLocksItsIssue(t *testing.T) {
	t.Parallel()
	rig := newOwnRowsRig(t)
	answer := <-rig.send(rig.createIssue(t, "Locked by the next one"))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the create answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	key := decodeBody[model.Issue](t, answer).Key
	_, places := rig.transaction(t, 0, func(statement storetest.SentStatement) bool {
		return strings.Contains(strings.ToLower(statement.SQL), "insert into issues")
	})
	if places[len(places)-1] == len(rig.sent.Statements())-1 {
		t.Fatal("the create's handler sent nothing after its commit, so this holds no context that it goes on with")
	}
	later := context.WithoutCancel(rig.last.read())
	hold := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{Name: key + "'s owner lock"}, store.IssueOwner(key))
	tx, err := rig.database.Pool.Begin(later)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	var backend uint32
	if err := tx.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&backend); err != nil {
		t.Fatal(err)
	}
	appended := make(chan error, 1)
	go func() {
		_, err := rig.deps.Events.Append(later, tx, issueOwner(key).event("issue.updated", model.Actor{Kind: "user", ID: "alice"}, map[string]any{}))
		appended <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, hold.Tx, backend, appended); early {
		t.Fatalf("an event appended after the create, on its context, did not wait for %s: %v", hold.Name, err)
	}
	hold.Release()
	if err := <-appended; err != nil {
		t.Fatalf("append the later event: %v", err)
	}
}

type deadlockTrace struct{ seen atomic.Int32 }

func (d *deadlockTrace) note(err error) {
	if store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected) {
		d.seen.Add(1)
	}
}

func (d *deadlockTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (d *deadlockTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	d.note(data.Err)
}
func (d *deadlockTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}
func (d *deadlockTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	d.note(data.Err)
}
func (d *deadlockTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	d.note(data.Err)
}

// A PATCH meets an open create at a lock that both take before the PATCH reads its parent: the
// project's rank lock, or the dependency lock where the create names a parent or a blocker. The one
// that comes second waits there. A PATCH that waited finds the new issue and puts its own under it. A
// PATCH that came first reads no such parent and refuses. The create that waits for the rank lock
// holds its project's owner lock, so a PATCH that asked for that lock after the rank lock would
// close a cycle.
func TestAPatchMeetsTheCreateOfItsParentAtOneLock(t *testing.T) {
	t.Parallel()
	const first, second, moved, next = ownRowsProject + "-1", ownRowsProject + "-2", ownRowsProject + "-3", ownRowsProject + "-4"
	between := map[string]string{"after": first, "before": second}
	for _, meeting := range []struct {
		name          string
		create, patch map[string]any
		parent        bool
		holdsProject  bool
	}{
		{"a rank move alone", nil, map[string]any{"rank": between}, false, true},
		{"a rank move and the new parent", nil, map[string]any{"parent": next, "rank": between}, true, true},
		{"a create under a parent", map[string]any{"parent": first}, map[string]any{"parent": next}, true, false},
		{"a create with a blocker", map[string]any{"blocked_by": []string{first}}, map[string]any{"parent": next}, true, false},
	} {
		for _, createFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/create_first=%t", meeting.name, createFirst), func(t *testing.T) {
				t.Parallel()
				rig := newOwnRowsRig(t)
				for _, key := range []string{first, second, moved} {
					if answer := <-rig.send(rig.createIssue(t, "Seeded "+key)); answer.Code != http.StatusCreated || decodeBody[model.Issue](t, answer).Key != key {
						t.Fatalf("seed %s: %d %s", key, answer.Code, answer.Body.String())
					}
				}
				awaitSettledDocuments(t, rig.database)
				deadlocks := new(deadlockTrace)
				serve := func() (http.Handler, uint32, *storetest.StatementGate) {
					gate := storetest.NewStatementGate()
					config := rig.database.Pool.Config()
					config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, gate, deadlocks)
					handler, pid := oneConnectionHandlerOn(t, rig.deps, config)
					return handler, pid, gate
				}
				creating, creator, creates := serve()
				writing, writer, writes := serve()
				body := map[string]any{"project": ownRowsProject, "title": "The next issue", "spec": "Its own text.\n", "force": true}
				maps.Copy(body, meeting.create)
				send := func(handler http.Handler, method, path string, body map[string]any) <-chan *httptest.ResponseRecorder {
					answered := make(chan *httptest.ResponseRecorder, 1)
					request := newDispatchRequest(t, method, path, body, "alice")
					go func() {
						answer := httptest.NewRecorder()
						handler.ServeHTTP(answer, request)
						answered <- answer
					}()
					return answered
				}
				create := func() <-chan *httptest.ResponseRecorder {
					return send(creating, http.MethodPost, "/api/v1/issues", body)
				}
				patch := func() <-chan *httptest.ResponseRecorder {
					return send(writing, http.MethodPatch, "/api/v1/issues/"+moved, meeting.patch)
				}
				stopAt := func(gate *storetest.StatementGate, statement string) (reached chan struct{}, release func()) {
					reached, resume := make(chan struct{}), make(chan struct{})
					release = sync.OnceFunc(func() { close(resume) })
					testcleanup.Add(t, release)
					gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.Contains(data.SQL, statement) },
						func(ctx context.Context, _ *pgx.Conn) {
							close(reached)
							select {
							case <-resume:
							case <-ctx.Done():
							}
						})
					return reached, release
				}
				var created, patched <-chan *httptest.ResponseRecorder
				wantPatch := http.StatusOK
				if createFirst {
					reached, release := stopAt(creates, "set next_number = next_number + 1")
					created = create()
					requireReached(t, "the create, with its last lock", reached, created)
					patched = patch()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, rig.database, creator, writer, patched); early {
						t.Fatalf("the PATCH answered %d %s beside the open create, want it to wait", answer.Code, answer.Body.String())
					}
					release()
				} else {
					reached, release := stopAt(writes, "select exists (select 1 from issues where key = $1), $2 = ''")
					patched = patch()
					requireReached(t, "the PATCH, before it reads its parent", reached, patched)
					created = create()
					if answer, early := storetest.WaitForQueuedBehindBackend(t, rig.database, writer, creator, created); early {
						t.Fatalf("the create answered %d %s beside the open PATCH, want it to wait", answer.Code, answer.Body.String())
					}
					if holds := holdsProjectOwner(t, rig.database, creator); holds != meeting.holdsProject {
						t.Errorf("the create that waits holds its project's owner lock: %t, want %t", holds, meeting.holdsProject)
					}
					release()
					if meeting.parent {
						wantPatch = http.StatusBadRequest
					}
				}
				if answer := testwait.Receive(t, "the create", created); answer.Code != http.StatusCreated || decodeBody[model.Issue](t, answer).Key != next {
					t.Errorf("the create answered %d %s, want 201 for %s", answer.Code, answer.Body.String(), next)
				}
				answer := testwait.Receive(t, "the PATCH", patched)
				if answer.Code != wantPatch {
					t.Fatalf("the PATCH answered %d %s, want %d", answer.Code, answer.Body.String(), wantPatch)
				}
				if got := decodeBody[refusalAnswer](t, answer).Code; wantPatch == http.StatusBadRequest && got != "PARENT_INPUT" {
					t.Errorf("the PATCH refused with %s, want PARENT_INPUT", got)
				}
				var parent *string
				if err := rig.database.Pool.QueryRow(t.Context(), `select parent_key from issues where key = $1`, moved).Scan(&parent); err != nil {
					t.Fatal(err)
				}
				if under := parent != nil && *parent == next; under != (meeting.parent && createFirst) {
					t.Errorf("%s is under the new issue: %t, want %t", moved, under, meeting.parent && createFirst)
				}
				if seen := deadlocks.seen.Load(); seen != 0 {
					t.Errorf("Postgres ended %d statements with 40P01, want none", seen)
				}
			})
		}
	}
}

func requireReached(t *testing.T, what string, reached <-chan struct{}, answered <-chan *httptest.ResponseRecorder) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		select {
		case <-reached:
			return "", true
		case answer := <-answered:
			t.Fatalf("%s: the request answered %d %s first", what, answer.Code, answer.Body.String())
		default:
		}
		return "not yet", false
	})
}

func holdsProjectOwner(t *testing.T, database *store.Store, pid uint32) bool {
	t.Helper()
	var holds bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from pg_locks
		where pid = $1 and locktype = 'advisory' and granted and objsubid = 2
		  and classid = ($2::bigint & 4294967295)::oid and objid = (hashtext($3)::bigint & 4294967295)::oid)`,
		pid, store.OwnerLockNamespace, store.ProjectOwner(ownRowsProject).LockKey()).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	return holds
}
