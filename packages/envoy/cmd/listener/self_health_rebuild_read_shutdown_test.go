package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSIGTERMStopsSelfHealthRebuildDuringUnansweredRead(t *testing.T) {
	t.Parallel()
	const machine = "self-health-unanswered-read"
	consumer := "listener-" + machine
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	relay := startListenerRelay(t, proxy.URL())
	listener := startListenerProcess(t, fastHealthHeldWindowsListenerBinary(t), relay.relayed, machine)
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

	terminated := listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM during the self-health rebuild's unanswered read")
	if took := time.Since(terminated); took >= 5*time.Second {
		t.Fatalf("exit after SIGTERM took %s, want < 5s", took)
	}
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
