package api

import (
	"cmp"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARelayAnswerSaysWhetherItsListenerSendWasMade(t *testing.T) {
	t.Parallel()
	relayed := func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
		return relay(context.Background(), intent, model.NewSendTurn(nil), model.Fence{})
	}
	cancelledOnceAnswered := func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		return relay(ctx, intent, model.NewSendTurn(nil), model.Fence{OnAnswered: cancel})
	}
	cancelled := func(_ model.IntentOutcome, err error) bool { return errors.Is(err, context.Canceled) }
	retried := func(outcome model.IntentOutcome, err error) bool { return err == nil && outcome.Retry }
	settledSent := func(outcome model.IntentOutcome, err error) bool {
		return err == nil && outcome.Settled && outcome.State == model.IntentSent
	}
	settledFailed := func(outcome model.IntentOutcome, err error) bool {
		return err == nil && outcome.Settled && outcome.State == model.IntentFailed
	}
	const unreadableRequester = `update message_deliveries set requested_by = '5' where message_id = $1`
	for _, row := range []struct {
<<<<<<< tree19g
		name     string
		target   string
		takeover time.Duration
		before   string
		relay    func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error)
		answered func(model.IntentOutcome, error) bool
		wants    string
		noSend   bool
=======
		name               string
		target             string
		takeover           time.Duration
		spoil              string
		spoilsOnceAnswered bool
		relay              func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error)
		answered           func(model.IntentOutcome, error) bool
		wants              string
		noSend             bool
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
	}{
		{
			name:   "its first read fails before its turn",
			target: "ghost",
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return relay(ctx, intent, model.NewSendTurn(nil), model.Fence{})
			},
			answered: cancelled,
			wants:    "context.Canceled",
			noSend:   true,
		},
		{
			name:     "its target resolves to no live session and its write fails after its turn",
			target:   "ghost",
			relay:    cancelledOnceAnswered,
			answered: cancelled,
			wants:    "context.Canceled",
			noSend:   true,
		},
		{
			name:     "its target resolves to no live session and it records its retry",
			target:   "ghost",
			takeover: pastTheRun,
			relay:    relayed,
			answered: retried,
			wants:    "a retry",
			noSend:   true,
		},
		{
			name:   "its attempt cannot be read past its bound and it ends with no receipt",
			target: "s2",
<<<<<<< tree19g
			before: `update comment_deliveries set requested_by = '5' where comment_id = $1`,
=======
			spoil:  unreadableRequester,
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
				intent.PastBound = true
				return relayed(relay, intent)
			},
			answered: settledFailed,
			wants:    "the intent settled failed",
			noSend:   true,
		},
		{
			name:               "its attempt cannot be read once a live session's listener answered its send a day after its write",
			target:             "s2",
			spoil:              unreadableRequester,
			spoilsOnceAnswered: true,
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error) {
				intent.CreatedAt = intent.CreatedAt.Add(-model.IntentMaxRetryAge - time.Hour)
				return relayed(relay, intent)
			},
			answered: settledFailed,
			wants:    "the intent settled failed",
		},
		{
			name:     "its write fails once a live session's listener answered its send",
			target:   "s2",
			relay:    cancelledOnceAnswered,
			answered: cancelled,
			wants:    "context.Canceled",
		},
		{
			name:     "it settles once a live session's listener answered its send",
			target:   "s2",
			relay:    relayed,
			answered: settledSent,
			wants:    "the intent settled sent",
		},
		{
			name:   "it settles with the send of the intent an older build committed first on its attempt",
			target: "s2",
			before: `
				insert into delivery_intents (post_kind, post_id, target, attempt, event_owner, addressee, reason, delivery, connected_only, dedupe_id, created_at)
				select 'message', post_id, target, attempt, event_owner, addressee, reason, delivery, connected_only, dedupe_id, created_at - interval '1 second'
				from delivery_intents where post_id = $1::uuid`,
			relay:    relayed,
			answered: settledSent,
			wants:    "the intent settled sent",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := stoppedAndLive(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: cmp.Or(row.takeover, shortTakeoverWindow),
			})
			message := requireCreatedMessage(t, postAgentMessage(t, handler, row.target, map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("message %s's pending delivery intents = %+v (%v), want one", message.ID, intents, err)
			}
<<<<<<< tree19g
			if row.before != "" {
				if _, err := database.Pool.Exec(context.Background(), row.before, message.ID); err != nil {
					t.Fatalf("write what the relay finds: %v", err)
=======
			spoil := func() {
				if _, err := database.Pool.Exec(context.Background(), row.spoil, message.ID); err != nil {
					t.Errorf("leave a value that no build decodes: %v", err)
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
				}
			}
			relay := served.background().RelayIntent
			switch {
			case row.spoilsOnceAnswered:
				relay = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					fence.OnAnswered = spoil
					return served.background().RelayIntent(ctx, intent, turn, fence)
				}
			case row.spoil != "":
				spoil()
			}
			outcome, err := row.relay(relay, intents[0])
			if !row.answered(outcome, err) {
				t.Fatalf("the relay answered %+v, %v; want %s", outcome, err, row.wants)
			}
			if marked := errors.Is(err, model.ErrRelayUnsent) || outcome.Unsent; marked != row.noSend {
				t.Fatalf("the relay answered %+v, %v, saying it made no send: %t; want %t", outcome, err, marked, row.noSend)
			}
			wantSends := 1
			if row.noSend {
				wantSends = 0
			}
			if sends := listener.sentTo(row.target); len(sends) != wantSends {
				t.Fatalf("the listener took %d sends for %s, want %d", len(sends), row.target, wantSends)
			}
		})
	}
}
