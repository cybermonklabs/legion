package main

import (
	"context"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestTheKnownSessionHookLogsNothingForARunThatIsOver(t *testing.T) {
	t.Parallel()
	const moveFailed = "the known-session cache did not move to the recovered connection"
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, srv *testnats.Server, client *bus.Client) context.Context
		warns   bool
	}{
		{
			name: "the connection is reconnecting and the context is live",
			arrange: func(t *testing.T, srv *testnats.Server, client *bus.Client) context.Context {
				srv.Stop(t)
				testwait.Until(t, "the connection to read RECONNECTING after its server stopped", func() (nats.Status, bool) {
					status := client.Conn.Status()
					return status, status == nats.RECONNECTING
				})
				return context.Background()
			},
		},
		{
			name: "the context ended",
			arrange: func(*testing.T, *testnats.Server, *bus.Client) context.Context {
				ended, end := context.WithCancel(context.Background())
				end()
				return ended
			},
		},
		{
			name: "the run is live and the bucket is gone",
			arrange: func(t *testing.T, _ *testnats.Server, client *bus.Client) context.Context {
				if err := client.JS().DeleteKeyValue(bus.KnownSessionBucket); err != nil {
					t.Fatalf("delete the known-session bucket: %v", err)
				}
				return context.Background()
			},
			warns: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			bustest.ProvisionURL(t, uri, 1)
			client, err := bus.Connect([]string{uri}, bus.WithName(t.Name()), answeredRequests(t), startGuardAtGiveUp(t),
				bus.WithClock(heldToTheGiveUp(t)))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			if buffer, reconnects := client.Conn.Opts.ReconnectBufSize, client.Conn.Opts.MaxReconnect; buffer != -1 || reconnects != -1 {
				t.Fatalf("the connection has ReconnectBufSize %d and MaxReconnect %d, want -1 and -1 as the bus sets them", buffer, reconnects)
			}
			known, err := session.OpenKnownSessions(t.Context(), client.Conn, session.WithKnownSessionReplicas(1),
				session.WithKnownSessionOpenWait(untilGiveUp(t)), session.WithKnownSessionServeWait(untilGiveUp(t)))
			if err != nil {
				t.Fatalf("open the known-session store: %v", err)
			}
			t.Cleanup(known.StopWatch)
			if err := known.WaitForCacheReady(testwait.Context(t)); err != nil || !known.Opened() {
				t.Fatalf("the store's watcher is not open (WaitForCacheReady %v, Opened %t); the case needs one open", err, known.Opened())
			}
			lines := &cmdtest.LockedBuffer{}
			logger := logging.NewWithWriter("test", lines)

			ctx := tc.arrange(t, srv, client)
			if err := knownSessionMoveHook(known, logger)(ctx, client.Conn); err != nil {
				t.Fatalf("the hook answered %v, want nil whatever its move did", err)
			}
			warned := strings.Contains(lines.String(), moveFailed)
			if warned != tc.warns {
				t.Fatalf("the hook's WARN %q logged: %t, want %t; the hook's log:\n%s", moveFailed, warned, tc.warns, lines.String())
			}
			if err := known.Rewatch(ctx, client.Conn); err == nil {
				t.Fatal("a move under the case's context and connection succeeded; the case needs one that fails")
			}
		})
	}
}
