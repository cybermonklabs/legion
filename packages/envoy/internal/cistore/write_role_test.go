package cistore

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASameRecordCallerIsNotHeldByAWriteWaitingForItsConnection(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "46", "4646464646464646464646464646464646464646"}
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	s := openStore(t, bustest.Fixture(client.Conn))
	fake, steps, _ := onBackoffFake(s)
	conn := client.Connection()
	key := h.key()
	var second atomic.Bool
	taken := make(chan struct{})
	var takenOnce sync.Once
	s.queueHook = func(changed string) {
		if changed != key || !second.Load() {
			return
		}
		s.combineMu.Lock()
		c := s.combiners[key]
		writing := c != nil && len(c.queue) == 0
		s.combineMu.Unlock()
		if writing {
			takenOnce.Do(func() { close(taken) })
		}
	}

	held := hold.Hold(ciGet(key))
	first := make(chan error, 1)
	go func() {
		first <- s.Record(context.Background(), h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z"))
		steps <- writeStep{returned: true}
	}()
	testwait.Receive(t, "the hold to withhold the first write's read", held.Withheld())
	hold.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
		return conn.Status().String(), !conn.IsConnected()
	})
	second.Store(true)
	later := make(chan error, 1)
	go func() {
		later <- s.Record(context.Background(), h.check("check-1", 802, "completed", "success", "2026-09-24T01:01:00Z"))
		steps <- writeStep{returned: true}
	}()
	testwait.Receive(t, "the second caller of the record to take its observation into a batch of its own while the first write waits for its connection", taken)
	select {
	case err := <-first:
		t.Fatalf("the first write returned %v inside the outage, want it waiting for its connection", err)
	default:
	}
	hold.Restore()
	testwait.Until(t, "nats.go to reconnect through the restored hold", func() (string, bool) {
		return conn.Status().String(), conn.IsConnected()
	})

	for returned := 0; returned < 2; {
		step := testwait.Receive(t, "the two writes to return once the connection was back, or to arm a backoff", steps)
		if step.returned {
			returned++
			continue
		}
		fake.Set(step.backoff)
	}
	if err := <-first; err != nil {
		t.Fatalf("the first write = %v, want its record landed once the connection was back", err)
	}
	if err := <-later; err != nil {
		t.Fatalf("the second caller's write = %v, want its record landed once the connection was back", err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	_, firstLanded := st.Checks["check-0"]
	_, laterLanded := st.Checks["check-1"]
	if !firstLanded || !laterLanded || len(st.Checks) != 2 {
		t.Fatalf("the record holds %v, want check-0 and check-1", st.Checks)
	}
}
