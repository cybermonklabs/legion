package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The answer, the resolution and the decline of a block ask on a project's document settle the
// ask's copies under the project's copy lock (docs.SettleCopiesOf), which the close holds before
// its transaction begins, after the ask's owner (beginAskClosing). Each test below closes an ask
// opened by settlement from a block of a project document, through a handler on a store of one
// connection of its own, so the backend the test watches is the request's.

// askClosings are the routes that close a block ask and settle its copies (closeAsk), each with
// the state it leaves the ask in.
var askClosings = []struct {
	name  string
	path  string
	body  map[string]any
	state string
}{
	{"answer", "/answer", map[string]any{"selected": []string{"EU"}}, "answered"},
	{"resolve", "/resolve", map[string]any{"kind": "resolved", "reason": "Settled in the runbook."}, "resolved"},
	{"decline", "/decline", map[string]any{"note": "Not mine to answer."}, "resolved"},
}

// projectBlockAsk is an open ask that settlement opened for a block of a project document, on a
// server of its own, with the copy lock its close takes and a handler, call, on a store of one
// connection of its own (oneConnectionStore), whose pool is callPool and whose backend is pid.
type projectBlockAsk struct {
	database *store.Store
	ask      string
	key      store.AdvisoryKey
	call     http.Handler
	callPool *store.Pool
	pid      uint32
}

// readyProjectBlockAsk files the project COPYLK and a document of it holding the ask block region,
// and waits for settlement to open the block's ask and leave the document owing nothing, so no
// settlement of it runs beside the close.
func readyProjectBlockAsk(t *testing.T) projectBlockAsk {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	const project = "COPYLK"
	if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": "Copy lock",
	}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create the project: status=%d body=%s", created.Code, created.Body.String())
	}
	document := createProjectDocument(t, handler, project, "Questions",
		"Context\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n\n- EU: Frankfurt.\n- US: Virginia.\n:::\n")
	ask := testwait.Until(t, "settlement to open the project document's region ask and owe nothing", func() (string, bool) {
		var id *string
		var owed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select (select id::text from asks where block_artifact_id = $1 and block_id = 'region' and state = 'open'),
				exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, document.ID).Scan(&id, &owed); err != nil {
			t.Fatalf("read the region ask: %v", err)
		}
		if id == nil || owed {
			return "", false
		}
		return *id, true
	})
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store = callStore
	mux := http.NewServeMux()
	testcleanup.Add(t, Register(mux, t.Context(), callDeps).Wait)
	return projectBlockAsk{
		database: database, ask: ask, key: docs.ProjectCopiesKey(project),
		call: mux, callPool: callStore.Pool, pid: pid,
	}
}

// state is the ask's state as its row holds it.
func (f projectBlockAsk) state(t *testing.T) string {
	t.Helper()
	var state string
	if err := f.database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, f.ask).Scan(&state); err != nil {
		t.Fatalf("read the ask's state: %v", err)
	}
	return state
}

// TestClosingAProjectBlockAskWaitsForItsCopyLockOutsideItsTransaction holds the project's copy
// lock in another session for storetest.HeldWaitSpan once the close's backend queues behind it.
// The close waits on the hold's statement with no transaction of its own older than
// storetest.HeldWaitTransactionBound, and once the lock is given back answers 200 and closes the
// ask.
func TestClosingAProjectBlockAskWaitsForItsCopyLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: every row checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over
	// a hold longer than 5 s.
	for _, closing := range askClosings {
		t.Run(closing.name, func(t *testing.T) {
			fixture := readyProjectBlockAsk(t)
			answer, samples := storetest.HoldPastTries(t, fixture.database, fixture.pid, storetest.HeldKey(fixture.key).Writing("asks"), func() *httptest.ResponseRecorder {
				return dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
			})
			samples.RequireOutside(t, fixture.key.Session)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s the ask once the copy lock was given back: status=%d body=%s", closing.name, answer.Code, answer.Body.String())
			}
			if state := fixture.state(t); state != closing.state {
				t.Fatalf("the ask is %s after its %s, want %s", state, closing.name, closing.state)
			}
		})
	}
}

// TestClosingAProjectBlockAskWritesInATransactionOfItsOwn holds the project's copy lock until a
// sample of pg_locks sees the close wait for it, and holds back its write of the ask's row until a
// sample sees it ask for asks (storetest.ContendedWrite). The close answers 200, and no
// virtualtransaction of its waiting lock request is one its write ran in.
func TestClosingAProjectBlockAskWritesInATransactionOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, closing := range askClosings {
		t.Run(closing.name, func(t *testing.T) {
			t.Parallel()
			fixture := readyProjectBlockAsk(t)
			answer, transactions := storetest.ContendedWrite(t, fixture.database, storetest.HeldKey(fixture.key).Writing("asks"), func() *httptest.ResponseRecorder {
				return dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
			})
			transactions.RequireSeparate(t)
			if transactions.PID != fixture.pid {
				t.Errorf("the samples watched backend %d, want the close's own %d", transactions.PID, fixture.pid)
			}
			if answer.Code != http.StatusOK {
				t.Fatalf("%s the ask under contention: status=%d body=%s", closing.name, answer.Code, answer.Body.String())
			}
			if state := fixture.state(t); state != closing.state {
				t.Fatalf("the ask is %s after its %s, want %s", state, closing.name, closing.state)
			}
		})
	}
}

// TestAClosingWhoseRequestEndsWhileItsCopyLockIsHeldLeavesNoLock ends an answer's request while
// it waits on the hold's statement behind another session's hold of the project's copy lock. The
// request writes nothing; no backend but the holder holds or waits for a copy lock, and the
// request's pool has its connection back. Once the holder lets go the same answer answers 200.
func TestAClosingWhoseRequestEndsWhileItsCopyLockIsHeldLeavesNoLock(t *testing.T) {
	t.Parallel()
	fixture := readyProjectBlockAsk(t)
	ctx := context.Background()
	holder, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, fixture.key.Xact, fixture.key.Args...); err != nil {
		t.Fatalf("hold %s: %v", fixture.key.What, err)
	}
	holderPID := holder.Conn().PgConn().PID()
	waiting, cancel := context.WithCancel(ctx)
	defer cancel()
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+fixture.ask+"/answer", askClosings[0].body, "alice").WithContext(waiting)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		fixture.call.ServeHTTP(recorder, request)
		answered <- recorder
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, fixture.pid, answered); early {
		t.Fatalf("the answer answered status=%d body=%s before it queued behind the copy lock", answer.Code, answer.Body.String())
	}
	var statement string
	if err := fixture.database.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`, fixture.pid).Scan(&statement); err != nil {
		t.Fatalf("read the waiting answer's statement: %v", err)
	}
	if statement != fixture.key.Session {
		t.Fatalf("the waiting answer runs %q, want the copy lock's hold %q", statement, fixture.key.Session)
	}
	cancel()
	if answer := testwait.Receive(t, "the answer whose request ended to answer", answered); answer.Code == http.StatusOK {
		t.Fatalf("the answer whose request ended while it waited answered 200: %s", answer.Body.String())
	}
	testwait.Until(t, fmt.Sprintf("no copy lock request but holder %d's, and the request's pool with no connection out", holderPID), func() (string, bool) {
		requests, conns := copyLockRequests(t, fixture.database, holderPID), fixture.callPool.Stat().AcquiredConns()
		return fmt.Sprintf("%d copy lock requests, %d acquired connections", requests, conns), requests == 0 && conns == 0
	})
	if state := fixture.state(t); state != "open" {
		t.Fatalf("the ask is %s after an answer whose request ended before it held the copy lock, want open", state)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the copy lock: %v", err)
	}
	if answer := dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+"/answer", askClosings[0].body, "alice"); answer.Code != http.StatusOK {
		t.Fatalf("answer the ask once the holder let go: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if state := fixture.state(t); state != "answered" {
		t.Fatalf("the ask is %s after its answer, want answered", state)
	}
}

// copyLockRequests counts the copy lock requests of database, granted or waiting, of every backend
// but holder and the reading one: the two-key advisory locks whose first key is the copy locks'
// namespace (docs.ProjectCopiesKey).
func copyLockRequests(t *testing.T, database *store.Store, holder uint32) int {
	t.Helper()
	namespace, ok := docs.ProjectCopiesKey("").Args[0].(int32)
	if !ok {
		t.Fatal("the copy lock's first argument is no int32 namespace")
	}
	var requests int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks
		where locktype = 'advisory' and objsubid = 2 and classid::bigint = $1
		  and pid <> $2 and pid <> pg_backend_pid()
		  and database = (select oid from pg_database where datname = current_database())`,
		int64(namespace), int64(holder)).Scan(&requests); err != nil {
		t.Fatalf("read the database's copy lock requests: %v", err)
	}
	return requests
}
