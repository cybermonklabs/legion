package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

const ownRowsProject = "OWNROWS"

// ownRowsRig serves requests on one connection whose statements it records.
type ownRowsRig struct {
	database *store.Store
	deps     Deps
	sent     *storetest.SentStatements
	seeded   *seedMoments
	handler  http.Handler
	pid      uint32
}

// seedMoments is a document service that notes how many statements its transaction had sent each time
// the work on a new document's text came back, and the context that the write went on with.
type seedMoments struct {
	docs.API
	sent   *storetest.SentStatements
	at     []int
	joined context.Context
}

func (d *seedMoments) Join(ctx context.Context, tx pgx.Tx) (context.Context, *docs.Ledger) {
	joined, ledger := d.API.Join(ctx, tx)
	d.joined = joined
	return joined, ledger
}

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
	rig := &ownRowsRig{database: database, sent: new(storetest.SentStatements)}
	recorded := storetest.SentStore(t, database, rig.sent, storetest.SentStoreWithMaxConns(1))
	rig.seeded = &seedMoments{API: deps.Docs, sent: rig.sent}
	deps.Docs = rig.seeded
	rig.deps = deps
	rig.handler, rig.pid = oneConnectionHandlerOn(t, deps, recorded.Pool.Config())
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

// transaction answers the statements of the one transaction, among those sent since from, that holds
// a statement of which is true, and where each of them stands among all that were sent.
func (r *ownRowsRig) transaction(t *testing.T, from int, is func(storetest.SentStatement) bool) (statements []storetest.SentStatement, first int) {
	t.Helper()
	all := r.sent.Statements()
	begin, found := -1, false
	for index := from; index < len(all); index++ {
		switch sql := strings.ToLower(strings.TrimSpace(all[index].SQL)); {
		case strings.HasPrefix(sql, "begin"):
			begin, found = index, false
		case is(all[index]):
			found = true
		case strings.HasPrefix(sql, "commit") && begin >= 0 && found:
			return all[begin : index+1], begin
		}
	}
	t.Fatalf("no committed transaction among %d statements holds the one looked for", len(all)-from)
	return nil, 0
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
	statements, first := rig.transaction(t, from, isNumberUpdate)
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
		if at > first+rank {
			t.Errorf("work on the spec's text came back after statement %d, and the rank lock is statement %d", at, first+rank)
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
		t.Fatalf("the upload took its document's owner lock %d times and its room %d times, want each", len(owner), len(room))
	}
	if owner[0] > room[0] {
		t.Errorf("the upload took its document's room at statement %d, before its owner lock at statement %d", room[0], owner[0])
	}
}

// What a create made is unlocked in the create's transaction alone. After the commit, another
// transaction on the context that the create went on with, which carries all that the request's own
// context does, waits for the new issue's owner lock before it appends an event to the issue.
func TestALaterTransactionOnACreatesContextLocksItsIssue(t *testing.T) {
	t.Parallel()
	rig := newOwnRowsRig(t)
	answer := <-rig.send(rig.createIssue(t, "Locked by the next one"))
	if answer.Code != http.StatusCreated {
		t.Fatalf("the create answered %d %s, want 201", answer.Code, answer.Body.String())
	}
	key := decodeBody[model.Issue](t, answer).Key
	later := context.WithoutCancel(rig.seeded.joined)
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
