package main

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// An account at its connection limit refuses the listener's first connection, the main client's,
// as it refuses the session consumers' connection in
// TestAListenerWhoseAccountRefusesItsSessionConsumersConnectionWaitsForASlotThenServes. The limit is
// the account's state, which other connections of the machine's user change, and not the
// listener's own configuration, so the start rule keeps the pod up and not ready, /livez 204 and
// /healthz 503, and the pod serves once connections are freed. Two pods of one machine share one
// NATS user, so an exit here would send each pod into a crash loop whose backoff delays recovery.
func TestAListenerWhoseAccountRefusesItsMainConnectionWaitsForASlotThenServes(t *testing.T) {
	t.Parallel()
	const limit = 8
	config := `jetstream {}
accounts {
  LISTENER: {
    jetstream: enabled
    users: [ { user: listener, password: listener } ]
    limits: { max_connections: 8 }
  }
}
`
	_, uri := testnats.StartConfig(t, config, []string{"-js"}, false)
	uri = asListenerUser(t, uri)
	listenertest.Provision(t, uri, nil)
	var held []*natsgo.Conn
	for range limit {
		conn := testwait.Until(t, "a held connection to take a freed provisioning slot", func() (*natsgo.Conn, bool) {
			conn, err := natsgo.Connect(uri, natsgo.NoReconnect())
			return conn, err == nil
		})
		t.Cleanup(conn.Close)
		held = append(held, conn)
	}

	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, "main-connection-refused")
	const refusalWindow = 30 * time.Second
	var failure string
	if testwait.Holds(refusalWindow, 200*time.Millisecond, func() bool {
		select {
		case <-listener.Exited:
			failure = "the listener exited"
			return true
		default:
		}
		if status, body := callListener(t, listener.port, http.MethodGet, "/healthz", ""); status != http.StatusServiceUnavailable || !strings.Contains(body, `"status":"starting"`) {
			failure = fmt.Sprintf("/healthz answered %d %s, want 503 starting", status, body)
			return true
		}
		if status, _ := callListener(t, listener.port, http.MethodGet, "/livez", ""); status != http.StatusNoContent {
			failure = fmt.Sprintf("/livez answered %d, want 204", status)
			return true
		}
		return false
	}) {
		t.Fatalf("while the account refused the main client's connection: %s:\n%s", failure, listener.Output.String())
	}
	for _, conn := range held {
		conn.Close()
	}
	listener.waitHealthy(t)
}
