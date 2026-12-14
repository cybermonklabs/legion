package api

import (
	"fmt"
	"net/http"
	"testing"
	"time"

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

// Without the reason, an error reply settles the attempt failed and clears its hold, as it did
// before reasons: the plugin's cannot-tell text alone, and a real host refusal (a `/` command the
// host refused), whether or not a transcript_unread reply came first.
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
// held-report and written routes answer as they did before reasons: the attempt is not settled.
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
