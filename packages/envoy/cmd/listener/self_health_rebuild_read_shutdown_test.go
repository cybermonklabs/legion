package main

import (
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The monitor's rebuild must stop on SIGTERM even if its read of the durable has no answer: the
// rebuild's resubscribe (durableReceiver.resubscribe, through ensureListenerDurable) sends every
// request of the durable under the monitor's context, which the stop cancels first. A resubscribe
// whose read did not take that context would hold the monitor until the read's own wait ended, and
// the shutdown would log its still-running warning instead.
//
// The listener reaches NATS through the relay, which counts the listener's reads of its durable and
// runs a hook at a given one (pause), and the proxy behind it, which keeps the rebuild's read from
// the server while every other request crosses (testnats.Proxy.Withhold). The listener's request
// wait is held (heldWindowsListenerBinary, whose route budget scales it), so the read never ends by
// itself.
func TestSIGTERMStopsSelfHealthRebuildDuringUnansweredRead(t *testing.T) {
	t.Parallel()
	const machine = "self-health-unanswered-read"
	consumer := "listener-" + machine
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	relay := startListenerRelay(t, proxy.URL())
	listener := startListenerProcess(t, heldWindowsListenerBinary(t), relay.relayed, machine)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener output:\n%s", listener.Output.String())
		}
	})
	listener.waitHealthy(t)

	control, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect durable control: %v", err)
	}
	t.Cleanup(control.Close)
	ctx := testwait.Context(t)
	info, err := control.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read listener durable: %v", err)
	}
	config := info.Config
	config.DeliverSubject = natsgo.NewInbox()

	// Change the durable immediately before a monitor read reaches the server. There are no health
	// requests after waitHealthy. The first two reads are the monitor's probe, which confirms the
	// unbound durable (durableReceiver.probe), the next two the rebuild's own probe, and the fifth
	// the resubscribe's read of the durable (ensureListenerDurable). The first read's hook recreates
	// the durable and arms the fifth's, which has the proxy keep that read from the server. Both
	// hooks run on the relay's goroutine with its lock held (pause), so the first sets the second
	// on the relay's fields itself.
	subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer
	changed := make(chan error, 1)
	withheld := make(chan *testnats.Withheld, 1)
	relay.pause("PUB "+subject+" ", 1, func() {
		if err := control.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(ctx)); err != nil {
			changed <- fmt.Errorf("delete durable: %w", err)
			return
		}
		if _, err := control.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
			changed <- fmt.Errorf("create durable again: %w", err)
			return
		}
		relay.hookAfter = 5
		relay.hook = func() { withheld <- proxy.Withhold(subject, "") }
		changed <- nil
	})
	if err := testwait.Receive(t, "the monitor's read to trigger the durable's recreation", changed); err != nil {
		t.Fatalf("recreate durable: %v", err)
	}
	held := testwait.Receive(t, "the rebuild's read of the durable to reach the relay", withheld)
	testwait.Receive(t, "the proxy to keep the rebuild's read of the durable from the server", held.Held())
	if output := listener.Output.String(); !strings.Contains(output, "self-health probe failed") || strings.Contains(output, "self-health rebuild started") {
		t.Fatalf("the monitor did not enter its rebuild with the read held:\n%s", output)
	}

	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM during the self-health rebuild's unanswered read")
	output := listener.Output.String()
	for _, line := range []string{shutdownSignalLine, "envoy-listener shutdown complete"} {
		if !strings.Contains(output, line) {
			t.Fatalf("listener did not log %q:\n%s", line, output)
		}
	}
	if strings.Contains(output, "self-health monitor still running at shutdown") {
		t.Fatalf("shutdown left the self-health monitor running:\n%s", output)
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("SIGTERM during the rebuild logged ERROR: %s\n%s", line, output)
	}
}
