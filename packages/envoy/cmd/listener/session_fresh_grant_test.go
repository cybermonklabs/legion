package main

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/refusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAFreshRegistrationRefusedTheSelectionReadAnswersNoGrant(t *testing.T) {
	// Not parallel: its row of a refused read sets an environment variable of the whole process
	seed, public := testnats.User(t)
	stream := "KV_" + consumernames.SessionBucket
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.MSG.GET."+stream, "$JS.API.DIRECT.GET."+stream+".>")
	ctx := context.Background()
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bustest.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	register := func(t *testing.T, sessionID string) (*deliveryRefusal, sessionDeliveryOutcome) {
		t.Helper()
		client, err := bus.ConnectOwningStream([]string{uri}, bus.WithConsumerNames(consumernames.ModeFresh))
		if err != nil {
			t.Fatalf("connect the listener's client: %v", err)
		}
		t.Cleanup(client.Close)
		delivery, err := connectSessionDelivery([]string{uri}, bus.SessionConsumerInactiveThreshold, client, logging.NewWithWriter("test", io.Discard), heldClient(t, bus.WithConsumerNames(consumernames.ModeFresh))...)
		if err != nil {
			t.Fatalf("open the session-consumer connection: %v", err)
		}
		t.Cleanup(delivery.close)
		delivery.registrationCallBudget = testwait.Remaining(t, testwait.Margin())
		if !delivery.consumers.Fresh() {
			t.Fatal("the session-consumer connection did not take the listener client's fresh mode")
		}
		outcome, refusal, unlock := delivery.consumerFor(ctx, nil, listenerwire.SubscribeRequest{
			SessionID: sessionID,
			Delivery:  &listenerwire.SubscribeDelivery{Consumer: true},
		}, store.InterestPlan{Topics: []string{contracts.LegacyAgentSubject(sessionID)}}, nil, sessionAsked{})
		unlock()
		return refusal, outcome
	}

	t.Run("control: a granted read", func(t *testing.T) {
		refusal, outcome := register(t, "ses_granted_read")
		if refusal != nil {
			t.Fatalf("a registration whose user may read the bucket was refused %d %s: %s", refusal.status, refusal.Reason, refusal.Error)
		}
		if outcome.answer == nil || outcome.answer.Mode != deliveryModeConsumer {
			t.Fatalf("the granted registration answered %+v, want consumer delivery", outcome.answer)
		}
	})
	t.Run("a refused read", func(t *testing.T) {
		t.Setenv("NATS_NKEY_SEED", seed)
		refused, _ := register(t, "ses_refused_read")
		if refused == nil || refused.status != http.StatusServiceUnavailable || refused.Reason != refusal.NoGrant {
			t.Fatalf("a registration whose user may not read the bucket answered %+v, want 503 %s", refused, refusal.NoGrant)
		}
	})
}
