package cistore

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAWriteLostWithItsConnectionWaitsForReconnectAndRetries(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "43", "8888888888888888888888888888888888888888"}
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	s := openStore(t, bustest.Fixture(client.Conn))
	_, steps, start := onBackoffFake(s)
	conn := client.Connection()
	held := hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket)
	wrote := make(chan error, 1)
	go func() {
		_, err := s.Record(context.Background(), h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z"))
		wrote <- err
		steps <- writeStep{returned: true}
	}()
	testwait.Receive(t, "the hold to withhold the write's read", held.Withheld())
	hold.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (bool, bool) {
		connected := conn.IsConnected()
		return connected, !connected
	})
	hold.Restore()

	step := testwait.Receive(t, "the write to return, or to arm a backoff", steps)
	if !step.returned {
		t.Fatalf("the write whose read the drop lost armed a backoff due %v after it began, want it to wait for the reconnect and try again at once", step.backoff.Sub(start))
	}
	if err := <-wrote; err != nil {
		t.Fatalf("the write whose read the drop lost = %v, want the record landed once the connection was back", err)
	}
	if client.Connection() != conn {
		t.Fatal("the client replaced its connection, want the reconnect in place the row is about")
	}
	if checks := getState(t, s, h.owner, h.repo, h.number, h.sha).Checks; len(checks) != 1 {
		t.Fatalf("the record holds %d checks, want the write's one", len(checks))
	}
}
