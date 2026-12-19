package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The answer, the resolution and the decline of a block ask write the ask's state into its block
// through a live write of the block's document (docs.KeepAskBlockInStep), whose flush, writer slot
// and room the close holds before its transaction begins (beginAskClosing,
// docs.LiveWriteReservation). The tests below hold each of the three in turn and require that the
// close waits for it with no transaction open.

const closingRoomSpec = "Context\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n\n- EU: Frankfurt.\n- US: Virginia.\n:::\n"

// blockClosingRoom is an open block ask whose document's room is loaded, on a server whose document
// service has its test hooks on and settles nothing unasked, so no settlement takes the owner or
// the room beside the close. call serves on a store of one connection, whose backend is pid.
type blockClosingRoom struct {
	database  *store.Store
	documents *docs.Service
	handler   http.Handler
	call      http.Handler
	pid       uint32
	ask, doc  string
}

func readyBlockClosingRoom(t *testing.T, database *store.Store, projectDocument bool, logger *slog.Logger) blockClosingRoom {
	t.Helper()
	documents := docs.New(docs.Deps{
		Store: database, Identity: headerIdentity(database), Origins: testOrigins,
		Settle: time.Hour, TestHooks: true, Logger: logger,
	})
	shutDownAtEnd(t, documents)
	seedPeople(t, database, "alice", "bob")
	deps, err := NewDeps(DepsInput{
		Store: database, Identity: headerIdentity(database), AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs: documents, ServerURL: testServerURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, t.Context(), deps).Wait)
	var doc string
	if projectDocument {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ROOMLK", "name": "Room lock"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
		}
		doc = createProjectDocument(t, handler, "ROOMLK", "Questions", closingRoomSpec).ID
	} else {
		doc = createInteractionIssue(t, handler, "ROOMLK", "A block ask", closingRoomSpec).PrimaryArtifactID
	}
	documents.SettleNow(doc)
	ask := testwait.Until(t, "the block ask to open and its document to owe no settlement", func() (string, bool) {
		var id *string
		var owed bool
		if err := database.Pool.QueryRow(context.Background(), `
			select (select id::text from asks where block_artifact_id = $1 and block_id = 'region' and state = 'open'),
				exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, doc).Scan(&id, &owed); err != nil {
			t.Fatal(err)
		}
		if id == nil || owed {
			return "", false
		}
		return *id, true
	})
	call, _, pid := heldWaitHandler(t, deps)
	return blockClosingRoom{database: database, documents: documents, handler: handler, call: call, pid: pid, ask: ask, doc: doc}
}

func (f blockClosingRoom) requireClosed(t *testing.T, answer *httptest.ResponseRecorder, want string) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("close block ask: status=%d body=%s", answer.Code, answer.Body.String())
	}
	var state string
	if err := f.database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, f.ask).Scan(&state); err != nil || state != want {
		t.Fatalf("ask state = %q, %v; want %q", state, err, want)
	}
}

// The room of the block's document held in another session past the hold's tries: the close of
// a block ask on an issue's spec and on a project's document waits on the hold's statement, with
// no transaction older than storetest.HeldWaitTransactionBound, and closes the ask once the room
// is given back.
func TestClosingABlockAskWaitsForItsRoomOutsideItsTransaction(t *testing.T) {
	// Not parallel: checks HeldWaitTransactionBound over each 5.5 s HeldWaitSpan.
	for _, projectDocument := range []bool{false, true} {
		for _, closing := range askClosings {
			t.Run(fmt.Sprintf("project-document=%t/%s", projectDocument, closing.name), func(t *testing.T) {
				fixture := readyBlockClosingRoom(t, storetest.Open(t), projectDocument, nil)
				key := store.RoomKey(fixture.doc)
				answer, samples := storetest.HoldPastTries(t, fixture.database, fixture.pid, storetest.HeldKey(key).Writing("asks"), func() *httptest.ResponseRecorder {
					return dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
				})
				samples.RequireOutside(t, key.Session)
				fixture.requireClosed(t, answer, closing.state)
			})
		}
	}
}

// The ask's row pointed at a copy of its block in another document of its issue, as the
// restoration of an issue's decisions points one (docs' moveRows), after the close read and
// reserved the first document and while it waits for the issue's owner, and the room of the new
// document held past the hold's tries: the close's transaction finds the move under the owner's
// lock and rolls back (errAskBlockMoved), the close reads, reserves and holds the new document's
// room with no transaction older than storetest.HeldWaitTransactionBound, and writes the new
// document's block, not the first's.
func TestClosingABlockAskWhoseBlockMovedWaitsForTheNewRoomOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := readyBlockClosingRoom(t, storetest.Open(t), false, nil)
	var issueKey string
	if err := fixture.database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, fixture.doc).Scan(&issueKey); err != nil {
		t.Fatal(err)
	}
	moved := uploadIssueDocument(t, fixture.handler, issueKey, "moved-questions.md", closingRoomSpec).ID
	fixture.documents.SettleNow(moved)
	testwait.Until(t, "the copy's document to settle naming no ask of its own", func() (string, bool) {
		var rows int
		var owed bool
		if err := fixture.database.Pool.QueryRow(ctx, `
			select (select count(*) from asks where block_artifact_id = $1),
				exists (select 1 from doc_settlements_pending where artifact_id = $1)
		`, moved).Scan(&rows, &owed); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("asks=%d owed=%t", rows, owed), rows == 0 && !owed
	})
	updates := func(document string) int {
		t.Helper()
		var count int
		if err := fixture.database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, document).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	firstBefore, movedBefore := updates(fixture.doc), updates(moved)

	owner, err := fixture.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(ctx)
	if err := storetest.HeldOwner(store.IssueOwner(issueKey), store.OwnerHoldStatement).Take(ctx, owner); err != nil {
		t.Fatal(err)
	}
	closed := make(chan *httptest.ResponseRecorder, 1)
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+fixture.ask+"/resolve", map[string]any{"kind": "resolved", "reason": "Settled in the runbook."}, "alice")
	go func() {
		answer := httptest.NewRecorder()
		fixture.call.ServeHTTP(answer, request)
		closed <- answer
	}()
	if answer, early := storetest.WaitForQueuedBehind(t, owner, fixture.pid, closed); early {
		t.Fatalf("the close answered before it waited for the issue's owner: status=%d body=%s", answer.Code, answer.Body.String())
	}
	if tag, err := fixture.database.Pool.Exec(ctx, `update asks set block_id = $2, block_artifact_id = $3::uuid where id = $1::uuid`, fixture.ask, "region", moved); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("point the ask's row at the copy's block: %v", err)
	}

	key := store.RoomKey(moved)
	answer, samples := storetest.HoldPastTries(t, fixture.database, fixture.pid, storetest.HeldKey(key).Writing("asks"), func() *httptest.ResponseRecorder {
		_ = owner.Rollback(ctx)
		return <-closed
	})
	samples.RequireOutside(t, key.Session)
	fixture.requireClosed(t, answer, "resolved")
	if first, now := updates(fixture.doc), updates(moved); first != firstBefore || now <= movedBefore {
		t.Errorf("the close appended %d updates to the first document and %d to the one the ask moved to, want none and at least one", first-firstBefore, now-movedBefore)
	}
}

// The room held until a sample of pg_locks sees the close wait for it, and the close's write of
// the ask's row held back until a sample sees it: no virtualtransaction the close waited in is
// one its write ran in.
func TestClosingABlockAskWaitsAndWritesInDifferentRoomTransactions(t *testing.T) {
	t.Parallel()
	for _, closing := range askClosings {
		t.Run(closing.name, func(t *testing.T) {
			t.Parallel()
			fixture := readyBlockClosingRoom(t, storetest.Open(t), true, nil)
			answer, transactions := storetest.ContendedWrite(t, fixture.database, storetest.HeldKey(store.RoomKey(fixture.doc)).Writing("asks"), func() *httptest.ResponseRecorder {
				return dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
			})
			transactions.RequireSeparate(t)
			fixture.requireClosed(t, answer, closing.state)
		})
	}
}

// closingFlushObserver runs observe at the document service's warning that a flush's members did
// not answer, which it logs on the flushing goroutine as the flush's wait ends.
type closingFlushObserver struct {
	observe func()
}

func (h closingFlushObserver) Enabled(context.Context, slog.Level) bool { return true }
func (h closingFlushObserver) WithAttrs([]slog.Attr) slog.Handler       { return h }
func (h closingFlushObserver) WithGroup(string) slog.Handler            { return h }
func (h closingFlushObserver) Handle(_ context.Context, record slog.Record) error {
	if strings.Contains(record.Message, "did not answer a document room query") {
		flush := false
		record.Attrs(func(a slog.Attr) bool {
			flush = flush || a.Key == "kind" && a.Value.String() == "flush"
			return true
		})
		if flush {
			h.observe()
		}
	}
	return nil
}

// A room-sync member that never answers holds the close's flush for the whole query wait: when that
// wait ends, the close's backend holds no transaction open.
func TestClosingABlockAskWaitsForAFlushMemberOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	for _, closing := range askClosings {
		t.Run(closing.name, func(t *testing.T) {
			database := storetest.Open(t)
			var pid atomic.Uint32
			type observation struct {
				open bool
				err  error
			}
			seen := make(chan observation, 8)
			logger := slog.New(closingFlushObserver{observe: func() {
				var open bool
				err := database.Pool.QueryRow(context.Background(), `select xact_start is not null from pg_stat_activity where pid = $1`, pid.Load()).Scan(&open)
				seen <- observation{open, err}
			}})
			fixture := readyBlockClosingRoom(t, database, true, logger)
			pid.Store(fixture.pid)
			runDocumentRoomSync(t, database, fixture.documents)
			silent, err := database.Pool.Dedicated(context.Background(), docs.ListenerApplicationPrefix+uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = silent.Close(context.Background()) })
			answer := dispatchRequest(t, fixture.call, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
			got := testwait.Receive(t, "the close's flush to wait for the silent room-sync member", seen)
			if got.err != nil || got.open {
				t.Errorf("the close's transaction was open at the end of its flush wait: %t, %v; want no open transaction", got.open, got.err)
			}
			fixture.requireClosed(t, answer, closing.state)
		})
	}
}

// A write of the block's document parked between its commit and its publish keeps the writer slot:
// the close holds its owner and waits for the slot with no transaction open, read twice 200 ms
// apart, and closes the ask once the parked write lets the slot go.
func TestClosingABlockAskWaitsForTheWriterSlotOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	for _, closing := range askClosings {
		t.Run(closing.name, func(t *testing.T) {
			fixture := readyBlockClosingRoom(t, storetest.Open(t), true, nil)
			if err := fixture.documents.ArmLiveWritePause(fixture.doc, docs.PauseAfterCommit); err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _, _ = fixture.documents.ReleaseLiveWritePause(fixture.doc, docs.PauseAfterCommit) })
			request := newDispatchRequest(t, http.MethodPost, "/api/v1/artifacts/"+fixture.doc+"/edits", map[string]any{
				"ops": []map[string]string{{"op": "replace", "find": "Context", "with": "More context"}},
			}, "alice")
			edited := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer := httptest.NewRecorder()
				fixture.handler.ServeHTTP(answer, request)
				edited <- answer
			}()
			if err := fixture.documents.AwaitLiveWriteParked(testwait.Context(t), fixture.doc, docs.PauseAfterCommit); err != nil {
				t.Fatal(err)
			}
			request = newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+fixture.ask+closing.path, closing.body, "alice")
			closed := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				answer := httptest.NewRecorder()
				fixture.call.ServeHTTP(answer, request)
				closed <- answer
			}()
			// Idle for 100 ms, not merely between the hold's statements: a check made in one of the
			// hold's short gaps could meet its next statement's implicit transaction instead.
			testwait.Until(t, "the close to hold its owner and wait idle for the parked writer's slot", func() (string, bool) {
				var idle bool
				if err := fixture.database.Pool.QueryRow(context.Background(), `
					select state in ('idle', 'idle in transaction')
						and clock_timestamp() - state_change > interval '100 milliseconds'
						and exists (select 1 from pg_locks where pid = $1 and locktype = 'advisory' and granted)
					from pg_stat_activity where pid = $1
				`, fixture.pid).Scan(&idle); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("idle 100 ms with owner held: %t", idle), idle
			})
			for range 2 {
				var open bool
				if err := fixture.database.Pool.QueryRow(context.Background(), `select xact_start is not null from pg_stat_activity where pid = $1`, fixture.pid).Scan(&open); err != nil || open {
					t.Errorf("the close's transaction is open while waiting for the writer slot: %t, %v", open, err)
				}
				testwait.Quiet(t, "the close's answer while its writer slot is held", closed, 200*time.Millisecond,
					"the close's wait for the parked writer's slot is read twice, this far apart, to show it holds no transaction across it; an answer is the one sign it stopped waiting, and nothing reports a wait that goes on")
			}
			if _, err := fixture.documents.ReleaseLiveWritePause(fixture.doc, docs.PauseAfterCommit); err != nil {
				t.Fatal(err)
			}
			if answer := testwait.Receive(t, "the parked edit to finish", edited); answer.Code != http.StatusOK {
				t.Fatalf("edit: status=%d body=%s", answer.Code, answer.Body.String())
			}
			fixture.requireClosed(t, testwait.Receive(t, "the close to finish after the writer slot is freed", closed), closing.state)
		})
	}
}
