//go:build testhooks

package conversations_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/graphstore"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/outbox"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

// Each session a comment mentions replies to its own delivery the moment the comment has
// answered, because the comment's creation pinned each attempt of a session target to the session
// that target names, with no lookup. An attempt left unpinned - a role's - names nobody's delivery
// until the relay resolves it after the commit, so a reply before that is refused. Each case runs
// on a held clock, on which no timer of the server's fires, and checks that the comment answered
// with each attempt pinned before any session replies (requirePinnedAtCreation).
func TestMentionRepliesAddressEachDeliveredTarget(t *testing.T) {
	t.Parallel()
	t.Run("different sessions", func(t *testing.T) {
		const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]},` +
			`{"session_id":"s2","title":"reviewer","capabilities":["steer"]}]`
		clock := clocktest.Held()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
				apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s2":
				apitest.WriteSessionRecordAt(t, w, sessions, "s2", clock.Now())
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
				_, _ = w.Write([]byte(sessions))
			case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer listener.Close()
		handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention reply targets", "before")
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "Both reviewers need to answer.",
			"mentions": []map[string]any{{"target": "session:s1"}, {"target": "session:s2"}},
		}))
		requirePinnedAtCreation(t, database, comment, map[string]string{"session:s1": "s1", "session:s2": "s2"})
		for _, target := range []string{"session:s1", "session:s2"} {
			sessionID := target[len("session:"):]
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
				"actor": map[string]any{"kind": "session", "id": sessionID}, "target": target, "attempt": 1,
				"body": "Reply from " + sessionID,
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("%s reply: status=%d body=%s", target, response.Code, response.Body.String())
			}
		}
	})

	t.Run("role and direct mention share a session", func(t *testing.T) {
		const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
		clock := clocktest.Held()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
				apitest.WriteSessionRecordAt(t, w, sessions, "s1", clock.Now())
			case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
				_, _ = w.Write([]byte(sessions))
			case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/reviewer":
				_, _ = w.Write([]byte(`{"role":"reviewer","holder":"s1","title":"planner","capabilities":["steer"]}`))
			case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
				_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer listener.Close()
		handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
		issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Same-session mention reply targets", "before")
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "One session received two mention targets.",
			"mentions": []map[string]any{{"target": "role:reviewer"}, {"target": "session:s1"}},
		}))
		requirePinnedAtCreation(t, database, comment, map[string]string{"role:reviewer": "s1", "session:s1": "s1"})
		for _, target := range []string{"role:reviewer", "session:s1"} {
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
				"actor": map[string]any{"kind": "session", "id": "s1"}, "target": target, "attempt": 1,
				"body": "Reply for " + target,
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("%s reply: status=%d body=%s", target, response.Code, response.Body.String())
			}
		}
	})
}

func requirePinnedAtCreation(t *testing.T, database *store.Store, comment apitest.MentionedCommentRead, sessions map[string]string) {
	t.Helper()
	if len(comment.Deliveries) != len(sessions) {
		t.Fatalf("the comment answered %d attempts, want one per mention (%v)", len(comment.Deliveries), sessions)
	}
	settled := testserver.SettledCommentDeliveries(t, database, comment.ID)
	pinned := make(map[string]string, len(settled))
	for _, delivery := range settled {
		pinned[delivery.Target] = core.DerefForTest(delivery.SessionID)
	}
	if len(settled) != len(sessions) || !maps.Equal(pinned, sessions) {
		t.Fatalf("the comment's attempts settled pinned to %v (%d attempts), want one per mention pinned to %v",
			pinned, len(settled), sessions)
	}
}

// A retry's attempt row is opened before anything is resolved, so what names the session that
// attempt is being sent to is the send itself rather than the comment that created the mention.
// The mentioned session answers the frame from inside that send, exactly as it does on the
// attempt the comment's creation opened; an attempt row that named nobody would refuse its own
// recipient's reply, and the attempt would carry no receipt at all. The server's clock is held,
// so the listener client's window on the retry's send never ends while the session's reply is
// written from inside it: that send answers only once the reply is done, however long it takes.
// Nothing here meets a take-over's failure, so no timer of the server's has to fire. The reply's
// receipt is the attempt's receipt, so the reply names it on the Retry's intent, and the Retry,
// which waits for that intent's outcome, answers the session the attempt reached and that receipt.
func TestReplyDuringAMentionRetrySendStillRecordsTheDeliveryReceipt(t *testing.T) {
	t.Parallel()
	var handler http.Handler
	answerTheSend := false
	replies := []int{}
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			if answerTheSend {
				var request struct {
					Payload string `json:"payload"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Errorf("decode mention send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				var frame struct {
					Delivery struct {
						Attempt   int    `json:"attempt"`
						CommentID string `json:"comment_id"`
						Target    string `json:"target"`
					} `json:"delivery"`
				}
				if err := json.Unmarshal([]byte(request.Payload), &frame); err != nil {
					t.Errorf("decode mention delivery frame: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+frame.Delivery.CommentID+"/replies", map[string]any{
					"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": frame.Delivery.Attempt,
					"target": frame.Delivery.Target, "body": "Answered before the retry's send returned.",
				})
				replies = append(replies, reply.Code)
			}
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	var served *api.ServerForTest
	var database *store.Store
	handler, database, _, served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Relay: true, Clock: clocktest.Held()})
	api.ServerDepsForTest(served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: database}, ids)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention retry answered mid-send", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The first send goes unanswered.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.SettledCommentDeliveries(t, database, comment.ID)

	answerTheSend = true
	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/deliveries", map[string]any{
		"delivery": "steer",
	}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry the mention: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[apitest.CommentDeliveryRead](t, retry); attempt.Attempt != 2 {
		t.Fatalf("the retry took attempt %d, want a second attempt beside the first", attempt.Attempt)
	}
	if len(replies) != 1 || replies[0] != http.StatusCreated {
		t.Fatalf("the session's reply from inside the retry's send = %v, want exactly one 201", replies)
	}
	row := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2)
	if !strings.HasPrefix(row, "sent//") || strings.HasPrefix(row, "sent///") {
		t.Fatalf("attempt 2 = %q, want the reply recorded against a sent attempt", row)
	}
	if receipts := apitest.CommentDeliveryReceipts(t, database, comment.ID, "session:s1", 2); receipts != row {
		t.Fatalf("comment.delivery events for attempt 2 = %q, want the one receipt %q the answered row owes", receipts, row)
	}
	var receipt, named int64
	if err := database.Pool.QueryRow(context.Background(), `
		select e.id, coalesce(i.receipt_event_id, 0)
		from events e
		join delivery_intents i
		  on i.post_kind = 'comment' and i.post_id::text = $1 and i.target = 'session:s1' and i.attempt = 2
		where e.type = 'comment.delivery' and e.payload ->> 'comment_id' = $1
		  and e.payload ->> 'target' = 'session:s1' and (e.payload ->> 'attempt')::int = 2
	`, comment.ID).Scan(&receipt, &named); err != nil {
		t.Fatalf("read attempt 2's receipt and the receipt its intent names: %v", err)
	}
	if named != receipt {
		t.Fatalf("attempt 2's intent names receipt %d, want the reply's receipt %d", named, receipt)
	}
	audience := apitest.DecodeBody[struct {
		Recipients model.WriteRecipients `json:"write_recipients"`
	}](t, retry).Recipients
	if !audience.Known || len(audience.EventIDs) != 1 || audience.EventIDs[0] != receipt || len(audience.Items) != 1 ||
		audience.Items[0].Kind != "session" || audience.Items[0].ID != "s1" || len(audience.Items[0].Attempts) != 1 ||
		audience.Items[0].Attempts[0].Attempt != 2 || audience.Items[0].Attempts[0].State != model.DeliveryStateSent {
		t.Fatalf("the Retry's write_recipients = %+v, want s1 reached by sent attempt 2 through receipt %d", audience, receipt)
	}
}

// A sender that dies between its send and its settle leaves the attempt pending, and the session
// that frame reached has to be able to answer it still: the row names that session before the
// send, so the answer is accepted whether or not the sender ever comes back. The answer moves the
// attempt out of pending and appends the receipt the sender that died never did, and the reply is
// not refused for the life of the comment.
//
// A client that gives up strands no attempt, since a request's own send outlives its connection. So
// the row a dead sender leaves is written here directly, and nothing in this process sends attempt
// 2: the listener takes the one send of the comment's creation, which the row checks once the
// session has answered.
func TestASessionAnswersAnAttemptStrandedBetweenItsSendAndItsSettle(t *testing.T) {
	t.Parallel()
	var sends atomic.Int32
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer listener.Close()
	handler, database := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mention stranded after its send", "before")
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "The retry's sender will not come back.", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	testserver.SettledCommentDeliveries(t, database, comment.ID)

	if _, err := database.Pool.Exec(context.Background(), `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at)
		values ($1, 'session:s1', 2, 'steer', 's1', 'pending', now())
	`, comment.ID); err != nil {
		t.Fatalf("strand attempt 2: %v", err)
	}
	if stranded := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2); stranded != "pending///s1" {
		t.Fatalf("attempt 2 = %q, want it left pending, naming the session its frame reached", stranded)
	}

	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2,
		"target": "session:s1", "body": "It arrived before that sender died.",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("the recipient's reply to the stranded attempt: status=%d body=%s", reply.Code, reply.Body.String())
	}
	if row := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2); !strings.HasPrefix(row, "sent//") || strings.HasPrefix(row, "sent///") {
		t.Fatalf("attempt 2 = %q, want the answer recorded against it", row)
	}
	if sent := sends.Load(); sent != 1 {
		t.Fatalf("the listener took %d sends, want the comment's one: attempt 2's answer was accepted with no send of it", sent)
	}
}

func TestAReplyToAMentionBetweenTwoTriesLeavesOneDeliveryLine(t *testing.T) {
	t.Parallel()
	const session, target = "dropping", "session:dropping"
	for _, row := range answeredPosts {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{})
			if row.sends > 0 {
				listener.AddSession(session, apitest.FakeSession{Title: "deployer", Capabilities: []string{"steer"}, DropsSends: true})
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				EnvoyURL: listener.Url, Clock: clocktest.Held(), TakeoverWindow: row.takeover(),
			})
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A mention answered between two tries", "before")
			comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
				"body": "Can you pick up the deploy?", "mentions": []map[string]any{{"target": target}},
			}))
			row.relayPastTheAnswer(t, handler, database, served, comment.ID, "/api/v1/comments/"+comment.ID+"/reply",
				map[string]any{"actor": map[string]any{"kind": "session", "id": session}, "target": target})

			attempt, replied := apitest.CommentAttemptRow(t, database, comment.ID, target, 1), row.answer == "body"
			if read := strings.Split(attempt, "/"); len(read) != 4 || read[0] != row.state || (read[2] != "") != replied || read[3] != session {
				t.Fatalf("attempt 1 = %q, want it %s to %s, with a reply: %t", attempt, row.state, session, replied)
			}
			want := strings.Join(slices.Repeat([]string{attempt}, row.lines), " | ")
			if receipts := apitest.CommentDeliveryReceipts(t, database, comment.ID, target, 1); receipts != want {
				t.Fatalf("comment.delivery events for attempt 1 = %q, want %q; another sender claimed the attempt: %t", receipts, want, row.taken)
			}
			if sent := listener.SentTo(session); len(sent) != row.sends {
				t.Fatalf("the listener took %d sends, want %d", len(sent), row.sends)
			}
		})
	}
}

// A settle that reaches a session the store holds no node of makes that node, in the batch that
// appends its receipt and under that receipt (graphstore.QueueReached over graphstore.LatestEvent,
// settleRelayIntent): the node row's source_event is the
// receipt's id, and so is that of each of its two base attribute tuples, since no tuple may be
// updated to learn its cause afterwards. The receipt is read off the event log, never off the node
// row, so each comparison is with the event the settle appended and not with the write itself, and
// this server runs no outbox, whose record of the same receipt would state the node too.
func TestASettledDeliveryStatesTheSessionNodeUnderItsReceipt(t *testing.T) {
	t.Parallel()
	const mentioned, targeted = "settle-states-a-mentioned-session", "settle-states-a-targeted-session"
	listener := apitest.NewQueueingListener(t, map[string]apitest.FakeSession{
		mentioned: {Title: "a mentioned session", Capabilities: apitest.QueuedModes},
		targeted:  {Title: "a targeted session", Capabilities: apitest.QueuedModes},
	})
	handler, database := testserver.NewTargetedMessageHandler(t, listener.Url)
	issue := apitest.CreateInteractionIssue(t, handler, "SETTLE", "A settle states its session", "before")

	t.Run("comment mention", func(t *testing.T) {
		apitest.RequireNoSessionNode(t, database, mentioned, "a session no write has reached")
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body":     "Look at this when you can.",
			"mentions": []map[string]string{{"target": "session:" + mentioned}},
		}))
		attempts := testserver.SettledCommentDeliveries(t, database, comment.ID)
		if len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent ||
			attempts[0].SessionID == nil || *attempts[0].SessionID != mentioned {
			t.Fatalf("the mention's settled attempts = %#v, want one sent attempt pinned to %s", attempts, mentioned)
		}
		receipt := settleReceipt(t, database, "comment.delivery", "comment_id", comment.ID)
		requireSessionStatedUnder(t, database, mentioned, receipt)
	})

	t.Run("targeted message", func(t *testing.T) {
		apitest.RequireNoSessionNode(t, database, targeted, "a session no write has reached")
		created := apitest.PostAgentMessage(t, handler, targeted, map[string]any{"body": "Status?", "delivery": "aside"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("direct message to %s: status=%d body=%s", targeted, created.Code, created.Body.String())
		}
		message := apitest.DecodeBody[model.Message](t, created)
		attempts := testwait.Until(t, fmt.Sprintf("message %s's attempt to settle", message.ID), func() ([]model.MessageDelivery, bool) {
			attempts := testserver.MessageAttempts(t, database, message.ID)
			return attempts, len(attempts) != 1 || attempts[0].State != model.DeliveryStatePending
		})
		if len(attempts) != 1 ||
			attempts[0].State != model.DeliveryStateSent || attempts[0].SessionID != targeted {
			t.Fatalf("the message's attempts = %#v, want one sent attempt pinned to %s", attempts, targeted)
		}
		receipt := settleReceipt(t, database, "message.delivery", "message_id", message.ID)
		requireSessionStatedUnder(t, database, targeted, receipt)
		var named, own string
		if err := database.Pool.QueryRow(t.Context(), `select e.payload ->> 'target', m.target from events e join messages m on m.id::text = e.payload ->> 'message_id' where e.id = $1`,
			receipt).Scan(&named, &own); err != nil || named != own {
			t.Errorf("the receipt names the target %q (%v), want the message's own %q: the key fill finds the author of an error by it", named, err, own)
		}
	})
}

func settleReceipt(t *testing.T, database *store.Store, eventType, field, id string) int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id from events where type = $1 and payload ->> $2 = $3 order by id`, eventType, field, id)
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	receipts, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the %s receipts of %s: %v", eventType, id, err)
	}
	if len(receipts) != 1 {
		t.Fatalf("the log holds the %s receipts %v of %s, want the one its settle appended", eventType, receipts, id)
	}
	return receipts[0]
}

func requireSessionStatedUnder(t *testing.T, database *store.Store, session string, receipt int64) {
	t.Helper()
	ctx := context.Background()
	node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, database.Pool, graphstore.KindSession, session)
	if err != nil || !held {
		t.Fatalf("the store holds a node of %s after the settle: %t (err %v), want the one the settle made", session, held, err)
	}
	if node.SourceEvent != receipt {
		t.Errorf("the node row of %s names source_event %d, want the settle's receipt %d", session, node.SourceEvent, receipt)
	}
	for _, attribute := range []string{graphstore.AttributeVisibility, graphstore.AttributeState} {
		rows, err := database.Pool.Query(ctx, `
			select source_event from graph_tuples
			where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4
			order by seq
		`, graphstore.KindSession, session, attribute, graphstore.KindValue)
		if err != nil {
			t.Fatalf("read the %s tuples of %s: %v", attribute, session, err)
		}
		causes, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the %s tuples of %s: %v", attribute, session, err)
		}
		if len(causes) != 1 || causes[0] != receipt {
			t.Errorf("%s states %s under the source_event %v, want exactly one tuple under the settle's receipt %d",
				session, attribute, causes, receipt)
		}
	}
}

var repliedPosts = []struct{ kind, table, id string }{
	{"comment", "comment_deliveries", "comment_id"},
	{"message", "message_deliveries", "message_id"},
}

// During a roll the relay of a release that writes no receipt with the reply can still hold the send that
// the reply answers. It settles the intent once its send returns, and writes the receipt where the attempt
// has a reply and still carries the claim that it took.
func TestTheReceiptOfAReplyStaysTheOnlyOneWhenAnEarlierReleaseSettlesItsSend(t *testing.T) {
	t.Parallel()
	for _, post := range repliedPosts {
		t.Run(post.kind, func(t *testing.T) {
			t.Parallel()
			var handler http.Handler
			var database *store.Store
			settled := make(chan struct{}, 2)
			listener := newAnsweringListener(t, func(postID, target string, attempt int) {
				if code := replyTo(t, handler, post.kind, postID, target, attempt); code != http.StatusCreated {
					t.Errorf("reply from inside the send: status=%d, want 201", code)
				}
				writesReceipt, err := settleAsAnEarlierRelease(t.Context(), database, post.table, post.id, postID)
				if err != nil {
					t.Errorf("settle the send as an earlier release does: %v", err)
				}
				if writesReceipt {
					t.Errorf("the earlier release finds its claim on the answered attempt, so it writes a second receipt")
				}
				settled <- struct{}{}
			})
			handler, database = testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
			id := postTo(t, handler, post.kind, "Answered before the send returned")
			testwait.Receive(t, "the earlier release to settle the send", settled)
			intents := testserver.AwaitIntentsSettled(t, database, id)
			if len(settled) != 0 || len(intents) != 1 || intents[0].State != model.IntentSent {
				t.Fatalf("the earlier release settled %d sends and the intents read %+v, want one intent, sent", 1+len(settled), intents)
			}
			if receipts := sentReceipts(t, database, post.kind, id); receipts != 1 {
				t.Errorf("the answered attempt has %d receipts, want the reply's one", receipts)
			}
		})
	}
}

func TestAReplyToADeliveredAttemptLeavesItsClaimAndItsReceipt(t *testing.T) {
	t.Parallel()
	for _, post := range repliedPosts {
		t.Run(post.kind, func(t *testing.T) {
			t.Parallel()
			listener := newAnsweringListener(t, func(string, string, int) {})
			handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clocktest.Held())
			id := postTo(t, handler, post.kind, "Answered after the send returned")
			testserver.AwaitIntentsSettled(t, database, id)
			if _, err := database.Pool.Exec(t.Context(),
				`update `+post.table+` set claimed_at = timestamptz '2026-01-02 03:04:05Z' where `+post.id+` = $1 and state = 'sent'`, id,
			); err != nil {
				t.Fatalf("put a claim on the delivered attempt: %v", err)
			}
			if code := replyTo(t, handler, post.kind, id, "session:s1", 1); code != http.StatusCreated {
				t.Fatalf("reply to the delivered attempt: status=%d, want 201", code)
			}
			var answered, kept bool
			if err := database.Pool.QueryRow(t.Context(), `
				select reply_id is not null, claimed_at is not distinct from timestamptz '2026-01-02 03:04:05Z'
				from `+post.table+` where `+post.id+` = $1
			`, id).Scan(&answered, &kept); err != nil {
				t.Fatalf("read the answered attempt: %v", err)
			}
			if receipts := sentReceipts(t, database, post.kind, id); !answered || !kept || receipts != 1 {
				t.Errorf("answered=%v, claim kept=%v, %d receipts; want the reply on the attempt, its claim as it was and the send's one receipt",
					answered, kept, receipts)
			}
		})
	}
}

func newAnsweringListener(t *testing.T, sent func(postID, target string, attempt int)) *httptest.Server {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			apitest.WriteSessionRecord(t, w, sessions, "s1")
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				Payload string `json:"payload"`
			}
			var frame struct {
				Event struct {
					Payload struct {
						ID string `json:"id"`
					} `json:"payload"`
				} `json:"event"`
				Delivery struct {
					Attempt   int    `json:"attempt"`
					CommentID string `json:"comment_id"`
					Target    string `json:"target"`
				} `json:"delivery"`
			}
			if err := errors.Join(json.NewDecoder(r.Body).Decode(&request), json.Unmarshal([]byte(request.Payload), &frame)); err != nil {
				t.Errorf("decode the send: %v", err)
			}
			sent(cmp.Or(frame.Delivery.CommentID, frame.Event.Payload.ID), frame.Delivery.Target, frame.Delivery.Attempt)
			_, _ = w.Write([]byte(`{"event_id":"sent-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(listener.Close)
	return listener
}

func postTo(t *testing.T, handler http.Handler, kind, title string) string {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "before")
	if kind == "comment" {
		return apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
			"body": "Answer this.", "mentions": []map[string]any{{"target": "session:s1"}},
		})).ID
	}
	return apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Answer this.", "target": "session:s1", "delivery": "steer",
	}, "alice").ID
}

func replyTo(t *testing.T, handler http.Handler, kind, postID, target string, attempt int) int {
	t.Helper()
	input := map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": attempt, "body": "Answered.",
	}
	if kind == "comment" {
		input["target"] = target
	}
	return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/"+kind+"s/"+postID+"/replies", input).Code
}

// settleAsAnEarlierRelease ends the pending intent of postID with the statements of a relay that knows no
// receipt written with the reply, and answers whether that relay writes one.
func settleAsAnEarlierRelease(ctx context.Context, database *store.Store, table, id, postID string) (writesReceipt bool, err error) {
	var intent, state string
	if err := database.Pool.QueryRow(ctx, `
		select i.id, d.state, d.reply_id is not null and d.claimed_at is not distinct from i.claimed_at
		from delivery_intents i join `+table+` d on d.`+id+` = i.post_id and d.attempt = i.attempt
		where i.post_id = $1 and i.state = 'pending' and i.claimed_at is not null
	`, postID).Scan(&intent, &state, &writesReceipt); err != nil {
		return false, fmt.Errorf("read the attempt that the send is of: %w", err)
	}
	_, err = database.Pool.Exec(ctx, `
		update delivery_intents
		set state = $2, last_error = null, settled_at = now(), next_attempt_at = null, receipt_event_id = null
		where id = $1 and state = 'pending'
	`, intent, state)
	return writesReceipt, err
}

func sentReceipts(t *testing.T, database *store.Store, kind, postID string) (receipts int) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from events where type = $1 and payload ->> $2 = $3 and payload ->> 'state' = 'sent'
	`, kind+".delivery", kind+"_id", postID).Scan(&receipts); err != nil {
		t.Fatalf("read the receipts of %s %s: %v", kind, postID, err)
	}
	return receipts
}
