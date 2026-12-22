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

// The monitor's rebuild must stop on SIGTERM even if nats.go's bind lookup has no answer.
// Restoring a synchronous startListenerSubscription call in rebuildListenerDependencies makes
// the monitor wait for that lookup and the shutdown log its still-running warning instead.
func TestSIGTERMStopsSelfHealthRebuildDuringUnansweredBind(t *testing.T) {
	t.Parallel()
	const machine = "self-health-unanswered-bind"
	consumer := "listener-" + machine
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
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

	// Change the durable immediately before a monitor lookup reaches the server. There are no
	// health requests after waitHealthy. The first two lookups confirm the unbound durable, the
	// next two are the rebuild's confirming probe, the fifth checks its policy and the sixth is
	// nats.go's bind lookup. Arm both operations under the relay lock so no lookup can fall
	// between resetting the counter and installing the hook.
	trigger := "PUB $JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer + " "
	changed := make(chan error, 1)
	relay.mu.Lock()
	relay.trigger = []byte(trigger)
	relay.holdAfter = 6
	relay.hookTrigger = []byte(trigger)
	relay.hookAfter = 1
	relay.hook = func() {
		if err := control.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(ctx)); err != nil {
			changed <- fmt.Errorf("delete durable: %w", err)
			return
		}
		_, err := control.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx))
		changed <- err
	}
	for _, link := range relay.links {
		link.seen = nil
	}
	relay.mu.Unlock()
	if err := testwait.Receive(t, "the monitor lookup to trigger durable recreation", changed); err != nil {
		t.Fatalf("recreate durable: %v", err)
	}
	testwait.Receive(t, "the rebuild's bind lookup to reach the relay", relay.swallowed)
	request := testwait.Until(t, "the relay to capture the whole bind lookup", func() (natsgo.Msg, bool) {
		return relay.heldRequest()
	})
	if request.Subject != "$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer || request.Reply == "" {
		t.Fatalf("held request is not the durable lookup: %+v", request)
	}
	if output := listener.Output.String(); !strings.Contains(output, "self-health probe failed") || strings.Contains(output, "self-health rebuild started") {
		t.Fatalf("the monitor did not enter its rebuild with the lookup held:\n%s", output)
	}

	// Holding the relay also holds later traffic on that link. Drop and reconnect it without
	// replaying the captured lookup, so the unanswered bind stays in flight but shutdown's drain
	// can communicate with the server. Recovery reports that it left the bind to its owner.
	relay.drop()
	listener.WaitForOutput(t, `envoy nats reconnected name="envoy-listener `, `envoy nats resubscribe left to the bind in flight name="envoy-listener `)
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM during the self-health rebuild's unanswered bind")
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
