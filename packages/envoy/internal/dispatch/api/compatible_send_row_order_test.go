package api

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func claimedMessageRetry(t *testing.T, served *server, intent model.DeliveryIntent) *messageRelay {
	t.Helper()
	ctx := testwait.Context(t)
	relay := &messageRelay{s: served, intent: intent}
	if found, err := relay.load(ctx); err != nil || !found {
		t.Fatalf("load the message of the Retry: found %t, %v", found, err)
	}
	state, err := relay.inspectAndClaim(ctx)
	if err != nil {
		t.Fatalf("claim the message Retry: %v", err)
	}
	if state.done || state.passedOver || state.heldByOther || state.refuseReason != "" || !relay.marked {
		t.Fatalf("the claim of the message Retry answered %+v, marked %t, want a marked attempt to send", state, relay.marked)
	}
	return relay
}

func TestAMessageRelaysWriteOfItsCommentAttemptWaitsForARenewal(t *testing.T) {
	t.Parallel()
	rig := enterPostAttemptRig(t, storetest.OpenRelease1Mapping(t))
	const target, messageAttempt = "session:s-beta", 3
	moved := movedMessages(t, rig, "session:s-alpha")[0]
	for _, row := range []struct {
		name  string
		tried bool
		write func(ctx context.Context, relay *messageRelay) error
		want  string
	}{
		{"the first try's version of the text", false, func(ctx context.Context, relay *messageRelay) error {
			_, err := relay.s.recordFirstTry(ctx, relay.schema, relay.send)
			return err
		}, "versioned true, retry number none, unknown false"},
		{"the undo of a first try", true, func(ctx context.Context, relay *messageRelay) error {
			return relay.undoStopped(ctx)
		}, "versioned false, retry number none, unknown false"},
		{"an unknown result", true, func(ctx context.Context, relay *messageRelay) error {
			return relay.recordUnknownResult(ctx)
		}, "versioned true, retry number none, unknown true"},
		{"the number of a Retry", true, func(ctx context.Context, relay *messageRelay) error {
			firstText := markTuple("dispatch-comment:v1:", `["%s","%s",%d,"%s",""]`, relay.intent.PostID, target, 1, "steer")
			again, err := relay.numbered(ctx, resolvedDelivery{}, sendOutcome{heldEventID: firstText})
			if err == nil && again == nil {
				return errors.New("the relay has no numbered send")
			}
			return err
		}, "versioned true, retry number 2, unknown false"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			reply := movedReply(t, rig, moved, "steer", "session:s-alpha", target)
			failFirstAttempts(t, rig, reply, 2)
			editBody(t, rig, reply, "Can you take the third part?")
			execRows(t, rig.database, 1, `delete from comment_mentions where comment_id = $1 and target = 'session:s-alpha'`, reply)
			if attempt := pressRetry(t, rig, messagePath, reply, "steer"); attempt != messageAttempt {
				t.Fatalf("the message Retry answered attempt %d, want %d", attempt, messageAttempt)
			}
			intents, err := readDeliveryIntents(ctx, rig.database.Pool, `post_id = $1 and post_kind = 'message' and state = 'pending'`, reply)
			if err != nil || len(intents) != 1 {
				t.Fatalf("read the Retry's intent: %d rows, %v", len(intents), err)
			}
			deps := rig.served.deps
			writes, pid := oneConnectionStoreOn(t, deps.Store.Pool.Config())
			deps.Store = writes
			relay := claimedMessageRetry(t, directServer(deps), intents[0])
			if row.tried {
				if relay.send, err = relay.s.recordFirstTry(ctx, relay.schema, relay.send); err != nil {
					t.Fatalf("store the first try: %v", err)
				}
			}

			renewal, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the renewal: %v", err)
			}
			testcleanup.Add(t, func() { _ = renewal.Rollback(context.Background()) })
			if _, err := store.EnterPostAttemptWrite(ctx, renewal, nil); err != nil {
				t.Fatalf("enter the renewal: %v", err)
			}
			if err := lockMessageAttemptTx(ctx, renewal, reply, messageAttempt); err != nil {
				t.Fatalf("hold the message's row as a renewal does: %v", err)
			}
			written := make(chan error, 1)
			go func() { written <- row.write(ctx, relay) }()
			if err, early := storetest.WaitForQueuedBehind(t, renewal, pid, written); early {
				t.Fatalf("the write answered %v without waiting for the renewal", err)
			}
			pending := pendingMessageDelivery{attemptClaim: attemptClaim{attempt: messageAttempt}}
			if held, err := renewMessageIntentClaimTx(ctx, renewal, reply, intents[0].ID, &pending); err != nil || !held {
				t.Fatalf("the renewal beside the waiting write: held %t, %v", held, err)
			}
			if err := renewal.Commit(ctx); err != nil {
				t.Fatalf("commit the renewal: %v", err)
			}
			if err := testwait.Receive(t, "the write once the renewal has committed", written); err != nil {
				t.Fatalf("the write beside the renewal: %v", err)
			}
			if got := readText(t, rig.database, `
				select format('versioned %s, retry number %s, unknown %s', coalesce(text_version_set, false)::text,
				              coalesce(retry_number::text, 'none'), coalesce(unknown_result, false)::text)
				from comment_deliveries where comment_id = $1 and target = $2 and attempt = 2 and post_attempt = $3
			`, reply, target, messageAttempt); got != row.want {
				t.Errorf("after both the attempt stores %q, want %q", got, row.want)
			}
		})
	}
}
