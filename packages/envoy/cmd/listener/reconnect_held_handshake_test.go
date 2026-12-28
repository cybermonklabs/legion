package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func TestAPublishWhoseBudgetEndsDuringAHeldReconnectHandshakeIsAnsweredAtItsBudget(t *testing.T) {
	t.Parallel()
	hold := testnats.StartHandshakeHold(t, testnats.URL(t))
	relay := startListenerRelay(t, hold.URL())
	fake := clocktest.New(time.Unix(0, 0))
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), bus.WithPublishAcknowledgementClock(fake), bus.WithPromptReconnect())
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay and the handshake hold: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	deps := budgetRouteDeps(t, client, fake)
	t.Cleanup(hold.Restore)
	t.Cleanup(hold.Release)
	handler := publishHandler(deps, logging.New("test"))
	request := func() *http.Request {
		return postJSON("/v1/messages/publish", sendBody(map[string]any{"topic": "notifications.team.example-team", "source": "agent", "message": "is the bus there?"}))
	}
	if control := testwait.Receive(t, "the control publish before the freeze to answer", routeAnswer(t, handler, request())); control.Code != http.StatusOK {
		t.Fatalf("control: the publish with the bus answering: status %d, body %s; want 200", control.Code, control.Body.String())
	}

	relay.arm("\r\n", 1)
	budgetEnd := fake.Now().Add(sendRequestBudget)
	answered := routeAnswer(t, handler, request())
	fake.AwaitArmedAt(t, "the publish's request budget", budgetEnd)
	testwait.Receive(t, "the relay to swallow the publish's stream request", relay.swallowed)
	relay.arm("\r\n", 0)
	conn := client.Connection()
	hold.HoldReconnectUntilEnded(t, conn)

	answers := hold.AnswersWithinAttempt(t, conn, "the publish whose budget ended during the held handshake", func() error {
		fake.Set(budgetEnd)
		recorder := <-answered
		if recorder.Code != http.StatusServiceUnavailable {
			return fmt.Errorf("status %d, body %s; want 503", recorder.Code, recorder.Body.String())
		}
		var refusal listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
			return fmt.Errorf("decode the refusal %s: %w", recorder.Body.String(), err)
		}
		if !strings.HasPrefix(refusal.Error, busUnansweredPrefix) {
			return fmt.Errorf("the refusal reads %q, want it to begin %q", refusal.Error, busUnansweredPrefix)
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			return fmt.Errorf("Retry-After = %q, want 1", got)
		}
		t.Logf("the publish whose budget ended during the held handshake: 503: %s", refusal.Error)
		return nil
	})
	if answers[0] != nil {
		t.Fatalf("the publish whose budget ended during the held handshake: %v", answers[0])
	}

	hold.Release()
	if control := testwait.Receive(t, "the control publish once the hold is released to answer", routeAnswer(t, handler, request())); control.Code != http.StatusOK {
		t.Fatalf("control: the publish once the hold is released: status %d, body %s; want 200", control.Code, control.Body.String())
	}
}
