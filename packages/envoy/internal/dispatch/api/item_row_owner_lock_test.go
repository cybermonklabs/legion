package api

import (
	"context"
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lockedItemWrite struct {
	database *store.Store
	owner    store.Owner
	// post is the direct post the writer writes the rows of, which no owner holds: the holder
	// takes its row (refs.LockCommentOwners) where it takes owner's lock for every other row.
	post      string
	pid       uint32
	writes    string
	call      func() string
	meanwhile func(t *testing.T, holder pgx.Tx)
	wrote     func(t *testing.T)
	server    http.Handler
	send      func(handler http.Handler) *httptest.ResponseRecorder
	answered  func(t *testing.T, answer *httptest.ResponseRecorder)
}

type itemRowLockCase struct {
	name     string
	file     string
	function string
	ready    func(t *testing.T) lockedItemWrite
}

func (c itemRowLockCase) writer() string { return c.file + " " + c.function }

var itemRowLockTable = []itemRowLockCase{
	{
		name:     "the comment create route",
		file:     "internal/dispatch/api/comment_create.go",
		function: "writeComment",
		ready:    readyCommentCreate,
	},
	{
		name:     "the comment edit route",
		file:     "internal/dispatch/api/comment_actions.go",
		function: "editCommentAs",
		ready:    readyCommentEdit,
	},
	{
		name:     "the comment resolve route",
		file:     "internal/dispatch/api/comment_actions.go",
		function: "commentActionAs",
		ready:    readyCommentResolve,
	},
	{
		name:     "the comment reopen route",
		file:     "internal/dispatch/api/comment_actions.go",
		function: "reopenCommentAs",
		ready:    readyCommentReopen,
	},
	{
		name:     "the comment delete route",
		file:     "internal/dispatch/api/post_history.go",
		function: "clearDeletedPostBody",
		ready:    readyCommentDelete,
	},
	{
		name:     "the mention reply route",
		file:     "internal/dispatch/api/comment_delivery.go",
		function: "answerCommentDelivery",
		ready:    readyCommentReply,
	},
	{
		name:     "the ask create route",
		file:     "internal/dispatch/api/asks.go",
		function: "openAsk",
		ready:    readyAskCreate,
	},
	{
		name:     "the ask edit route",
		file:     "internal/dispatch/api/asks.go",
		function: "writeAskEdit",
		ready:    readyAskEdit,
	},
	{
		name:     "the ask answer route",
		file:     "internal/dispatch/asks/settle.go",
		function: "Queue",
		ready:    readyAskAnswer,
	},
	{
		name:     "the ask hand-on route",
		file:     "internal/dispatch/api/ask_asked_of.go",
		function: "handAskOn",
		ready:    readyAskHandOn,
	},
	{
		name:     "the approval request route",
		file:     "internal/dispatch/api/reviews.go",
		function: "openApprovalAsk",
		ready:    readyApprovalRequest,
	},
	{
		name:     "the approval hand-back",
		file:     "internal/dispatch/api/reviews.go",
		function: "handBackApprovalAsk",
		ready:    readyApprovalHandBack,
	},
	{
		name:     "the anchor-block backfill",
		file:     "internal/dispatch/docs/anchor_blocks.go",
		function: "backfillAnchorBlock",
		ready:    readyAnchorBlockBackfill,
	},
	{
		name:     "the direct-post reply route",
		file:     "internal/dispatch/api/comment_create.go",
		function: "writeComment",
		ready:    readyDirectPostReply,
	},
	{
		name:     "the direct-post answer route",
		file:     "internal/dispatch/api/comment_delivery.go",
		function: "answerCommentDelivery",
		ready:    readyDirectPostAnswer,
	},
	{
		name:     "the direct-post take route",
		file:     "internal/dispatch/api/direct_post_take.go",
		function: "takeCommentDeliveryLocked",
		ready:    readyDirectPostTake,
	},
	{
		name:     "the forms drain of a direct post",
		file:     "internal/dispatch/refs/rebuild.go",
		function: "ReindexOwed",
		ready:    readyDirectPostFormsDrain,
	},
	{
		name:     "the item-blocks drain of a direct post",
		file:     "internal/dispatch/refs/item_blocks.go",
		function: "IndexOwedItemBlocks",
		ready:    readyDirectPostItemBlocksDrain,
	},
	{
		name:     "the relay's record of the session that holds a carried post's role",
		file:     "internal/dispatch/api/relay_comment_intent.go",
		function: "moveCarriedOwner",
		ready:    readyRolePostResolution,
	},
	{
		name:     "the relay's settle at the session a carried post's role reached",
		file:     "internal/dispatch/api/relay_comment_intent.go",
		function: "moveCarriedOwner",
		ready:    readyRolePostSettle,
	},
}

// TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites holds the owner lock of the
// row each writer of itemRowLockTable writes, in a transaction of its own, and holds the writer
// to two things: it waits for that lock, and when it waits it has written nothing. The advisory
// lock excludes exactly the writers that take it (store.LockOwner), so a writer of an item row
// that takes no owner lock is the one thing main's `for no key update` of the item row covered
// and this lock does not.
//
// The second half is what tells a writer that locks from one that merely meets the lock on its
// way out. Every route of this module writes its owner's event, and appending an event takes
// that owner's lock (events.Broker.Append), so a route whose own read went to the pool still
// stops at the lock - after its insert or update has run, with a transaction id already open.
// A writer takes its owner's lock in its read phase, before its first write
// (storetest.OwnerLockWaiters), so a waiter holding a transaction id wrote the row it writes
// before it locked it, which is the writer the advisory lock does not exclude.
//
// A row with a meanwhile gets a third question. The holder, which is the other writer of this
// owner, makes that write while the writer under test is queued, and commits it before it lets
// the lock go; what the writer does next says whether it read the row under the lock or before
// it. Waiting proves the lock is taken; only this proves the lock is worth taking.
//
// A direct post has no owner (store.OwnerOf): every writer of its rows takes the post's row
// instead (refs.LockCommentOwners, api's lockDirectPost), and the table's rows of a direct post
// hold that row where the others hold an owner lock. A backend waiting for a row lock holds no
// transaction id of its own until the lock is granted, so the second question reads the same.
//
// The census is the other half of this: it names every writer, and this proves the lock of the
// writers it lists.
func TestEveryWriterOnTheLockTableWaitsForTheOwnerLockOfTheRowItWrites(t *testing.T) {
	t.Parallel()
	for _, writer := range itemRowLockTable {
		t.Run(writer.name, func(t *testing.T) { holdWriterBehindOwnerLock(t, writer.writer(), writer.ready(t)) })
	}
}

func holdWriterBehindOwnerLock(t *testing.T, writer string, write lockedItemWrite) {
	t.Helper()
	ctx := context.Background()
	holder, err := write.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder transaction: %v", err)
	}
	defer holder.Rollback(ctx)
	held, take := write.owner.LockKey(), "the owner's lock (store.LockOwner, refs.LockItemOwner)"
	if write.post != "" {
		held, take = "the row of direct post "+write.post, "the post's row (refs.LockCommentOwners, lockDirectPost)"
		if err := refs.LockCommentOwners(ctx, holder, []string{write.post}); err != nil {
			t.Fatalf("hold %s: %v", held, err)
		}
	} else if err := store.LockOwner(ctx, holder, write.owner); err != nil {
		t.Fatalf("hold the owner lock %s: %v", held, err)
	}

	answered := make(chan string, 1)
	go func() { answered <- write.call() }()
	if answer, early := storetest.WaitForQueuedBehind(t, holder, write.pid, answered); early {
		t.Fatalf("%s answered %s while this test held %s, the lock of %s: it writes that "+
			"row without taking that lock, so a writer holding it does not exclude it, and "+
			"main's row lock did. Take %s before the write.",
			writer, answer, held, write.writes, take)
	}
	if holdsTransactionID(t, holder, write.pid) {
		t.Fatalf("%s waits for %s, the lock of %s, with a transaction id already open: it "+
			"wrote before it locked, so what it wrote landed under a writer holding that lock. "+
			"Take %s in the read phase, before the first write.",
			writer, held, write.writes, take)
	}

	if write.meanwhile != nil {
		write.meanwhile(t, holder)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release %s: %v", held, err)
	}
	testwait.Receive(t, writer+"'s answer once "+held+" was released", answered)
	write.wrote(t)
}

func TestACommentResolveQueuedBehindACloseIsRefused(t *testing.T) {
	t.Parallel()
	fixture := newItemRowFixture(t, testServerOptions{documentClock: clocktest.Held()}, "Closed meanwhile", "A spec.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "Resolve this."}, "alice")
	write := fixture.routeWrite(t, "the comment row it resolves",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			assertRefusedOnClosedIssue(t, "a resolve that waited out the close", answer)
			if fixture.commentResolved(t, comment.ID) {
				t.Error("the refused resolve changed the comment")
			}
		})
	write.meanwhile = func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		if tag, err := holder.Exec(context.Background(),
			`update issues set status = 'done', closed_at = now() where key = $1`, fixture.issueKey); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("close the issue while resolve waits: %d rows, %v", tag.RowsAffected(), err)
		}
	}
	holdWriterBehindOwnerLock(t, "the comment resolve route", write)
	var closed bool
	if err := fixture.database.Pool.QueryRow(t.Context(),
		`select status = 'done' and closed_at is not null from issues where key = $1`, fixture.issueKey).Scan(&closed); err != nil || !closed {
		t.Fatalf("the close did not commit: closed=%t, %v", closed, err)
	}
}

func TestCurrentResolveAndLabelWritesTakeNoReadPhaseIssueRowLock(t *testing.T) {
	t.Parallel()
	for _, resolve := range []bool{true, false} {
		name := "label addition"
		if resolve {
			name = "comment resolve"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newItemRowFixture(t, testServerOptions{documentClock: clocktest.Held()}, "No read-phase row lock", "A spec.\n")
			comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "Resolve this."}, "alice")
			write := fixture.routeWrite(t, name,
				func(handler http.Handler) *httptest.ResponseRecorder {
					if resolve {
						return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
					}
					return dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+fixture.issueKey,
						map[string]any{"labels_add": []string{"kept"}}, "alice")
				},
				func(t *testing.T, answer *httptest.ResponseRecorder) {
					if answer.Code != http.StatusOK {
						t.Fatalf("%s: status=%d body=%s, want 200", name, answer.Code, answer.Body.String())
					}
					if resolve {
						if !fixture.commentResolved(t, comment.ID) {
							t.Fatal("the successful resolve left the comment unresolved")
						}
					} else {
						var kept bool
						if err := fixture.database.Pool.QueryRow(t.Context(),
							`select 'kept' = any(labels) from issues where key = $1`, fixture.issueKey).Scan(&kept); err != nil || !kept {
							t.Fatalf("the successful PATCH did not keep its label: %t, %v", kept, err)
						}
					}
				})
			holder, err := fixture.database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(t.Context(),
				`select 1 from issues where key = $1 for no key update`, fixture.issueKey); err != nil {
				t.Fatal(err)
			}
			answered := make(chan string, 1)
			finished := false
			defer func() {
				_ = holder.Rollback(context.Background())
				if !finished {
					testwait.Receive(t, name+" to finish after the owner row is released", answered)
				}
			}()
			go func() { answered <- write.call() }()
			var early string
			early, finished = storetest.WaitForQueuedBehind(t, holder, write.pid, answered)
			if !finished {
				if _, err := holder.Exec(t.Context(), `select pg_stat_clear_snapshot()`); err != nil {
					t.Fatal(err)
				}
				var statement, state, waitType, waitEvent, xid string
				var direct, rowWait, commentWritten bool
				if err := holder.QueryRow(t.Context(), `
					select a.query, a.state, coalesce(a.wait_event_type, ''),
						coalesce(a.wait_event, ''), coalesce(a.backend_xid::text, ''),
						pg_backend_pid() = any(pg_blocking_pids(a.pid)),
						exists (
							select 1 from pg_locks waiting join pg_locks holding
								on holding.locktype = waiting.locktype
								and holding.transactionid = waiting.transactionid
							where waiting.pid = a.pid and not waiting.granted
								and waiting.locktype = 'transactionid' and waiting.mode = 'ShareLock'
								and holding.pid = pg_backend_pid() and holding.granted
								and holding.mode = 'ExclusiveLock'
						),
						exists (
							select 1 from comments
							where id = $2::uuid and xmax::text = a.backend_xid::text
						)
					from pg_stat_activity a where a.pid = $1
				`, write.pid, comment.ID).Scan(&statement, &state, &waitType, &waitEvent, &xid,
					&direct, &rowWait, &commentWritten); err != nil {
					t.Fatalf("read %s's active wait before releasing its blocker: %v", name, err)
				}
				rig := storeWriterRig{database: fixture.database}
				held := rig.locksHeld(t, t.Context(), write.pid)
				waits, err := storetest.LockWaitsOf(t.Context(), holder, write.pid)
				if err != nil {
					t.Fatal(err)
				}
				statement = normalizedStatement(statement)
				t.Logf("%s: statement=%q state=%s wait=%s/%s xid=%q direct_blocker=%t holder_xid_wait=%t comment_written=%t held=%v waiting=%s",
					name, statement, state, waitType, waitEvent, xid, direct, rowWait, commentWritten, held, waits)
				atWrite := strings.HasPrefix(statement, normalizedStatement(patchRowStatement)) &&
					slices.Contains(held, tableLock{"issues", rowExclusiveMode})
				if resolve {
					atWrite = statement == normalizedStatement(
						`select project_key, pg_current_xact_id() from issues where key = $1 for no key update`) &&
						slices.Contains(held, tableLock{"issues", rowShareMode}) &&
						slices.Contains(held, tableLock{"comments", rowExclusiveMode}) && commentWritten
				}
				if state != "active" || !direct || !rowWait || !atWrite {
					t.Errorf("%s queued on the owner row outside its recognized write phase: statement=%q held=%v waiting=%s",
						name, statement, held, waits)
				}
			}
			if err := holder.Commit(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !finished {
				testwait.Receive(t, name+" to finish after the owner row is released", answered)
				finished = true
			} else {
				t.Errorf("%s finished before queuing on the held owner row: %s", name, early)
			}
			write.wrote(t)
		})
	}
}

func holdsTransactionID(t *testing.T, holder pgx.Tx, pid uint32) bool {
	t.Helper()
	var held bool
	if err := holder.QueryRow(context.Background(), `
		select exists (
			select 1 from pg_locks where pid = $1 and locktype = 'transactionid' and granted
		)
	`, pid).Scan(&held); err != nil {
		t.Fatalf("read the writer's transaction id: %v", err)
	}
	return held
}

type itemRowFixture struct {
	handler    http.Handler
	database   *store.Store
	deps       Deps
	served     *server
	issueKey   string
	artifactID string
}

func newItemRowFixture(t *testing.T, options testServerOptions, title, spec string) itemRowFixture {
	t.Helper()
	handler, database, deps, served := newRegisteredTestServer(t, options)
	issue := createInteractionIssue(t, handler, "LOCK", title, spec)
	return itemRowFixture{
		handler:    handler,
		database:   database,
		deps:       deps,
		served:     served,
		issueKey:   issue.Key,
		artifactID: issue.PrimaryArtifactID,
	}
}

func (f itemRowFixture) routeWrite(
	t *testing.T,
	writes string,
	send func(handler http.Handler) *httptest.ResponseRecorder,
	wrote func(t *testing.T, answer *httptest.ResponseRecorder),
) lockedItemWrite {
	t.Helper()
	handler, pid := oneConnectionHandler(t, f.deps)
	var answer *httptest.ResponseRecorder
	return lockedItemWrite{
		database: f.database,
		owner:    store.IssueOwner(f.issueKey),
		pid:      pid,
		writes:   writes,
		call: func() string {
			answer = send(handler)
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		wrote:    func(t *testing.T) { wrote(t, answer) },
		server:   f.handler,
		send:     send,
		answered: wrote,
	}
}

func readyCommentCreate(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Comment create", "A spec.\n")
	const body = "The comment the held lock delays."
	return fixture.routeWrite(t, "the comment it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/issues/"+fixture.issueKey+"/comments", map[string]any{"body": body}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.commentBody(t, decodeBody[mentionedCommentRead](t, answer).ID); stored != body {
				t.Fatalf("the comment's stored body = %q, want %q", stored, body)
			}
		})
}

func readyCommentEdit(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Comment edit", "A spec.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "The first wording."}, "alice")
	const edited = "The wording the held lock delays."
	return fixture.routeWrite(t, "the comment row it rewrites",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPatch,
				"/api/v1/comments/"+comment.ID, map[string]any{"body": edited}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("edit the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.commentBody(t, comment.ID); stored != edited {
				t.Fatalf("the comment's stored body = %q, want %q", stored, edited)
			}
		})
}

func readyCommentResolve(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Comment resolve", "A spec.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "Resolve this."}, "alice")
	return fixture.routeWrite(t, "the comment row it resolves",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/comments/"+comment.ID+"/resolve", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("resolve the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if !fixture.commentResolved(t, comment.ID) {
				t.Fatal("the comment is not resolved: the route answered without writing the row it meant to write")
			}
		})
}

func readyCommentReopen(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Comment reopen", "A spec.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "Reopen this."}, "alice")
	if resolved := dispatchRequest(t, fixture.handler, http.MethodPost,
		"/api/v1/comments/"+comment.ID+"/resolve", nil, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve the comment the reopen clears: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	return fixture.routeWrite(t, "the comment row it reopens",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost,
				"/api/v1/comments/"+comment.ID+"/reopen", nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("reopen the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if fixture.commentResolved(t, comment.ID) {
				t.Fatal("the comment is still resolved: the route answered without writing the row it meant to write")
			}
		})
}

func readyCommentDelete(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Comment delete", "A spec.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{"body": "Withdraw this."}, "alice")
	return fixture.routeWrite(t, "the comment row it clears",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+comment.ID, nil, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("delete the comment once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.commentBody(t, comment.ID); stored != "" {
				t.Fatalf("the deleted comment's stored body = %q, want it cleared", stored)
			}
		})
}

type listenedFrame struct {
	message, eventBody string
}

func recordingSessionListener(t *testing.T, capabilities ...string) (listener *httptest.Server, frames func() []listenedFrame) {
	t.Helper()
	sessions := `[{"session_id":"s1","title":"planner","capabilities":["` +
		strings.Join(capabilities, `","`) + `"]}]`
	var mu sync.Mutex
	var taken []listenedFrame
	listener = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send struct {
				Message string `json:"message"`
				Payload string `json:"payload"`
			}
			var frame struct {
				Event struct {
					Payload struct {
						Body string `json:"body"`
					} `json:"payload"`
				} `json:"event"`
			}
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Errorf("decode a send: %v", err)
			} else if err := json.Unmarshal([]byte(send.Payload), &frame); err != nil {
				t.Errorf("decode a send's frame %q: %v", send.Payload, err)
			}
			mu.Lock()
			taken = append(taken, listenedFrame{message: send.Message, eventBody: frame.Event.Payload.Body})
			mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"item-row-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, func() []listenedFrame {
		mu.Lock()
		defer mu.Unlock()
		return append([]listenedFrame(nil), taken...)
	}
}

func itemRowSessionListener(t *testing.T, capabilities ...string) *httptest.Server {
	t.Helper()
	listener, _ := recordingSessionListener(t, capabilities...)
	return listener
}

func readyCommentReply(t *testing.T) lockedItemWrite {
	t.Helper()
	listener := itemRowSessionListener(t, "steer")
	fixture := newItemRowFixture(t, testServerOptions{envoyURL: listener.URL}, "Mention reply", "A spec.\n")
	comment := decodeMentionedComment(t, postMentionedComment(t, fixture.handler, fixture.issueKey, map[string]any{
		"body":     "The session this mention names must answer.",
		"mentions": []map[string]any{{"target": "session:s1"}},
	}))
	relaySeededIntents(t, fixture.served, fixture.database, comment.ID)
	settledCommentDeliveries(t, fixture.database, comment.ID)
	return fixture.routeWrite(t, "the reply comment it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
				"actor":   map[string]any{"kind": "session", "id": "s1"},
				"target":  "session:s1",
				"attempt": 1,
				"body":    "The reply the held lock delays.",
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("reply to the mention once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var replies int
			if err := fixture.database.Pool.QueryRow(context.Background(),
				`select count(*) from comments where reply_to = $1`, comment.ID).Scan(&replies); err != nil {
				t.Fatalf("count the mention's replies: %v", err)
			}
			if replies != 1 {
				t.Fatalf("the mentioned comment has %d replies, want the one the route answered with", replies)
			}
		})
}

func readyAskCreate(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Ask create", "A spec.\n")
	const question = "Which transport, with the lock held?"
	return fixture.routeWrite(t, "the ask it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+fixture.issueKey+"/asks",
				map[string]any{
					"question": question,
					"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
					"actor":    sessionActor(),
				})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("create the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.askQuestion(t, decodeBody[model.Ask](t, answer).ID); stored != question {
				t.Fatalf("the ask's stored question = %q, want %q", stored, question)
			}
		})
}

func readyAskEdit(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Ask edit", "A spec.\n")
	askID := createIssueAsk(t, fixture.handler, fixture.issueKey, "Which transport?")
	const reworded = "Which transport, reworded while the lock was held?"
	return fixture.routeWrite(t, "the ask row it rewords",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+askID, map[string]any{
				"question": reworded,
				"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
				"actor":    sessionActor(),
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("edit the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if stored := fixture.askQuestion(t, askID); stored != reworded {
				t.Fatalf("the ask's stored question = %q, want %q", stored, reworded)
			}
		})
}

func readyAskAnswer(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Ask answer", "A spec.\n")
	askID := createIssueAsk(t, fixture.handler, fixture.issueKey, "Which transport?")
	return fixture.routeWrite(t, "the ask row it answers",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
				map[string]any{"selected": []string{"Yes"}}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("answer the ask once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if state := fixture.askState(t, askID); state != "answered" {
				t.Fatalf("the ask's stored state = %q, want answered", state)
			}
		})
}

func readyAskHandOn(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Ask hand-on", "A spec.\n")
	askID := createIssueAsk(t, fixture.handler, fixture.issueKey, "Which transport?")
	return fixture.routeWrite(t, "the asked_of columns of the ask row it hands on",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of",
				map[string]any{"asked_of": "bob"}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("hand the ask on once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			askedOf, by, at := askedOfColumns(t, fixture.database, askID)
			if askedOf == nil || *askedOf != "bob" || by == nil || *by != "alice" || at == nil {
				t.Fatalf("the ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want it waiting on bob",
					askedOf, by, at)
			}
		})
}

func readyApprovalRequest(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Approval request", "A spec.\n")
	return fixture.routeWrite(t, "the approval ask it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.artifactID+"/approval-requests",
				map[string]any{"summary": "Caps retries at three attempts.", "actor": sessionActor()})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("request approval once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			if askID := decodeApprovalAskID(t, answer); !fixture.askIsApproval(t, askID) {
				t.Fatalf("the ask %s the route answered with carries no approval, so the row it meant "+
					"to write is not the row it wrote", askID)
			}
		})
}

func readyApprovalHandBack(t *testing.T) lockedItemWrite {
	t.Helper()
	fixture := newItemRowFixture(t, testServerOptions{}, "Approval hand-back", "A spec.\n")
	opened := sessionRequest(t, fixture.handler, http.MethodPost,
		"/api/v1/artifacts/"+fixture.artifactID+"/approval-requests",
		map[string]any{"summary": "Names the existing proposal.", "actor": sessionActor()})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open the approval request this row hands back: status=%d body=%s",
			opened.Code, opened.Body.String())
	}
	askID := decodeApprovalAskID(t, opened)
	if human := dispatchRequest(t, fixture.handler, http.MethodPost,
		"/api/v1/issues/"+fixture.issueKey+"/comments",
		map[string]any{"ask_id": askID, "body": "Please clarify the rollout."}, "alice"); human.Code != http.StatusCreated {
		t.Fatalf("the human reply that leaves the request waiting on its agent: status=%d body=%s",
			human.Code, human.Body.String())
	}
	return fixture.routeWrite(t, "the approval ask row it hands back",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost,
				"/api/v1/artifacts/"+fixture.artifactID+"/approval-requests",
				map[string]any{"summary": "Clarifies the rollout.", "actor": sessionActor()})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("hand the approval request back once the lock was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
			var handedBack bool
			if err := fixture.database.Pool.QueryRow(context.Background(),
				`select handed_back_reply_id is not null from asks where id = $1`, askID).Scan(&handedBack); err != nil {
				t.Fatalf("read the approval ask's hand-back: %v", err)
			}
			if !handedBack {
				t.Fatal("the approval ask records no hand-back: the route answered without writing the row it meant to write")
			}
		})
}

func sessionReplyWrite(
	t *testing.T,
	answered func(t *testing.T, answer *httptest.ResponseRecorder, fixture itemRowFixture, messageID string),
	meanwhile func(t *testing.T, holder pgx.Tx, fixture itemRowFixture, messageID string),
) lockedItemWrite {
	t.Helper()
	listener := itemRowSessionListener(t, "btw")
	fixture := newItemRowFixture(t, testServerOptions{envoyURL: listener.URL}, "Session reply", "A spec.\n")
	message := createIssueMessage(t, fixture.handler, fixture.issueKey, map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	relaySeededIntents(t, fixture.served, fixture.database, message.ID)
	if state := awaitAttemptSettled(t, fixture.database, message.ID, "", 1); state != "sent" {
		t.Fatalf("the message this row is answered settled %s, want one attempt sent to the listener's session", state)
	}
	write := fixture.routeWrite(t, "the reply message it inserts",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
				"actor":   map[string]any{"kind": "session", "id": "s1"},
				"attempt": 1,
				"body":    "The reply the held lock delays.",
			})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) { answered(t, answer, fixture, message.ID) })
	if meanwhile != nil {
		write.meanwhile = func(t *testing.T, holder pgx.Tx) { meanwhile(t, holder, fixture, message.ID) }
	}
	return write
}

const (
	backfillAnchorQuote = "Target passage"
	backfillMovedQuote  = "Introduction"
)

func readyAnchorBlockBackfill(t *testing.T) lockedItemWrite {
	t.Helper()
	ctx := context.Background()
	fixture := newItemRowFixture(t, testServerOptions{settle: pastTheRun}, "Anchor block backfill", "Introduction.\n\nTarget passage.\n")
	comment := createThreadComment(t, fixture.handler, fixture.issueKey, map[string]any{
		"body":   "Please clarify this.",
		"anchor": map[string]any{"artifact": "spec", "quote": backfillAnchorQuote},
	}, "alice")
	pinned := fixture.anchorBlockID(t, comment.ID)
	if pinned == "" {
		t.Fatal("the anchored comment pinned no block, so the backfill would have nothing to write")
	}
	if _, err := fixture.database.Pool.Exec(ctx,
		`update comments set anchor = anchor - 'block_id' where id = $1`, comment.ID); err != nil {
		t.Fatalf("unpin the comment's anchor block: %v", err)
	}

	service, pid := oneConnectionDocs(t, fixture.deps)
	var report docs.AnchorBlockBackfill
	var backfillErr error
	return lockedItemWrite{
		database: fixture.database,
		owner:    store.IssueOwner(fixture.issueKey),
		pid:      pid,
		writes:   "the comment anchor it pins",
		call: func() string {
			report, backfillErr = service.BackfillAnchorBlocks(ctx)
			return fmt.Sprintf("%+v with error %v", report, backfillErr)
		},
		meanwhile: func(t *testing.T, holder pgx.Tx) {
			if _, err := holder.Exec(ctx, `
				update comments set anchor = jsonb_set(anchor, '{quote}', to_jsonb($2::text), true)
				where id = $1
			`, comment.ID, backfillMovedQuote); err != nil {
				t.Fatalf("move the anchor's quote while the backfill waits: %v", err)
			}
		},
		wrote: func(t *testing.T) {
			if backfillErr != nil {
				t.Fatalf("backfill the anchor blocks once the lock was released: %v", backfillErr)
			}
			if report.Comments != 1 {
				t.Fatalf("the backfill pinned %+v, want the one comment this fixture unpinned", report)
			}
			moved, err := service.BlockForQuote(ctx, fixture.artifactID, backfillMovedQuote)
			if err != nil {
				t.Fatalf("resolve the block of the quote the anchor was moved to: %v", err)
			}
			if moved == pinned {
				t.Fatalf("both quotes of this row's document resolve to block %s, so the row cannot "+
					"tell the anchor the backfill read under the lock from the one it read before it",
					moved)
			}
			if blockID := fixture.anchorBlockID(t, comment.ID); blockID != moved {
				t.Fatalf("the comment's block_id = %q, want %q, the block of the quote the anchor held "+
					"when the backfill was let through: %q is the block of the quote it held before "+
					"this test's holder moved it, so the backfill read the anchor before it took the "+
					"row's owner lock and pinned a block for a quote the row no longer carries. Take "+
					"the owner's lock (refs.LockItemOwner) first and re-read the anchor under it "+
					"(backfillAnchorBlock).", blockID, moved, pinned)
			}
		},
	}
}

// readyDirectPost is alice's direct post to directSession on a direct-post rig of its own, its
// attempt sent and its blocks indexed: the post whose rows each direct-post row of
// itemRowLockTable writes.
func readyDirectPost(t *testing.T) (*directPostRig, string) {
	t.Helper()
	rig := newDirectPostRig(t)
	return rig, rig.post(t, "v1", directSession, directText("The direct post the held row delays."))
}

// directPostRouteWrite is the write send makes, through a handler on one connection of rig's
// server, of the rows of rig's direct post post.
func directPostRouteWrite(
	t *testing.T,
	rig *directPostRig,
	post, writes string,
	send func(handler http.Handler) *httptest.ResponseRecorder,
	wrote func(t *testing.T, answer *httptest.ResponseRecorder),
) lockedItemWrite {
	t.Helper()
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	var answer *httptest.ResponseRecorder
	return lockedItemWrite{
		database: rig.database,
		post:     post,
		pid:      pid,
		writes:   writes,
		call: func() string {
			answer = send(handler)
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		wrote: func(t *testing.T) { wrote(t, answer) },
	}
}

func readyDirectPostReply(t *testing.T) lockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	reply := directText("Alice's next post the held row delays.")
	return directPostRouteWrite(t, rig, post, "the reply it adds to the post's conversation",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+directSession+"/comments",
				map[string]any{"body": reply, "delivery": "steer", "reply_to": post}, "alice")
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("reply in the direct conversation once the post's row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDirectPostAnswer(t *testing.T) lockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	return directPostRouteWrite(t, rig, post, "the answer it records on the post's attempt",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+post+"/direct-replies",
				sessionAnswer(directSession, directText("The session's answer the held row delays.")))
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusCreated {
				t.Fatalf("answer the direct post once its row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

func readyDirectPostTake(t *testing.T) lockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	return directPostRouteWrite(t, rig, post, "the take it records on the post's attempt",
		func(handler http.Handler) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPut, "/api/v1/comments/"+post+"/deliveries/1/state",
				map[string]any{"state": "accepted", "actor": sessionActorOf(directSession)})
		},
		func(t *testing.T, answer *httptest.ResponseRecorder) {
			if answer.Code != http.StatusOK {
				t.Fatalf("take the direct post once its row was released: status=%d body=%s",
					answer.Code, answer.Body.String())
			}
		})
}

// directPostDrain is the write drain makes, on one connection of rig's database, of the rows of
// rig's direct post post: a drain of refs, which reads the post under its lock
// (readSourceUnderOwner, LockItemOwner) in a transaction of its own.
func directPostDrain(t *testing.T, rig *directPostRig, post, writes string, drain func(ctx context.Context, pool *store.Pool) (bool, error)) lockedItemWrite {
	t.Helper()
	callStore, pid := oneConnectionStore(t, rig.served.deps)
	var wrote bool
	var drainErr error
	return lockedItemWrite{
		database: rig.database,
		post:     post,
		pid:      pid,
		writes:   writes,
		call: func() string {
			wrote, drainErr = drain(context.Background(), callStore.Pool)
			return fmt.Sprintf("wrote %v, error %v", wrote, drainErr)
		},
		wrote: func(t *testing.T) {
			if drainErr != nil || !wrote {
				t.Fatalf("the drain of the direct post once its row was released wrote %v, error %v; want it written", wrote, drainErr)
			}
		},
	}
}

func readyDirectPostFormsDrain(t *testing.T) lockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	var enqueuedAt time.Time
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
		on conflict (kind, id) do update set enqueued_at = refs_forms_owed.enqueued_at
		returning enqueued_at
	`, post).Scan(&enqueuedAt); err != nil {
		t.Fatalf("owe the direct post a forms pass: %v", err)
	}
	owed := refs.Owed{Queue: refs.RefsFormsOwed, Kind: "comment", ID: post, EnqueuedAt: enqueuedAt}
	return directPostDrain(t, rig, post, "the post's index, whose forms row it settles",
		func(ctx context.Context, pool *store.Pool) (bool, error) {
			return refs.ReindexOwed(ctx, pool, owed, rig.served.deps.Origins)
		})
}

func readyDirectPostItemBlocksDrain(t *testing.T) lockedItemWrite {
	t.Helper()
	rig, post := readyDirectPost(t)
	if owed, err := rig.database.Pool.Exec(context.Background(),
		`update comment_block_state set owed_at = now() where comment_id = $1::uuid`, post); err != nil || owed.RowsAffected() != 1 {
		t.Fatalf("owe the direct post a block index: %d rows, %v", owed.RowsAffected(), err)
	}
	return directPostDrain(t, rig, post, "the post's blocks and block state",
		func(ctx context.Context, pool *store.Pool) (bool, error) {
			return refs.IndexOwedItemBlocks(ctx, pool, refs.OwedItemBlock{Kind: refs.ItemComment, ID: post}, rig.served.deps.Origins)
		})
}

// rolePostRelay is a relay's write, on one connection, of a message that the release before wrote to
// a role and that no session owns yet: write makes it with the post's one attempt, which the relay
// has claimed, and leaves the post to directSession.
func rolePostRelay(t *testing.T, writes string, write func(ctx context.Context, relay *commentRelay, claim attemptClaim) error) lockedItemWrite {
	t.Helper()
	ctx := context.Background()
	_, database, deps, _ := newRegisteredTestServer(t, testServerOptions{})
	intent := model.DeliveryIntent{PostKind: model.IntentPostMessage, Target: "role:" + directRole, Attempt: 1}
	claim := attemptClaim{attempt: 1}
	if err := database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'To the role.', $1)
		returning id::text`, intent.Target).Scan(&intent.PostID); err != nil {
		t.Fatalf("write the message to the role: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at)
		values ($1, 1, 'steer', '', 'pending', now()) returning claimed_at`, intent.PostID).Scan(&claim.claimedAt); err != nil {
		t.Fatalf("write the message's attempt: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, claimed_at)
		values ($1, $2::uuid, $3, 1, $3, 'direct', 'steer', $2::uuid::text || ':steer', $4) returning id::text`,
		intent.PostKind, intent.PostID, intent.Target, claim.claimedAt).Scan(&intent.ID); err != nil {
		t.Fatalf("write the attempt's intent: %v", err)
	}
	callStore, pid := oneConnectionStore(t, deps)
	callDeps := deps
	callDeps.Store, callDeps.Notices = callStore, nil
	served := register(http.NewServeMux(), t.Context(), callDeps)
	testcleanup.Add(t, served.waitBackground)
	comment, err := served.loadComment(ctx, database.Pool, intent.PostID)
	if err != nil {
		t.Fatalf("load the message's comment: %v", err)
	}
	relay := &commentRelay{s: served, intent: intent, comment: comment, actor: model.Actor{Kind: "user", ID: "alice"}}
	var writeErr error
	return lockedItemWrite{
		database: database,
		post:     intent.PostID,
		pid:      pid,
		writes:   writes,
		call: func() string {
			writeErr = write(ctx, relay, claim)
			return fmt.Sprintf("error %v", writeErr)
		},
		wrote: func(t *testing.T) {
			var owner *string
			if err := database.Pool.QueryRow(ctx, `select direct_session_id from comments where id = $1`, intent.PostID).Scan(&owner); err != nil {
				t.Fatalf("read the owner of the role's post: %v", err)
			}
			if writeErr != nil || owner == nil || *owner != directSession {
				t.Fatalf("the relay's write once the post's row was released answered %v and left the post to %v, want %s", writeErr, owner, directSession)
			}
		},
	}
}

func readyRolePostResolution(t *testing.T) lockedItemWrite {
	t.Helper()
	return rolePostRelay(t, "the owner the resolution gives the post", func(ctx context.Context, relay *commentRelay, claim attemptClaim) error {
		resolved := ResolvedMention{Target: relay.intent.Target, Delivery: "steer", SessionID: new(directSession)}
		_, _, _, held, err := relay.s.recordCommentIntentResolution(ctx, relay.intent, relay.comment, resolved, claim, nil)
		if err == nil && !held {
			return errors.New("the relay no longer holds the attempt")
		}
		return err
	})
}

func readyRolePostSettle(t *testing.T) lockedItemWrite {
	t.Helper()
	return rolePostRelay(t, "the owner the settle gives the post", func(ctx context.Context, relay *commentRelay, claim attemptClaim) error {
		outcome, err := relay.s.settleRelayIntent(ctx, relay.intent, relay, relaySettle{
			claim: claim, intentState: model.IntentSent, attemptState: model.DeliveryStateSent, updateAttempt: true,
			answered: &listenerAnswered{sessionID: new(directSession)},
		}, model.Fence{})
		if err == nil && !outcome.Settled {
			return errors.New("the relay settled nothing")
		}
		return err
	})
}

func (f itemRowFixture) commentBody(t *testing.T, commentID string) string {
	t.Helper()
	var body string
	if err := f.database.Pool.QueryRow(context.Background(),
		`select body from comments where id = $1`, commentID).Scan(&body); err != nil {
		t.Fatalf("read the comment's body: %v", err)
	}
	return body
}

func (f itemRowFixture) commentResolved(t *testing.T, commentID string) bool {
	t.Helper()
	var resolved bool
	if err := f.database.Pool.QueryRow(context.Background(),
		`select resolved from comments where id = $1`, commentID).Scan(&resolved); err != nil {
		t.Fatalf("read the comment's resolution: %v", err)
	}
	return resolved
}

func (f itemRowFixture) askQuestion(t *testing.T, askID string) string {
	t.Helper()
	var question string
	if err := f.database.Pool.QueryRow(context.Background(),
		`select question from asks where id = $1`, askID).Scan(&question); err != nil {
		t.Fatalf("read the ask's question: %v", err)
	}
	return question
}

func (f itemRowFixture) askState(t *testing.T, askID string) string {
	t.Helper()
	var state string
	if err := f.database.Pool.QueryRow(context.Background(),
		`select state from asks where id = $1`, askID).Scan(&state); err != nil {
		t.Fatalf("read the ask's state: %v", err)
	}
	return state
}

func (f itemRowFixture) askIsApproval(t *testing.T, askID string) bool {
	t.Helper()
	var approval bool
	if err := f.database.Pool.QueryRow(context.Background(),
		`select approval is not null from asks where id = $1`, askID).Scan(&approval); err != nil {
		t.Fatalf("read the ask's approval: %v", err)
	}
	return approval
}

func decodeApprovalAskID(t *testing.T, answer *httptest.ResponseRecorder) string {
	t.Helper()
	return decodeBody[struct {
		Ask struct {
			ID string `json:"id"`
		} `json:"ask"`
	}](t, answer).Ask.ID
}

func (f itemRowFixture) anchorBlockID(t *testing.T, commentID string) string {
	t.Helper()
	var blockID *string
	if err := f.database.Pool.QueryRow(context.Background(),
		`select anchor->>'block_id' from comments where id = $1`, commentID).Scan(&blockID); err != nil {
		t.Fatalf("read the comment's anchor block: %v", err)
	}
	if blockID == nil {
		return ""
	}
	return *blockID
}

func oneConnectionStore(t *testing.T, deps Deps) (*store.Store, uint32) {
	t.Helper()
	return oneConnectionStoreOn(t, deps.Store.Pool.Config())
}

func oneConnectionStoreOn(t *testing.T, config *pgxpool.Config) (*store.Store, uint32) {
	t.Helper()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the call's one-connection pool: %v", err)
	}
	callStore := &store.Store{Pool: store.NewPool(opened)}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the call's one-connection pool to come back, so the pool closes",
			callStore.Pool.Close)
	})
	conn, err := callStore.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("acquire the call's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	return callStore, pid
}

func oneConnectionDocs(t *testing.T, deps Deps) (*docs.Service, uint32) {
	t.Helper()
	callStore, pid := oneConnectionStore(t, deps)
	service := docs.New(docs.Deps{
		Store:    callStore,
		Events:   deps.Events,
		Identity: deps.Identity,
		Origins:  deps.Origins,
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown the command's document service: %v", err)
		}
	})
	return service, pid
}
