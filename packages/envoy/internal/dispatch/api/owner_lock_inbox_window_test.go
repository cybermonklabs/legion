package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type inboxWindow struct {
	handler              http.Handler
	database             *store.Store
	deps                 Deps
	left, right          string
	rightIssue, rightAsk string
	agent, reply         string
	through              string
	after                int64
}

func newInboxWindow(t *testing.T, away bool) inboxWindow {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{
		envoyURL: itemRowSessionListener(t, "btw").URL, inboxStatementBound: pastTheRun,
	})
	window := inboxWindow{handler: handler, database: database, deps: deps}
	leftIssue := createInteractionIssue(t, handler, "LEFT", "Marks on the left", "A spec").Key
	window.rightIssue = createInteractionIssue(t, handler, "RIGHT", "Marks on the right", "A spec").Key
	window.left = seedUnreadThread(t, handler, "/api/v1/issues/"+leftIssue+"/comments", "Ready on the left?")
	window.right = seedUnreadThread(t, handler, "/api/v1/issues/"+window.rightIssue+"/comments", "Ready on the right?")
	window.rightAsk = createAnswerListAsk(t, handler, window.rightIssue, "Which way?").ID
	root, reply := agentThread(t, handler, "btw", "Deploy is tonight.", "Noted.")
	window.agent, window.reply = root.ID, reply.ID
	if away {
		dismissRows(t, handler, database, "alice", window.rows()...)
	}
	awaitSettledDocuments(t, database)
	window.through = databaseNow(t, database.Pool).UTC().Format(time.RFC3339Nano)
	window.after = lastEventID(t, database)
	return window
}

func (w inboxWindow) rows() []string {
	return append(dismissRowIDs([]string{w.left, w.right}), inboxDismissAgentPrefix+w.agent)
}

func (w inboxWindow) read() map[string]any { return map[string]any{"read_through": w.through} }

func markItem(kind, id string, mark map[string]any) map[string]any {
	mark["kind"], mark["id"] = kind, id
	return mark
}

type inboxWrite struct {
	name      string
	away      bool
	dismisses bool
	leftOnly  bool
	agent     bool
	perThread bool
	beside    bool
	send      func(t *testing.T, w inboxWindow) (method, target string, body map[string]any)
}

func (w inboxWindow) dismiss(t *testing.T, thread string) map[string]any {
	t.Helper()
	return map[string]any{"dismissed": true, "version": threadRowWrites(t, w.database, "alice", thread).version}
}

func patchItems(items ...map[string]any) (string, string, map[string]any) {
	return http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": items}
}

var inboxWrites = []inboxWrite{
	{name: "mark all read", agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/read", w.read()
	}},
	{name: "a dismissal of named rows", dismisses: true, agent: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", dismissBody(t, w.database, "alice", w.rows())
	}},
	{name: "a restore of named rows", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"threads": w.rows(), "restore": true}
	}},
	{name: "a dismissal through a time", dismisses: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": w.through}
	}},
	{name: "a restore through a time", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": w.through, "restore": true}
	}},
	{name: "one thread's read mark", leftOnly: true, perThread: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, w.read()
	}},
	{name: "one thread's dismissal", leftOnly: true, dismisses: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, w.dismiss(t, w.left)
	}},
	{name: "one thread's restore", away: true, leftOnly: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return http.MethodPatch, "/api/v2/me/marks/thread/" + w.left, map[string]any{"dismissed": false}
	}},
	{name: "items that read", perThread: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.read()), markItem("thread", w.right, w.read()))
	}},
	{name: "items that dismiss", dismisses: true, agent: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("thread", w.right, w.dismiss(t, w.right)),
			markItem("message", w.agent, map[string]any{"dismissed": true, "newest_reply": w.reply, "unread_replies": []string{w.reply}}))
	}},
	{name: "items that restore", away: true, agent: true, send: func(_ *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, map[string]any{"dismissed": false}), markItem("thread", w.right, map[string]any{"dismissed": false}),
			markItem("message", w.agent, map[string]any{"dismissed": false}))
	}},
	{name: "an item that dismisses beside an issue mark", dismisses: true, leftOnly: true, beside: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("issue", w.rightIssue, map[string]any{"pinned": true}))
	}},
	{name: "an item that dismisses beside an ask snooze", dismisses: true, leftOnly: true, beside: true, send: func(t *testing.T, w inboxWindow) (string, string, map[string]any) {
		return patchItems(markItem("thread", w.left, w.dismiss(t, w.left)), markItem("ask", w.rightAsk, map[string]any{
			"snoozed_until": databaseNow(t, w.database.Pool).Add(time.Hour).UTC().Format(time.RFC3339),
		}))
	}},
}

func (w inboxWindow) lockedWrite(t *testing.T, write inboxWrite, project string, moved ...string) lockedItemWrite {
	t.Helper()
	served, handler, pid := oneConnectionServerOn(t, w.deps, w.deps.Store.Pool.Config())
	served.inboxStatementBound = pastTheRun
	method, target, body := write.send(t, w)
	var answer *httptest.ResponseRecorder
	return lockedItemWrite{
		database: w.database,
		owner:    store.ProjectOwner(project),
		pid:      pid,
		writes:   "the caller's marks",
		call: func() string {
			answer = dispatchRequest(t, handler, method, target, body, "alice")
			return fmt.Sprintf("status=%d body=%s", answer.Code, answer.Body.String())
		},
		wrote: func(t *testing.T) { w.requireMoved(t, write, answer, moved...) },
	}
}

func (w inboxWindow) requireMoved(t *testing.T, write inboxWrite, answer *httptest.ResponseRecorder, moved ...string) {
	t.Helper()
	if answer.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200", write.name, answer.Code, answer.Body.String())
	}
	want := []string{}
	for _, thread := range moved {
		state := threadStates(t, w.database, "alice", []string{thread})[thread]
		if (state.dismissedAt != nil) != write.dismisses || state.unread {
			t.Errorf("%s left thread %s in the state %+v", write.name, thread, state)
		}
		project, named := map[string]string{w.left: "LEFT", w.right: "RIGHT"}[thread], ""
		if write.perThread {
			named = thread
		}
		want = append(want, "user_thread_state.updated "+project+" "+named)
	}
	changed := len(moved)
	if write.agent {
		changed++
		want = append(want, "user_agent_state.updated s1 ")
		if at := agentThreadDismissal(t, w.database, "alice", w.agent); (at != nil) != write.dismisses {
			t.Errorf("%s left the Agent thread dismissed at %v", write.name, at)
		}
		if read := countRows(t, w.database, `select count(*) from user_agent_reply_read where login = 'alice' and reply_id = $1`, w.reply); read != 1 {
			t.Errorf("%s left the Agent reply with %d read marks, want 1", write.name, read)
		}
	}
	if write.beside {
		changed++
		want = append(want, "user_state.updated RIGHT ")
	}
	if single := write.leftOnly && !write.beside; !single {
		counts := decodeBody[struct{ Marked, Dismissed, Updated int }](t, answer)
		if got := counts.Marked + counts.Dismissed + counts.Updated; got != changed {
			t.Errorf("%s answered that it changed %d marks, want %d", write.name, got, changed)
		}
	}
	rows, err := w.database.Pool.Query(context.Background(), `
		select type || ' ' || coalesce(project_key, payload->>'session_id') || ' ' || coalesce(payload->>'thread_id', '')
		from events where id > $1 and type like 'user\_%'
	`, w.after)
	if err != nil {
		t.Fatalf("read the marks' events: %v", err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the marks' events: %v", err)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s appended the events %q, want %q", write.name, got, want)
	}
}

func (w inboxWindow) moves(write inboxWrite) []string {
	if write.leftOnly {
		return []string{w.left}
	}
	return []string{w.left, w.right}
}

func TestEveryInboxMarkWaitsForEachProjectOfItsEventsHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	for _, write := range inboxWrites {
		projects := []string{"LEFT", "RIGHT"}
		if write.leftOnly && !write.beside {
			projects = projects[:1]
		}
		for _, project := range projects {
			t.Run(write.name+" held on "+project, func(t *testing.T) {
				t.Parallel()
				window := newInboxWindow(t, write.away)
				holdWriterBehindOwnerLock(t, write.name, window.lockedWrite(t, write, project, window.moves(write)...))
			})
		}
	}
}

func TestAnInboxMarkLeavesARowThatReachesAnotherProjectWhileItWaits(t *testing.T) {
	t.Parallel()
	const show, hide = `update user_threads set login = 'alice' where login = 'away' and thread_id = $1`,
		`update user_threads set login = 'away' where login = 'alice' and thread_id = $1`
	for _, write := range inboxWrites {
		if write.beside {
			continue
		}
		for _, change := range []string{"inserted", "moved"} {
			if write.leftOnly && change == "inserted" {
				continue
			}
			t.Run(write.name+" beside a row "+change, func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				window := newInboxWindow(t, write.away)
				late, moved := window.right, []string{window.left}
				if change == "moved" {
					late, moved = window.left, nil
				}
				marks := window.lockedWrite(t, write, "LEFT", moved...)
				seedExec(t, window.database, "RIGHT's thread away from alice", hide, window.right)
				left := beginGateHold(t, window.database, "LEFT's owner")
				if err := store.LockOwner(ctx, left.tx, marks.owner); err != nil {
					t.Fatalf("hold LEFT's owner lock: %v", err)
				}
				answered := make(chan string, 1)
				go func() { answered <- marks.call() }()
				if answer, early := storetest.WaitForQueuedBehind(t, left.tx, marks.pid, answered); early {
					t.Fatalf("%s answered %s before it waited for LEFT", write.name, answer)
				}
				if holdsTransactionID(t, left.tx, marks.pid) {
					t.Fatalf("%s waits for LEFT with a transaction id already open", write.name)
				}
				if change == "moved" {
					seedExec(t, window.database, "LEFT's thread in RIGHT",
						`update user_threads set project_key = 'RIGHT', issue_key = $2 where login = 'alice' and thread_id = $1`, late, window.rightIssue)
				} else {
					seedExec(t, window.database, "RIGHT's thread back with alice", show, late)
				}
				before := threadStates(t, window.database, "alice", []string{late})
				right := holdGateRow(t, window.database, "the row in RIGHT",
					`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, late)
				if err := store.LockOwner(ctx, right.tx, store.ProjectOwner("RIGHT")); err != nil {
					t.Fatalf("hold RIGHT's owner lock: %v", err)
				}
				left.release()
				if _, ended := storetest.WaitForQueuedBehind(t, right.tx, marks.pid, answered); !ended {
					t.Fatalf("%s waits for a row or a project that it did not find before it took its locks", write.name)
				}
				right.release()
				if after := threadStates(t, window.database, "alice", []string{late}); !reflect.DeepEqual(after, before) {
					t.Errorf("%s changed the row that reached RIGHT: %+v, want %+v", write.name, after, before)
				}
				marks.wrote(t)
			})
		}
	}
}

func TestAnInboxPressThatMeetsTheEarlierLockOrderLeavesNothingAndLandsWhenRepeated(t *testing.T) {
	t.Parallel()
	for _, write := range inboxWrites[:3] {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			window := newInboxWindow(t, write.away)
			crossEarlierLockOrder(t, window.lockedWrite(t, write, "LEFT", window.moves(write)...),
				`select 1 from user_threads where login = 'alice' and thread_id = $1 for no key update`, window.left)
		})
	}
}
