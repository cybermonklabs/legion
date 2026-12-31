//go:build testhooks

package main

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go"
)

func TestSendAnswersServiceUnavailableWhileTheBusIsUnreachable(t *testing.T) {
	t.Parallel()
	const target = "ses_cut_bus_target"
	relay := startListenerRelay(t, testnats.URL(t))
	fake := clocktest.New(time.Unix(0, 0))
	published := make(chan struct{}, 1)
	client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), bus.WithPublishAcknowledgementClock(fake),
		bus.WithAfterPublishTransport(func(topic string, _ bool) {
			if topic == contracts.LegacyAgentSubject(target) {
				select {
				case published <- struct{}{}:
				default:
				}
			}
		}))
	if err != nil {
		t.Fatalf("connect the listener's bus through the relay: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	state := budgetRouteDeps(t, client, fake, target)
	handler := sendHandler(state, logging.New("test"))
	request := func() *http.Request {
		return postJSON("/v1/messages/send", sendBody(map[string]any{
			"target_session": target,
			"source":         "agent",
			"source_session": "ses_cut_bus_sender",
			"message":        "is the bus there?",
		}))
	}

	if reachable := testwait.Receive(t, "the control send to answer", routeAnswer(t, handler, request())); reachable.Code != http.StatusOK {
		t.Fatalf("the same send with the bus reachable: status %d, body %s; want 200", reachable.Code, reachable.Body.String())
	}
	testwait.Receive(t, "the control send's publish", published)

	relay.sever()
	testwait.Until(t, "the NATS client to notice the severed link", func() (string, bool) {
		status := client.Conn.Status()
		return status.String(), status == nats.RECONNECTING
	})
	started := fake.Now()
	answered := routeAnswer(t, handler, request())
	fake.AwaitArmedAt(t, "the send request budget", started.Add(sendRequestBudget))
	finishUnansweredPublish(t, fake, started, func() { testwait.Receive(t, "the send to begin its publish", published) })
	recorder := testwait.Receive(t, "the send to refuse the cut bus at the request budget", answered)
	wantWriteBusUnanswered(t, "send with the bus cut", recorder)
}
