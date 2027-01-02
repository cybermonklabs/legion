package main

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/legionregistry"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
		if lines := parttest.Lines(logs.String(), storeMoveFailedLine, map[string]any{"level": "WARN", "store": "test store", "retry_in": "1s"}); len(lines) != 1 {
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

func TestAStoreWhoseConnectionIsReplacedBeforeItsHookMovesToTheNewOne(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test-machine", &cmdtest.LockedBuffer{})
	client := connectForAStart(t, testnats.URL(t), logger)
	opened := client.Connection()
	registry := legionregistry.Open(opened, logger, legionagents.WithReplicas(1))
	t.Cleanup(func() { registry.Close(context.Background()) })
	routes := http.NewServeMux()
	registry.Register(answer.Routes{Mux: routes}, "", logger)
	listener := &legionregistrytest.Listener{Routes: routes}
	const session = "/v1/legion/agents/sessions/ses-tester"
	entry := legionregistrytest.Entry("ses-tester", "INFRA-448", "tester", "2026-10-26T03:15:00Z")
	listener.Want(t, http.StatusOK, http.MethodPut, session, entry)
	replaceConnection(t, client)

	hookOpenedStore(t.Context(), client, logger, "legion agent registry", opened, registry.Reconnect)
	listener.Want(t, http.StatusOK, http.MethodPut, session, entry)
}
