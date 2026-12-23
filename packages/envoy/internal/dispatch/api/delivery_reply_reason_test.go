package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// cannotTellReply is the plugin's error reply of a Send whose arrival cannot be told
// (packages/claude-envoy/src/user-turn-router.ts, NATIVE_WRITE_UNKNOWN_REPLY).
const cannotTellReply = "Claude Code cannot tell whether this message reached the session. It may already have arrived, so it was not sent again. If you send it again, it may run twice."

func postAttemptReply(t *testing.T, world *writeReceiptWorld, version string, input map[string]any) (int, map[string]any) {
	t.Helper()
	input["actor"] = map[string]any{"kind": "session", "id": world.message.Deliveries[0].SessionID}
	input["attempt"] = 1
	path := fmt.Sprintf("/api/v1/messages/%s/reply", world.message.ID)
	if version == "v2" {
		path = fmt.Sprintf("/api/v2/messages/%s/replies", world.message.ID)
	}
	response := bearerRequest(t, world.handler, http.MethodPost, path, input)
	return response.Code, decodeBody[map[string]any](t, response)
}

func deliveryReceiptCount(t *testing.T, world *writeReceiptWorld) int {
	t.Helper()
	var count int
	if err := world.database.Pool.QueryRow(t.Context(), `select count(*) from events
		where type = 'message.delivery' and payload->>'message_id' = $1`, world.message.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// An error reply with reason transcript_unread ends only the session's wait: the attempt keeps
// its state, its pending receipt and its undecided_input hold, the answer and every read carry
// reply_reason, and only the first such reply appends a receipt, which a read at its time shows.
func TestATranscriptUnreadReplyKeepsTheAttemptAndItsHold(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			reportAttemptHeld(t, world, 1, "undecided_input")
			held := world.read(t)
			receipts := deliveryReceiptCount(t, world)
			code, answer := postAttemptReply(t, world, version, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"})
			if code != http.StatusOK || answer["reply_reason"] != "transcript_unread" || answer["state"] != "sent" ||
				answer["held_reason"] != "undecided_input" || answer["error"] != nil {
				t.Fatalf("transcript_unread reply answered %d %+v, want 200 the unsettled attempt with reply_reason", code, answer)
			}
			got := world.read(t)
			if got.State != model.DeliveryStateSent || got.Error != nil || deref(got.WriteReceipt) != "pending" ||
				deref(got.HeldReason) != "undecided_input" || got.HeldAt == nil || !got.HeldAt.Equal(*held.HeldAt) ||
				deref(got.ReplyReason) != "transcript_unread" || messageDeliverySettled(got) {
				t.Fatalf("stored attempt = %+v, want sent, pending, held undecided_input and reply_reason transcript_unread", got)
			}
			if shown := heldAttemptRead(t, world); shown["reply_reason"] != "transcript_unread" || shown["held_reason"] != "undecided_input" {
				t.Fatalf("message read = %+v", shown)
			}
			if after := deliveryReceiptCount(t, world); after != receipts+1 {
				t.Fatalf("receipts = %d, want one more than %d", after, receipts)
			}
			if code, again := postAttemptReply(t, world, version, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK || again["reply_reason"] != "transcript_unread" {
				t.Fatalf("repeat answered %d %+v", code, again)
			}
			if after := deliveryReceiptCount(t, world); after != receipts+1 {
				t.Fatalf("a repeat that changed nothing appended a receipt: %d, want %d", after, receipts+1)
			}
			var cut time.Time
			if err := world.database.Pool.QueryRow(t.Context(), `select created_at from events
				where type = 'message.delivery' and payload->>'message_id' = $1 and payload->>'reply_reason' = 'transcript_unread'`,
				world.message.ID).Scan(&cut); err != nil {
				t.Fatal(err)
			}
			rows, err := world.server.loadMessageDeliveries(asof.WithCut(t.Context(), asof.CutAt(cut)), world.database.Pool, []string{world.message.ID})
			if err != nil {
				t.Fatal(err)
			}
			if attempts := rows[world.message.ID]; len(attempts) != 1 || deref(attempts[0].ReplyReason) != "transcript_unread" ||
				deref(attempts[0].HeldReason) != "undecided_input" {
				t.Fatalf("attempt at the reply's receipt = %+v", attempts)
			}
		})
	}
}

// Without the reason, an error reply settles the attempt failed and clears its hold: the plugin's
// cannot-tell text alone, and a real host refusal (a `/` command the host refused), whether or not
// a transcript_unread reply came first.
func TestAnErrorReplyWithoutAReasonStillSettlesFailedAndClearsTheHold(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, error string
		unreadFirst bool
	}{
		{"the cannot-tell text alone", cannotTellReply, false},
		{"a host refusal", "Unknown command: /unknown-command", false},
		{"a host refusal after a transcript_unread reply", "Unknown command: /unknown-command", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			reportAttemptHeld(t, world, 1, "undecided_input")
			if row.unreadFirst {
				if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
					t.Fatalf("transcript_unread reply: %d %+v", code, answer)
				}
			}
			code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": row.error})
			if code != http.StatusOK || answer["state"] != "failed" || answer["reply_reason"] != nil {
				t.Fatalf("error reply answered %d %+v, want 200 the failed attempt with no reply_reason", code, answer)
			}
			if got := world.read(t); got.State != model.DeliveryStateFailed || deref(got.Error) != row.error ||
				got.HeldReason != nil || got.HeldAt != nil || got.ReplyReason != nil || !messageDeliverySettled(got) {
				t.Fatalf("stored attempt = %+v, want failed with the error, no hold and no reply_reason", got)
			}
		})
	}
}

// After a transcript_unread reply, the accept route's answers - a repeated accept and a recovery -
// read the attempt answered, as they read a failed one, so a plugin hands nothing over again. The
// held-report and written routes read the attempt unsettled.
func TestOnlyTheAcceptRouteAnswersACodedAttemptAnswered(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "undecided_input")
	if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
		t.Fatalf("transcript_unread reply: %d %+v", code, answer)
	}
	if again := world.accept(t, "required"); !again.Answered {
		t.Fatalf("a repeated accept answered %+v, want answered", again)
	}
	if recovered := world.accept(t, "recover"); !recovered.Answered {
		t.Fatalf("a recovery answered %+v, want answered", recovered)
	}
	held := bearerRequest(t, world.handler, http.MethodPost, fmt.Sprintf("/api/v1/messages/%s/deliveries/1/held-reports", world.message.ID), map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "held": true, "reason": "record_unsaved",
	})
	if held.Code != http.StatusOK || decodeBody[acceptedDelivery](t, held).Answered {
		t.Fatalf("a held report answered %d %s, want 200 not answered", held.Code, held.Body.String())
	}
	if got := world.read(t); deref(got.HeldReason) != "record_unsaved" {
		t.Fatalf("the coded attempt's hold took no report: %+v", got)
	}
	written := world.accept(t, "written")
	if written.Answered || deref(written.WriteReceipt) != "written" {
		t.Fatalf("the write receipt answered %+v, want it written and not answered", written)
	}
}

// A decided outcome comes after a transcript_unread reply as it would without it: the written
// receipt clears the hold and keeps the reply's reason beside it, which the view ranks below the
// receipt; Dispatch's own expiry keeps both the reason and the hold.
func TestATranscriptUnreadReplyStaysBesideALaterReceiptOrExpiry(t *testing.T) {
	t.Parallel()
	t.Run("written receipt", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		world.accept(t, "required")
		reportAttemptHeld(t, world, 1, "undecided_input")
		if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
			t.Fatalf("transcript_unread reply: %d %+v", code, answer)
		}
		world.accept(t, "written")
		if got := world.read(t); deref(got.WriteReceipt) != "written" || got.State != model.DeliveryStateSent ||
			got.HeldReason != nil || deref(got.ReplyReason) != "transcript_unread" {
			t.Fatalf("after the receipt = %+v, want written, no hold and the reply's reason kept", got)
		}
	})
	t.Run("expiry", func(t *testing.T) {
		t.Parallel()
		world := newWriteReceiptWorld(t)
		world.accept(t, "required")
		reportAttemptHeld(t, world, 1, "undecided_input")
		if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
			t.Fatalf("transcript_unread reply: %d %+v", code, answer)
		}
		// The deadline pass selects the attempt by its own predicate (pendingWriteReceiptSQL), which
		// a coded reply leaves unsettled, and finds its session gone.
		world.due(t)
		world.listener.Store(0)
		if _, err := world.server.writeReceiptPass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := world.read(t); got.State != model.DeliveryStateFailed || got.WriteReceiptExpiredAt == nil ||
			deref(got.HeldReason) != "undecided_input" || deref(got.ReplyReason) != "transcript_unread" {
			t.Fatalf("after the expiry = %+v, want expired with the hold and the reply's reason kept", got)
		}
	})
}

// After a transcript_unread reply, the session's own reply to the message, sent as `dispatch
// message` sends it, is stored as the attempt's answer. The conversation its person reads holds
// that reply under the message and names it as the attempt's reply_id, which the view reads as
// answered ahead of every other fact (attemptOutcome,
// packages/dispatch/web/src/features/conversation/attempt-outcome.ts), the cannot-tell's
// reply_reason included; the attempt reads sent, with no error, hold or reason left. Control: a
// reply route that stores the reply but leaves a coded attempt naming no reply and keeping its
// reason keeps the cannot-tell.
func TestTheSessionsReplyAfterATranscriptUnreadReplyAnswersTheAttempt(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "undecided_input")
	if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
		t.Fatalf("transcript_unread reply: %d %+v", code, answer)
	}
	const body = "The session's answer after all."
	answered := replyTo(t, world.handler, world.message.ID, body)
	if answered.Code != http.StatusCreated {
		t.Fatalf("the session's reply answered %d %s, want 201 a new reply", answered.Code, answered.Body.String())
	}
	reply := decodeBody[replyResponse](t, answered)
	if reply.Duplicate || reply.Body != body || reply.Author.Kind != "session" || reply.Author.ID != "s1" ||
		deref(reply.InReplyTo) != world.message.ID {
		t.Fatalf("the session's reply = %+v, want a new reply of session s1 to %s", reply, world.message.ID)
	}
	read := dispatchRequest(t, world.handler, http.MethodGet, "/api/v1/agents/s1/messages", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("alice's read of her conversation with s1: %d %s", read.Code, read.Body.String())
	}
	conversation := decodeBody[[]agentConversationRead](t, read)
	if len(conversation) != 1 || conversation[0].Message.ID != world.message.ID || len(conversation[0].Message.Deliveries) != 1 {
		t.Fatalf("alice's conversation with s1 = %+v, want the one Send with its one attempt", conversation)
	}
	if replies := conversation[0].Replies; len(replies) != 1 || replies[0].ID != reply.ID {
		t.Fatalf("the conversation's replies = %+v, want the session's reply %s alone", replies, reply.ID)
	}
	if attempt := conversation[0].Message.Deliveries[0]; deref(attempt.ReplyID) != reply.ID || attempt.State != model.DeliveryStateSent ||
		attempt.Error != nil || attempt.HeldReason != nil || attempt.ReplyReason != nil {
		t.Fatalf("the conversation's attempt = %+v, want it answered by %s: sent, with no error, hold or reply_reason", attempt, reply.ID)
	}
}

// A reason outside the one code, one with no error, and one beside a command outcome are 400
// INVALID_MESSAGE, and change nothing.
func TestAReplyReasonOutsideAnErrorReplyIsRefused(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "undecided_input")
	snapshot := func() string {
		var state string
		if err := world.database.Pool.QueryRow(t.Context(), `select jsonb_build_object(
			'delivery', (select to_jsonb(d) from message_deliveries d where message_id = $1),
			'events', (select count(*) from events))::text`, world.message.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	before := snapshot()
	for _, input := range []map[string]any{
		{"error": cannotTellReply, "reason": "superseded"},
		{"error": cannotTellReply, "reason": "legacy_unknown"},
		{"body": "Done.", "reason": "transcript_unread"},
		{"error": cannotTellReply, "reason": "transcript_unread", "command_outcome": "not_sent"},
	} {
		for _, version := range []string{"v1", "v2"} {
			if code, answer := postAttemptReply(t, world, version, input); code != http.StatusBadRequest || answer["code"] != "INVALID_MESSAGE" {
				t.Fatalf("%s %+v answered %d %+v, want 400 INVALID_MESSAGE", version, input, code, answer)
			}
			if after := snapshot(); after != before {
				t.Fatalf("refused %+v changed state:\nbefore: %s\nafter:  %s", input, before, after)
			}
		}
	}
}

// unreadDirectRepliesCTE writes the moved-Send reply into its SQL as a quoted literal, which a
// quote in the reply would end early.
func TestTheMovedReplyIsASQLLiteral(t *testing.T) {
	t.Parallel()
	if strings.Contains(contracts.MovedAcceptedSendReply, "'") {
		t.Fatalf("contracts.MovedAcceptedSendReply holds a quote, which unreadDirectRepliesCTE's literal cannot: %q", contracts.MovedAcceptedSendReply)
	}
}

// A session's moved-Send reply that its own cannot-tell reply replaced counts unread nowhere: the
// Agents page's New replies badge (unread_replies) and the conversation window's unread flag read
// one count (unreadDirectRepliesCTE), and the web app draws no such reply (shownReplies). Before the
// replacement the moved reply counts unread, as every session reply under a person's direct
// message does. Control: a count that takes every session reply under the message counts it after
// the replacement too.
func TestAReplacedMovedReplyCountsNoUnreadReply(t *testing.T) {
	t.Parallel()
	handler, _, root, reply, _ := directConversationFrom(t, "alice")
	if accepted := acceptDelivery(t, handler, root.ID, 1, "s1"); accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if moved := reply(contracts.MovedAcceptedSendReply); moved.Code != http.StatusCreated {
		t.Fatalf("the moved reply: status=%d body=%s", moved.Code, moved.Body.String())
	}
	before := unreadReplies(t, handler, "alice", "s1")
	if before.UnreadReplies != 1 || unreadRepliesShownInWindow(t, handler, "s1", before) != 1 {
		t.Fatalf("before the replacement: unread_replies = %d, want the moved reply counted once in the badge and the window", before.UnreadReplies)
	}
	told := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1,
		"error": cannotTellReply, "reason": "transcript_unread",
	})
	if told.Code != http.StatusOK {
		t.Fatalf("the cannot-tell reply: status=%d body=%s", told.Code, told.Body.String())
	}
	after := unreadReplies(t, handler, "alice", "s1")
	if after.UnreadReplies != 0 || unreadRepliesShownInWindow(t, handler, "s1", after) != 0 {
		t.Fatalf("after the replacement: unread_replies = %d, want no unread reply in the badge or the window", after.UnreadReplies)
	}
}

// replyThread is the conversation of world's message as its session reads it: the message, with
// its attempts, and every reply under it.
func replyThread(t *testing.T, world *writeReceiptWorld) (model.Message, []model.Message) {
	t.Helper()
	response := bearerRequest(t, world.handler, http.MethodGet, "/api/v1/messages/"+world.message.ID+"?session=s1", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read the conversation: %d %s", response.Code, response.Body.String())
	}
	read := decodeBody[struct {
		Message model.Message   `json:"message"`
		Replies []model.Message `json:"replies"`
	}](t, response)
	return read.Message, read.Replies
}

// The cannot-tell reply of the session that accepted a Send, sent after that session's own
// moved-Send reply, replaces it: the attempt names no reply and carries the reason, its receipt
// is appended once, and the same reply sent again changes nothing. The attempt keeps its state
// and its acceptance, the accept route reads it answered, so nothing is handed over again, and
// the moved reply stays a message of the conversation that no attempt names. Control: the route
// that answers every error after an answer with the stored reply keeps reply_id, stores no reason
// and appends no receipt.
func TestTheAcceptingSessionsCannotTellReplyReplacesItsOwnMovedReply(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			world := newWriteReceiptWorld(t)
			world.accept(t, "")
			code, first := postAttemptReply(t, world, version, map[string]any{"body": contracts.MovedAcceptedSendReply})
			if code != http.StatusCreated {
				t.Fatalf("the moved reply answered %d %+v, want 201", code, first)
			}
			moved, _ := first["id"].(string)
			receipts := deliveryReceiptCount(t, world)
			code, answer := postAttemptReply(t, world, version, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"})
			if code != http.StatusOK || answer["reply_reason"] != "transcript_unread" || answer["reply_id"] != nil ||
				answer["state"] != "sent" || answer["error"] != nil || answer["duplicate"] == true {
				t.Fatalf("the cannot-tell reply answered %d %+v, want 200 the attempt with reply_reason and no reply", code, answer)
			}
			got := world.read(t)
			if got.ReplyID != nil || deref(got.ReplyReason) != "transcript_unread" || got.State != model.DeliveryStateSent ||
				got.Error != nil || got.AcceptedAt == nil || got.WriteReceipt != nil || messageDeliverySettled(got) {
				t.Fatalf("stored attempt = %+v, want sent, accepted, no reply and reply_reason transcript_unread", got)
			}
			if after := deliveryReceiptCount(t, world); after != receipts+1 {
				t.Fatalf("receipts = %d, want one more than %d", after, receipts)
			}
			message, replies := replyThread(t, world)
			if len(message.Deliveries) != 1 || message.Deliveries[0].ReplyID != nil ||
				deref(message.Deliveries[0].ReplyReason) != "transcript_unread" {
				t.Fatalf("the conversation's attempt = %+v, want no reply and reply_reason transcript_unread", message.Deliveries)
			}
			if len(replies) != 1 || replies[0].ID != moved || replies[0].Body != contracts.MovedAcceptedSendReply {
				t.Fatalf("the conversation's replies = %+v, want the moved reply %s alone", replies, moved)
			}
			code, again := postAttemptReply(t, world, version, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"})
			if code != http.StatusOK || again["reply_reason"] != "transcript_unread" || again["reply_id"] != nil {
				t.Fatalf("the same reply again answered %d %+v, want 200 the attempt as it stands", code, again)
			}
			if after := deliveryReceiptCount(t, world); after != receipts+1 {
				t.Fatalf("the same reply again appended a receipt: %d, want %d", after, receipts+1)
			}
			if recovered := world.accept(t, "recover"); !recovered.Answered {
				t.Fatalf("a recovery answered %+v, want answered", recovered)
			}
		})
	}
}

// After any answer but the accepting session's own moved-Send reply, and after that reply for
// anything but its cannot-tell reply, an error is a retry of the answer: the stored reply answers
// it marked duplicate, the attempt keeps its reply and stores no reason, and no receipt is
// appended. A reason other than transcript_unread is refused as it always is.
func TestAnErrorAfterAnyOtherAnswerKeepsTheStoredReply(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, answer string
		reply        map[string]any
		code         int
	}{
		{"a cannot-tell reply after the session's other reply", "Shipped.", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}, http.StatusOK},
		{"an error without the reason after the moved reply", contracts.MovedAcceptedSendReply, map[string]any{"error": cannotTellReply}, http.StatusOK},
		{"a body after the moved reply", contracts.MovedAcceptedSendReply, map[string]any{"body": cannotTellReply}, http.StatusOK},
		{"another reason after the moved reply", contracts.MovedAcceptedSendReply, map[string]any{"error": cannotTellReply, "reason": "legacy_unknown"}, http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			world := newWriteReceiptWorld(t)
			world.accept(t, "")
			code, first := postAttemptReply(t, world, "v1", map[string]any{"body": row.answer})
			if code != http.StatusCreated {
				t.Fatalf("the first reply answered %d %+v, want 201", code, first)
			}
			stored, _ := first["id"].(string)
			receipts := deliveryReceiptCount(t, world)
			code, answer := postAttemptReply(t, world, "v1", row.reply)
			if code != row.code || code == http.StatusOK && (answer["id"] != stored || answer["duplicate"] != true) {
				t.Fatalf("%+v answered %d %+v, want %d and, where 200, the stored reply %s marked duplicate", row.reply, code, answer, row.code, stored)
			}
			if got := world.read(t); deref(got.ReplyID) != stored || got.ReplyReason != nil || got.State != model.DeliveryStateSent {
				t.Fatalf("stored attempt = %+v, want its reply %s kept and no reason", got, stored)
			}
			if after := deliveryReceiptCount(t, world); after != receipts {
				t.Fatalf("receipts = %d, want %d", after, receipts)
			}
		})
	}
}

// A moved-Send reply that names a session other than the one that accepted the attempt stays the
// attempt's answer when the accepting session sends its cannot-tell reply, and the accepting
// session's moved reply stays when another session that may answer the attempt, one that replaced
// the accepting session, sends that reply: either is answered with the stored reply.
func TestACannotTellReplyReplacesNoOtherSessionsMovedReply(t *testing.T) {
	t.Parallel()
	const replaced, successor = "ses_moved_a", "ses_moved_b"
	for _, row := range []struct{ name, mover, teller string }{
		{"a moved reply of the session that replaced the accepting one", successor, replaced},
		{"a cannot-tell reply of the session that replaced the accepting one", replaced, successor},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoleRouteReplies(t)
			message := rig.direct(t, replaced, "Which release carries the fix?")
			accepted := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries/1/accept",
				map[string]any{"actor": map[string]any{"kind": "session", "id": replaced}})
			if accepted.Code != http.StatusOK {
				t.Fatalf("accept as %s: %d %s", replaced, accepted.Code, accepted.Body.String())
			}
			rig.listener.replace(replaced, successor)
			moved := rig.replyMessage(t, message, row.mover, map[string]any{"body": contracts.MovedAcceptedSendReply}, false)
			if moved.Code != http.StatusCreated {
				t.Fatalf("the moved reply of %s: %d %s", row.mover, moved.Code, moved.Body.String())
			}
			stored := decodeBody[roleRouteMessageReply](t, moved)
			told := rig.replyMessage(t, message, row.teller, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}, false)
			if answer := decodeBody[roleRouteMessageReply](t, told); told.Code != http.StatusOK || answer.ID != stored.ID || !answer.Duplicate {
				t.Fatalf("the cannot-tell reply of %s answered %d %s, want 200 the stored reply %s marked duplicate", row.teller, told.Code, told.Body.String(), stored.ID)
			}
			if got := readMessageDelivery(t, rig.database, message.ID, 1); deref(got.ReplyID) != stored.ID || got.ReplyReason != nil {
				t.Fatalf("stored attempt = %+v, want its reply %s kept and no reason", got, stored.ID)
			}
		})
	}
}

// After a transcript_unread reply, the v2 state write of the attempt's acceptance, PUT
// .../deliveries/{attempt}/state, answers the coded attempt answered, as the v1 accept and the
// recovery do, so a plugin that writes its acceptance again hands nothing over again. Before the
// coded reply the same write answers the attempt unanswered.
func TestTheStateWriteAnswersACodedAttemptAnswered(t *testing.T) {
	t.Parallel()
	world := newWriteReceiptWorld(t)
	world.accept(t, "required")
	reportAttemptHeld(t, world, 1, "undecided_input")
	state := func() acceptedDelivery {
		t.Helper()
		response := bearerRequest(t, world.handler, http.MethodPut, fmt.Sprintf("/api/v2/messages/%s/deliveries/1/state", world.message.ID),
			map[string]any{"state": "accepted", "actor": map[string]any{"kind": "session", "id": world.message.Deliveries[0].SessionID}})
		if response.Code != http.StatusOK {
			t.Fatalf("the state write: %d %s", response.Code, response.Body.String())
		}
		return decodeBody[acceptedDelivery](t, response)
	}
	if before := state(); before.Answered {
		t.Fatalf("the state write before any reply answered %+v, want it unanswered", before)
	}
	if code, answer := postAttemptReply(t, world, "v1", map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
		t.Fatalf("transcript_unread reply: %d %+v", code, answer)
	}
	if accepted := world.accept(t, "required"); !accepted.Answered {
		t.Fatalf("the v1 accept after the coded reply answered %+v, want answered", accepted)
	}
	if after := state(); !after.Answered || deref(after.ReplyReason) != "transcript_unread" {
		t.Fatalf("the state write after the coded reply answered %+v, want answered with reply_reason transcript_unread", after)
	}
}

// A body reply after a transcript_unread reply moves the attempt: the reply route's settled test
// reads the coded attempt unsettled, so the body is stored as the attempt's reply, which settles
// it, clears its hold and drops the reason, as a reply does after no coded reply. A reply route
// that read the coded attempt settled would answer it as it stands and store nothing.
func TestABodyReplyAfterACodedReplyMovesTheAttempt(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			world := newWriteReceiptWorld(t)
			world.accept(t, "required")
			reportAttemptHeld(t, world, 1, "undecided_input")
			if code, answer := postAttemptReply(t, world, version, map[string]any{"error": cannotTellReply, "reason": "transcript_unread"}); code != http.StatusOK {
				t.Fatalf("transcript_unread reply: %d %+v", code, answer)
			}
			const body = "The session's answer after all."
			if code, answer := postAttemptReply(t, world, version, map[string]any{"body": body}); code != http.StatusCreated || answer["duplicate"] == true {
				t.Fatalf("the body reply answered %d %+v, want 201 a new reply", code, answer)
			}
			got := world.read(t)
			if got.ReplyID == nil || got.State != model.DeliveryStateSent || got.HeldReason != nil || got.HeldAt != nil ||
				got.ReplyReason != nil || !messageDeliverySettled(got) {
				t.Fatalf("stored attempt = %+v, want it answered by the reply, sent, with no hold and no reason", got)
			}
			var stored string
			if err := world.database.Pool.QueryRow(t.Context(), `select body from messages where id = $1`, *got.ReplyID).Scan(&stored); err != nil || stored != body {
				t.Fatalf("the attempt's reply %s holds %q (%v), want the body reply", *got.ReplyID, stored, err)
			}
		})
	}
}
