package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// A publish whose budget ends while nats.go reconnects to a server that takes the connection and
// does not answer its handshake is answered its named 503 at that end, inside the client's attempt
// (contracts.ListenerCallTimeout), as the comment on sendRequestBudget says. The tester found the
// defect on the real binary: under a nats-server frozen with SIGSTOP, publishes in flight when the
// client found its connection stale were answered 6.5 to 8.5 s after they started. nats.go v1.55.0
// takes its connection lock at the end of a request's context to drop the request's reply entry
// (context.go:76), and a reconnect holds that lock while it dials and waits for the server's
// handshake (doReconnect, processConnectInit), up to the client's connect timeout. So the route's
// deadline fires at its budget and the request cannot return until the reconnect attempt lets the
// lock go.
//
// The row decides by events, never by how long a call took. The publish's bus traffic is swallowed
// by the listener's relay, so its stream request is in flight and unanswered (relay.swallowed). The
// link is then cut, and the client's reconnect is held by a handshake hold whose answer to the
// CONNECT never comes, under a connect timeout of the test's own (HoldReconnectUntilEnded), so the
// held attempt ends only when the row ends it. The route's budget then ends on its fake clock, and
// the route must answer within that held attempt (HandshakeHold.AnswersWithinAttempt): its named
// 503, with Retry-After: 1, while nats.go still holds its lock. The control: the same publish
// answers 200 before the freeze and, once the hold is released, again, so the 503 is the hold's.
// The negative control is the code at main, where the answer waits for the lock and the wait for it
// gives up, naming it.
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
	deps := budgetRouteDeps(t, client, fake)
	// nats.go's Close and the stores' cleanups wait for the connection lock a held handshake holds,
	// so the hold ends before them (cleanups run last registered, first run).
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
	// The relay forwards every connection made from now on, so the reconnect reaches the hold.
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
