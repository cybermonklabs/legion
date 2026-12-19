package cistore

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A CI record write whose KV read the drop of its connection lost
// (bus.ErrRequestLostWithConnection) waits for that connection to be back and tries again at once
// (Store.write, reconnected), rather than backing off and trying again into the outage: a call made
// while nats.go reconnects is refused at once (bus.ErrReconnecting), so a write that only backed off
// spun through its budget, one attempt every backoff, until the connection was back or the budget
// was spent. The hold withholds the write's read (the direct get of the record's key), so the drop
// comes while the read waits for its reply, and the cut refuses every reconnect until the row
// restores it. The store's clock is a fake that reports each backoff the write arms and moves only
// when the row moves it (onBackoffFake): the row never moves it, so the write's budget never runs
// out, and a write that backed off is told apart from one that waited for the reconnect by what
// the fake heard, not by a time. The connection reconnects in place, so the store's handle is on
// the connection that comes back.
//
// The control is the write without the wait for the reconnect: it arms a backoff at its first
// retry, and the row fails at its read of the write's first step.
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
