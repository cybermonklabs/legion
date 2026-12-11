package api

// The own writes of own_dismiss_test.go that wait for the issue's owner lock: a reply another
// writer commits while the person's own write waits, and the times a waiting decline writes. They
// take the fixture own_dismiss_test.go declares (ownDismissFixture).

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAnOwnWriteLeavesAReplyThatCommittedWhileItWaitedUnread(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "OWNW", "A reply while the writer waits", "A spec")
	f := &ownDismissFixture{handler: handler, database: database, issue: issue.Key}

	run := func(t *testing.T, threadID string, request *http.Request, status int, insertReply string) {
		t.Helper()
		ctx := t.Context()
		callHandler, callPID := oneConnectionHandler(t, deps)
		hold := beginGateHold(t, database, "the issue's owner lock")
		if err := store.LockOwner(ctx, hold.tx, store.IssueOwner(issue.Key)); err != nil {
			t.Fatalf("hold the issue's owner lock: %v", err)
		}

		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			response := httptest.NewRecorder()
			callHandler.ServeHTTP(response, request.WithContext(ctx))
			answered <- response
		}()
		if response, early := storetest.WaitForQueuedBehind(t, hold.tx, callPID, answered); early {
			t.Fatalf("the own write answered before it waited on the owner lock: status=%d body=%s",
				response.Code, response.Body.String())
		}

		// As in TestAReplyThatWaitedForTheOwnerRowIsTheNewest, write the other reply
		// directly: its API route would queue on the same owner lock. Its insert and
		// trigger commit before the caller gets the lock, but take a later timestamp.
		var replyID string
		var replyAt time.Time
		if err := database.Pool.QueryRow(ctx, insertReply, issue.Key, threadID).Scan(&replyID, &replyAt); err != nil {
			t.Fatalf("commit bob's reply while alice waits: %v", err)
		}
		hold.release()
		requireOwnWriteStatus(t, awaitResponse(t, answered), status)

		requireNoOwnDismissal(t, f, ownWrite{person: "alice", rootID: threadID})
		row := replyRow(t, getMyReplies(t, handler, "alice", "?kind=reply&state=inbox"), threadID)
		if !row.Unread || row.UnreadCount != 1 || row.Reply.ID != replyID ||
			row.ReadThrough == nil || !replyAt.After(*row.ReadThrough) {
			t.Errorf("Inbox thread %s: reply=%s unread=%t unread_count=%d read_through=%v; want one unread reply %s at %v",
				threadID, row.Reply.ID, row.Unread, row.UnreadCount, row.ReadThrough, replyID, replyAt)
		}
	}

	t.Run("answer", func(t *testing.T) {
		ask := f.createAsk(t, "bob", "v1")
		createThreadComment(t, handler, issue.Key, map[string]any{"body": "I am checking.", "ask_id": ask.ID}, "alice")
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"selected": []string{"Ship"}}, "alice")
		run(t, ask.ID, request, http.StatusOK, `
			insert into comments (issue_key, author, body, ask_id)
			values ($1, '{"kind":"user","id":"bob"}', 'The smoke test passed.', $2)
			returning id::text, created_at`)
	})
	t.Run("decline", func(t *testing.T) {
		ask := f.createAsk(t, "bob", "v1")
		createThreadComment(t, handler, issue.Key, map[string]any{"body": "I am checking.", "ask_id": ask.ID}, "alice")
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/decline",
			map[string]any{"note": "Not mine to answer."}, "alice")
		run(t, ask.ID, request, http.StatusOK, `
			insert into comments (issue_key, author, body, ask_id)
			values ($1, '{"kind":"user","id":"bob"}', 'The smoke test passed.', $2)
			returning id::text, created_at`)
	})
	t.Run("issue message reply", func(t *testing.T) {
		path := "/api/v1/issues/" + issue.Key + "/messages"
		root := ownDismissMessage(t, handler, path, map[string]any{"body": "Is the deploy window open?"}, "alice")
		request := newDispatchRequest(t, http.MethodPost, path,
			map[string]any{"body": "I am checking.", "in_reply_to": root.ID}, "alice")
		run(t, root.ID, request, http.StatusCreated, `
			insert into messages (issue_key, author, body, in_reply_to)
			values ($1, '{"kind":"user","id":"bob"}', 'It closes at six.', $2)
			returning id::text, created_at`)
	})
}

// A decline is dated by its own transaction's now(), as an answer is: the database's clock, which
// its ask.resolved event's created_at shares and the dismissal it writes for the person who
// declined takes too. The decline holds the issue's owner before its transaction begins, so that
// time comes after it waited here for the lock the test holds. The person's read mark moves only to
// the database's time the decline read before that wait, which is earlier than the database's
// clock read while the decline waited, and earlier than the decline's own time.
func TestAWaitingOwnDeclineIsDatedByItsTransactionAndMarksReadOnlyToBeforeItsWait(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "OWNK", "A decline that waits", "A spec")
	assignIssue(t, handler, issue.Key, "bob")
	f := &ownDismissFixture{handler: handler, database: database, issue: issue.Key}
	ask := f.createAsk(t, "bob", "v1")
	f.seedAskWithReaderThread(t, issue.Key, ask.ID)

	ctx := t.Context()
	callHandler, callPID := oneConnectionHandler(t, deps)
	hold := beginGateHold(t, database, "the issue's owner lock")
	if err := store.LockOwner(ctx, hold.tx, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/decline",
		map[string]any{"note": "Not mine to answer."}, "alice")
	declined := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request.WithContext(ctx))
		declined <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, hold.tx, callPID, declined); early {
		t.Fatalf("the decline answered before it waited on the owner lock: status=%d body=%s",
			response.Code, response.Body.String())
	}
	var waiting time.Time
	if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&waiting); err != nil {
		t.Fatalf("read the database's clock while the decline waits: %v", err)
	}
	hold.release()
	requireOwnWriteStatus(t, awaitResponse(t, declined), http.StatusOK)

	resolved := readBlockAsk(t, handler, ask.ID)
	if resolved.Resolution == nil || resolved.Resolution.Kind != model.AskResolutionDeclined {
		t.Fatalf("ask %s = state %q resolution %#v, want alice's decline", ask.ID, resolved.State, resolved.Resolution)
	}
	declinedAt := resolved.Resolution.At
	var resolvedEvent time.Time
	if err := database.Pool.QueryRow(ctx, `
		select created_at from events where issue_key = $1 and type = 'ask.resolved' and payload->>'id' = $2
	`, issue.Key, ask.ID).Scan(&resolvedEvent); err != nil {
		t.Fatalf("read the decline's ask.resolved event: %v", err)
	}
	if !declinedAt.Equal(resolvedEvent) {
		t.Errorf("the decline's time = %s, its ask.resolved event's created_at = %s, want its transaction's one time",
			declinedAt.Format(time.RFC3339Nano), resolvedEvent.Format(time.RFC3339Nano))
	}
	if !declinedAt.After(waiting) {
		t.Errorf("the decline's time = %s, want a time after %s, the database's clock while the decline waited",
			declinedAt.Format(time.RFC3339Nano), waiting.Format(time.RFC3339Nano))
	}
	var dismissedAt, readThrough *time.Time
	if err := database.Pool.QueryRow(ctx, `
		select dismissed_at, read_through from user_threads where login = 'alice' and thread_id = $1::uuid
	`, ask.ID).Scan(&dismissedAt, &readThrough); err != nil {
		t.Fatalf("read alice's row of the ask's thread: %v", err)
	}
	if dismissedAt == nil || !dismissedAt.Equal(declinedAt) {
		t.Errorf("alice's dismissal = %v, want the decline's time %s", dismissedAt, declinedAt.Format(time.RFC3339Nano))
	}
	if readThrough == nil || !readThrough.Before(waiting) {
		t.Errorf("alice's read mark = %v, want a time before %s, the database's clock while the decline waited",
			readThrough, waiting.Format(time.RFC3339Nano))
	}
	if readThrough == nil || !readThrough.Before(declinedAt) {
		t.Errorf("alice's read mark = %v, want a time before the decline's %s", readThrough, declinedAt.Format(time.RFC3339Nano))
	}
}
