package connend_test

import (
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/connend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// AtCloseOrReconnect on a connection that closed before the call calls ended at once: nats.go sends that
// close to no listener registered after it. Catches: a watch that reads only the status events to come,
// so its holder waits for a close that already happened.
func TestAtCloseOrReconnectCallsEndedForAConnectionClosedBeforeTheCall(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	ended := make(chan struct{}, 1)
	connend.AtCloseOrReconnect(conn, func() { ended <- struct{}{} })
	testwait.Receive(t, "ended for a connection closed before AtCloseOrReconnect", ended)
}
