package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type senderRow struct {
	table, post string
}

var (
	messageRelayRow = senderRow{table: "message_deliveries", post: "message_id"}
	commentRelayRow = senderRow{table: "comment_deliveries", post: "comment_id"}
)

func (row senderRow) hold(ctx context.Context, tx pgx.Tx, post string, attempt int) error {
	if _, err := store.EnterPostAttemptWrite(ctx, tx, nil); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `select 1 from `+row.table+` where `+row.post+` = $1 and attempt = $2 for update`, post, attempt)
	return err
}

func (row senderRow) renew(ctx context.Context, tx pgx.Tx, post string, attempt int) error {
	tag, err := tx.Exec(ctx, `
		update `+row.table+` set claimed_at = now() where `+row.post+` = $1 and attempt = $2 and state = 'pending'
	`, post, attempt)
	if err == nil && tag.RowsAffected() != 1 {
		return fmt.Errorf("renewed %d claims, want one", tag.RowsAffected())
	}
	return err
}

func stopPost(served *server, session, post string) *httptest.ResponseRecorder {
	ctx := context.Background()
	press := &pressTime{done: make(chan struct{})}
	close(press.done)
	stopped := httptest.NewRecorder()
	err := served.deps.Store.Pool.QueryRow(ctx, stopPressTimeQuery).Scan(&press.at)
	if err == nil {
		_, _, err = served.recordWithdrawals(ctx, model.Actor{Kind: "user", ID: "alice"}, session, "turn", []string{post}, press)
	}
	if err != nil {
		stopped.Code = http.StatusInternalServerError
		stopped.Body.WriteString(err.Error())
	}
	return stopped
}

func TestARoutesWriteOfAPairedAttemptWaitsForItsSender(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target = "session:s-beta"
	direct := enterPostAttemptDirectMessage(t, rig)
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	storetest.CarryRelease1Posts(t, rig.database, direct)

	mentioned := func(t *testing.T) string { return movedReply(t, rig, moved, "steer", target) }
	lapsed := func(t *testing.T) string {
		post := mentioned(t)
		lapseAttempt(t, rig.database, post, target, 1)
		return post
	}
	retried := func(t *testing.T) string {
		post := mentioned(t)
		failFirstAttempts(t, rig, post, 1)
		if attempt := pressRetry(t, rig, messagePath, post, "steer"); attempt != 2 {
			t.Fatalf("the message Retry answered attempt %d, want 2", attempt)
		}
		return post
	}
	paired := func(t *testing.T) string {
		post := lapsed(t)
		if attempt := pressRetry(t, rig, messagePath, post, "steer"); attempt != 1 {
			t.Fatalf("the message Retry took attempt %d, want the lapsed attempt 1", attempt)
		}
		return post
	}
	release1Direct := func(t *testing.T) string {
		execRows(t, rig.database, 1, `
			insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee,
			                              reason, delivery, connected_only, dedupe_id, claimed_at)
			select 'comment', post_id, target, attempt, event_id, event_owner, event_seq, addressee,
			       'mention', delivery, connected_only, dedupe_id, claimed_at
			from delivery_intents where post_id = $1 and post_kind = 'message' and state = 'pending'
		`, direct)
		return direct
	}
	answer := func(route string, attempt int, member, text string) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
			return bearerRequest(t, handler, http.MethodPost, "/api/v1/"+route+"/"+post+"/reply", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s-beta"}, "attempt": attempt, member: text,
			})
		}
	}
	remove := func(route string) func(*testing.T, http.Handler, string) *httptest.ResponseRecorder {
		return func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
			return dispatchRequest(t, handler, http.MethodDelete, "/api/v1/"+route+"/"+post, nil, "alice")
		}
	}
	const sent, refused = target + "/1=1 steer sent", target + "/1=1 steer failed: I cannot take it."
	const deleted = target + "/1=1 steer failed: " + endedByThePostsDelete
	for _, row := range []struct {
		name    string
		sender  senderRow
		attempt int
		post    func(*testing.T) string
		send    func(*testing.T, http.Handler, string) *httptest.ResponseRecorder
		status  int
		want    []string
	}{
		{"an accept of a direct post that release 1 sends", commentRelayRow, 1, release1Direct,
			func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return acceptDelivery(t, handler, post, 1, "s-alpha")
			}, http.StatusOK, []string{"session:s-alpha/1=1 steer pending"}},
		{"a comment reply to a message Retry", messageRelayRow, 2, retried, answer(commentPath, 2, "body", "I took it."),
			http.StatusCreated, []string{target + "/1=1 steer failed: refused", target + "/2=2 steer sent"}},
		{"a comment error to a message Retry", messageRelayRow, 2, retried, answer(commentPath, 2, "error", "I cannot take it."),
			http.StatusOK, []string{target + "/1=1 steer failed: refused", target + "/2=2 steer failed: I cannot take it."}},
		{"a comment delete of a pair", messageRelayRow, 1, paired, remove(commentPath), http.StatusOK, []string{deleted}},
		{"a message delete of a pair", messageRelayRow, 1, paired, remove(messagePath), http.StatusOK, []string{deleted}},
		{"a comment reply to a mention", commentRelayRow, 1, mentioned, answer(commentPath, 1, "body", "I took it."),
			http.StatusCreated, []string{sent}},
		{"a message reply to a mention", commentRelayRow, 1, mentioned, answer(messagePath, 1, "body", "I took it."),
			http.StatusCreated, []string{sent}},
		{"a message error to a mention", commentRelayRow, 1, mentioned, answer(messagePath, 1, "error", "I cannot take it."),
			http.StatusOK, []string{refused}},
		{"a message delete of a mention", commentRelayRow, 1, mentioned, remove(messagePath), http.StatusOK, []string{deleted}},
		{"a message Retry of a lapsed mention", commentRelayRow, 1, lapsed,
			func(t *testing.T, handler http.Handler, post string) *httptest.ResponseRecorder {
				return enterPostAttemptMessageRetry(t, handler, post, "steer")
			}, http.StatusCreated, []string{target + "/1=1 steer pending", target + "/2=2 steer pending"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			post := row.post(t)
			handler, pid := oneConnectionHandler(t, rig.served.deps)
			requireWaitForSender(t, rig, row.sender, post, row.attempt, pid, row.status,
				func() *httptest.ResponseRecorder { return row.send(t, handler, post) })
			requireMovedAttempts(t, "after both", rig.database, post, row.want...)
		})
	}

	t.Run("a Stop of a mention", func(t *testing.T) {
		post := mentioned(t)
		execRows(t, rig.database, 1, `update comment_deliveries set session_id = 's-beta' where comment_id = $1`, post)
		deps := rig.served.deps
		stopping, pid := oneConnectionStoreOn(t, deps.Store.Pool.Config())
		deps.Store = stopping
		served := directServer(deps)
		requireWaitForSender(t, rig, commentRelayRow, post, 1, pid, http.StatusOK, func() *httptest.ResponseRecorder {
			return stopPost(served, "s-beta", post)
		})
		if got := readText(t, rig.database, `
			select format('comment %s, message %s', (c.withdrawn_at is not null)::text, (m.withdrawn_at is not null)::text)
			from comment_deliveries c join message_deliveries m on m.message_id = c.comment_id and m.attempt = c.post_attempt
			where c.comment_id = $1
		`, post); got != "comment true, message true" {
			t.Errorf("after both the attempt's two sides are withdrawn as %q, want both", got)
		}
	})
}

func requireWaitForSender(
	t *testing.T, rig *inventoryRig, sender senderRow, post string, attempt int, pid uint32, status int,
	send func() *httptest.ResponseRecorder,
) {
	t.Helper()
	ctx := testwait.Context(t)
	renewal, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the sender's renewal: %v", err)
	}
	testcleanup.Add(t, func() { _ = renewal.Rollback(context.Background()) })
	if err := sender.hold(ctx, renewal, post, attempt); err != nil {
		t.Fatalf("hold the row that the sender takes first: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- send() }()
	if response, early := storetest.WaitForQueuedBehind(t, renewal, pid, answered); early {
		t.Fatalf("the route answered %d %s without waiting for the sender", response.Code, response.Body.String())
	}
	if err := sender.renew(ctx, renewal, post, attempt); err != nil {
		t.Fatalf("the sender's renewal beside the waiting route: %v", err)
	}
	if err := renewal.Commit(ctx); err != nil {
		t.Fatalf("commit the sender's renewal: %v", err)
	}
	if response := awaitResponse(t, answered); response.Code != status {
		t.Fatalf("the route beside the renewal answered %d %s, want %d", response.Code, response.Body.String(), status)
	}
}
