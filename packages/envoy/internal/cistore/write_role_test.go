package cistore

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type outage struct {
	url     string
	meet    func(conn *natsgo.Conn, write func())
	restore func()
}

func TestASameRecordCallerIsNotHeldByAWriteWaitingForItsConnection(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "46", "4646464646464646464646464646464646464646"}
	key := h.key()
	for _, row := range []struct {
		name  string
		begin func(t *testing.T) outage
	}{
		{"a write whose read the cut lost", func(t *testing.T) outage {
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			t.Cleanup(hold.Restore)
			return outage{url: hold.URL(), restore: hold.Restore, meet: func(conn *natsgo.Conn, write func()) {
				held := hold.Hold(ciGet(key))
				go write()
				testwait.Receive(t, "the hold to withhold the first write's read", held.Withheld())
				hold.Cut()
				testwait.Until(t, "nats.go to read the connection down through the cut", func() (string, bool) {
					return conn.Status().String(), !conn.IsConnected()
				})
			}}
		}},
		{"a write made while a reconnect's handshake is held", func(t *testing.T) outage {
			hold := testnats.StartHandshakeHold(t, testnats.URL(t))
			t.Cleanup(hold.Release)
			return outage{url: hold.URL(), restore: hold.Release, meet: func(conn *natsgo.Conn, write func()) {
				testnats.OwnConnectTimeout(t, conn)
				testwait.Receive(t, "a reconnect's handshake to reach the hold", hold.Hold())
				go write()
			}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			down := row.begin(t)
			client, err := bus.ConnectOwningStream([]string{down.url}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(down.restore)
			s := openStore(t, bustest.Fixture(client.Conn))
			fake, steps, _ := onBackoffFake(s)
			conn := client.Connection()
			var second atomic.Bool
			firstTaken, secondTaken := make(chan struct{}), make(chan struct{})
			var firstOnce, secondOnce sync.Once
			s.queueHook = func(changed string) {
				if changed != key {
					return
				}
				s.combineMu.Lock()
				c := s.combiners[key]
				writing := c != nil && len(c.queue) == 0
				s.combineMu.Unlock()
				switch {
				case writing && second.Load():
					secondOnce.Do(func() { close(secondTaken) })
				case writing:
					firstOnce.Do(func() { close(firstTaken) })
				}
			}

			first := make(chan error, 1)
			down.meet(conn, func() {
				first <- s.Record(context.Background(), h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z"))
				steps <- writeStep{returned: true}
			})
			testwait.Receive(t, "the first write to take its batch", firstTaken)
			second.Store(true)
			later := make(chan error, 1)
			go func() {
				later <- s.Record(context.Background(), h.check("check-1", 802, "completed", "success", "2026-09-24T01:01:00Z"))
				steps <- writeStep{returned: true}
			}()
			testwait.Receive(t, "the second caller of the record to take its observation into a batch of its own while the first write waits for its connection", secondTaken)
			select {
			case err := <-first:
				t.Fatalf("the first write returned %v inside the outage, want it waiting for its connection", err)
			default:
			}
			down.restore()
			testwait.Until(t, "nats.go to reconnect once the outage ended", func() (string, bool) {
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
		})
	}
}
