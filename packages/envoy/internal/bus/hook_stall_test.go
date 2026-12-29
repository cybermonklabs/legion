package bus_test

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestRewatchRetryAfterAReconnectLogsNoError(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	clientLogs := captureBusLogs()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithLogger(clientLogs.logger), bus.WithReconnectWait(time.Hour))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var runs atomic.Int32
	hooked := make(chan struct{}, 8)
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		defer func() { hooked <- struct{}{} }()
		if runs.Add(1) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	})

	logs := clientLogs.fromHere()
	srv.Stop(t)
	waitFor(t, "the client to read the server's stop as a lost connection", client.Conn.IsReconnecting)
	srv.Start(t)
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("end the reconnect's back-off: %v", err)
	}
	testwait.Receive(t, "the reconnect hooks' failed run", hooked)
	testwait.Receive(t, "the reconnect hooks' retry", hooked)
	waitFor(t, "the retry that covered the reconnect", func() bool {
		stall, hookErr := client.HookStall()
		return stall == 0 && hookErr == nil
	})
	if reconnects := client.Conn.Stats().Reconnects; reconnects != 1 {
		t.Fatalf("the connection reconnected %d time(s); want the one restart, so the retry ran with no further connection event", reconnects)
	}
	if line := logs.lineAt("WARN", "envoy nats reconnect hook failed; it is retried"); line == "" {
		t.Fatalf("the failed run was not reported at WARN: %s", logs.String())
	}
	if line := logs.errorLine(); line != "" {
		t.Fatalf("a failed run the retry repaired logged an error: %s", line)
	}
}

func TestHookStallReportsTheStallAndTheLastHookError(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	clock := &reconnectErrClock{now: time.Now()}
	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithReconnectErrClock(clock.Now), bus.WithLogger(slog.New(slog.DiscardHandler)))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	errRewatch := errors.New("rewatch interest cache: nats: no responders available for request")
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return errRewatch })

	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	waitFor(t, "the failed run of the hooks to be recorded", func() bool {
		_, hookErr := client.HookStall()
		return hookErr != nil
	})

	stall, hookErr := client.HookStall()
	if stall != 0 || !errors.Is(hookErr, errRewatch) {
		t.Fatalf("HookStall() = (%v, %v) before the clock moved; want (0, %v)", stall, hookErr, errRewatch)
	}

	clock.Advance(bus.RepairGrace)
	stall, hookErr = client.HookStall()
	if stall < bus.RepairGrace || !errors.Is(hookErr, errRewatch) {
		t.Fatalf("HookStall() = (%v, %v) a grace after the reconnect; want at least %v with %v", stall, hookErr, bus.RepairGrace, errRewatch)
	}
}
