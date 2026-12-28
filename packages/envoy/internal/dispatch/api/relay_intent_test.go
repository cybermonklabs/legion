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
		name               string
		target             string
		takeover           time.Duration
		spoil              string
		spoilsOnceAnswered bool
		outage             bool
		relay              func(relay model.RelayFunc, intent model.DeliveryIntent) (model.IntentOutcome, error)
		answered           func(model.IntentOutcome, error) bool
		wants              string
		noSend             bool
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
			spoil:  unreadableRequester,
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
			name:     "a live session's listener failed its send and it records its retry",
			target:   "s2",
			outage:   true,
			relay:    relayed,
			answered: retried,
			wants:    "a retry",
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
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := stoppedAndLive(t)
			if row.outage {
				session := listener.sessions[row.target]
				session.outage = true
				listener.sessions[row.target] = session
			}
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
			spoil := func() {
				if _, err := database.Pool.Exec(context.Background(), row.spoil, message.ID); err != nil {
					t.Errorf("leave a value that no build decodes: %v", err)
				}
			}
			relay := served.background().RelayIntent
			switch {
			case row.spoilsOnceAnswered:
				relay = func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					answered := fence.OnAnswered
					fence.OnAnswered = func() {
						spoil()
						if answered != nil {
							answered()
						}
					}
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
