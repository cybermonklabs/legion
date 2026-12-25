package api

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARelayAnswerSaysWhetherItsListenerSendWasMade(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		relay  func(relay model.RelayFunc, intent model.DeliveryIntent) error
		noSend bool
	}{
		{
			name: "its first read fails before its turn",
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) error {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				_, err := relay(ctx, intent, model.NewSendTurn(nil), model.Fence{})
				return err
			},
			noSend: true,
		},
		{
			name: "its write fails once the listener answered its send",
			relay: func(relay model.RelayFunc, intent model.DeliveryIntent) error {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				_, err := relay(ctx, intent, model.NewSendTurn(nil), model.Fence{OnAnswered: cancel})
				return err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener := stoppedAndLive(t)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.url, clock: clocktest.Held(), takeoverWindow: shortTakeoverWindow,
			})
			message := requireCreatedMessage(t, postAgentMessage(t, handler, "ghost", map[string]any{
				"body": "Can you pick up the deploy?", "delivery": "steer",
			}, "alice"))
			intents, err := readDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, message.ID)
			if err != nil || len(intents) != 1 {
				t.Fatalf("message %s's pending delivery intents = %+v (%v), want one", message.ID, intents, err)
			}
			err = row.relay(served.background().RelayIntent, intents[0])
			if !errors.Is(err, context.Canceled) || errors.Is(err, model.ErrRelayUnsent) != row.noSend {
				t.Fatalf("the relay answered %v; want context.Canceled, marked %v with no send made: %t", err, model.ErrRelayUnsent, row.noSend)
			}
		})
	}
}
