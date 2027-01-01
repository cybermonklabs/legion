package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStoreWhoseConnectionIsReplacedBeforeItsHookMovesToTheNewOne(t *testing.T) {
	t.Parallel()
	const absent = "ses_absent"

	t.Run("the legion agent registry", func(t *testing.T) {
		t.Parallel()
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := connectForAStart(t, testnats.URL(t), logger)
		opened := client.Connection()
		registry := openLegionAgentRegistry(opened, logger, legionagents.WithReplicas(1))
		t.Cleanup(func() { registry.close(context.Background()) })
		if registry.store() == nil {
			t.Fatalf("the registry did not open: %s", registry.state.Load().unavailable)
		}
		replaceConnection(t, client)

		hookOpenedStore(t.Context(), client, logger, "legion agent registry", opened, registry.reconnect)
		if _, err := registry.store().Entry(testwait.Context(t), absent); !errors.Is(err, legionagents.ErrNotFound) {
			t.Fatalf("a read of an absent agent = %v, want %v from the new connection", err, legionagents.ErrNotFound)
		}
	})

	t.Run("the known-session store", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		listenertest.Provision(t, uri, nil)
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := connectForAStart(t, uri, logger)
		opened := client.Connection()
		known, err := session.OpenKnownSessions(t.Context(), opened, session.WithKnownSessionReplicas(1), session.WithKnownSessionLogger(logger.Slog()))
		if err != nil {
			t.Fatalf("open the known-session store: %v", err)
		}
		t.Cleanup(known.StopWatch)
		if err := known.WaitForCacheReady(testwait.Context(t)); err != nil || !known.Opened() {
			t.Fatalf("the known-session store is not open (WaitForCacheReady %v, Opened %t)", err, known.Opened())
		}
		replaceConnection(t, client)

		hookOpenedStore(t.Context(), client, logger, "known-session store", opened, knownSessionMoveHook(known, logger))
		if _, held, err := known.Read(testwait.Context(t), absent); err != nil || held {
			t.Fatalf("a read of an absent session = held %t, %v, want no record from the new connection", held, err)
		}
	})
}

func TestTheCatchUpOfALateHook(t *testing.T) {
	t.Parallel()

	t.Run("runs nothing on the connection the store opened on", func(t *testing.T) {
		t.Parallel()
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := connectForAStart(t, testnats.URL(t), logger)
		hookOpenedStore(t.Context(), client, logger, "test store", client.Connection(), func(context.Context, *natsgo.Conn) error {
			t.Error("the hook ran with the store on the client's current connection")
			return nil
		})
	})

	t.Run("tries a failed move again", func(t *testing.T) {
		t.Parallel()
		logs := &cmdtest.LockedBuffer{}
		logger := logging.NewWithWriter("test-machine", logs)
		client := connectForAStart(t, testnats.URL(t), logger)
		opened := client.Connection()
		replaceConnection(t, client)
		start := time.Now()
		fake := clocktest.New(start)
		moved := make(chan *natsgo.Conn, 1)
		tries := 0
		hookOpenedStoreOn(t.Context(), client, logger, "test store", opened, func(_ context.Context, conn *natsgo.Conn) error {
			if tries++; tries == 1 {
				return natsgo.ErrTimeout
			}
			moved <- conn
			return nil
		}, fake)
		fake.AwaitArmedAt(t, "the second try", start.Add(time.Second))
		if lines := linesIn(logs.String(), storeMoveFailedLine, map[string]any{"level": "WARN", "store": "test store", "retry_in": "1s"}); len(lines) != 1 {
			t.Fatalf("the failed move logged %d lines naming the store and its wait, want 1:\n%s", len(lines), logs.String())
		}
		fake.Set(start.Add(time.Second))
		if conn := testwait.Receive(t, "the second try to move the store", moved); conn != client.Connection() {
			t.Fatalf("the second try moved the store to %p, want the client's connection %p", conn, client.Connection())
		}
	})

	t.Run("ends on the newest connection when another replacement overtakes it", func(t *testing.T) {
		t.Parallel()
		type catchUp struct{}
		logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
		client := connectForAStart(t, testnats.URL(t), logger)
		opened := client.Connection()
		replaceConnection(t, client)
		var storeOn atomic.Pointer[natsgo.Conn]
		overtaken := false
		hookOpenedStore(context.WithValue(t.Context(), catchUp{}, true), client, logger, "test store", opened, func(ctx context.Context, conn *natsgo.Conn) error {
			if ctx.Value(catchUp{}) != nil && !overtaken {
				overtaken = true
				replaceConnection(t, client)
			}
			storeOn.Store(conn)
			return nil
		})
		if on := storeOn.Load(); on != client.Connection() {
			t.Fatalf("the store ended on %p, want the client's newest connection %p", on, client.Connection())
		}
	})
}
