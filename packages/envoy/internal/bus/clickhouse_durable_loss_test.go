package bus

import (
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// EnsureClickHouseDurable whose read of the durable (CONSUMER.INFO) reaches the server, and whose
// answer the hold withholds and then loses with the connection it cuts, answers
// ErrRequestLostWithConnection while the connection is still down, logs at WARN that the next
// start tries again, and changes nothing on the server. Once the connection is back, the next
// start's ensure reads the durable again. One row loses the first read, of a stream that holds no
// durable: the ensure sends no create, and the next start creates the durable. The other loses the
// read the ensure makes again once its create found a durable with another configuration, which
// another listener made after the first read: the durable keeps that configuration, and the next
// start logs it as one that differs.
func TestAClickHouseDurableReadLostWithItsConnectionIsLeftToTheNextStart(t *testing.T) {
	t.Parallel()
	read := jsAPI("CONSUMER.INFO", Stream, ClickHouseDurable)
	const (
		unread  = "ClickHouse's durable could not be read or created; the next start tries again"
		created = "created ClickHouse's durable"
		differs = "ClickHouse's durable differs from this build's declaration and is left as it is"
	)
	type rig struct {
		client *Client
		hold   *testnats.ReplyHold
		proxy  *testnats.Proxy
		logs   *capturedLogs
		direct nats.JetStreamContext
	}
	// start connects a client of its own, logging to its rig's logs, through a hold, which withholds
	// a reply and cuts the connection, in front of a proxy, which holds a create back from the
	// server; direct reaches the server on a connection of its own.
	start := func(t *testing.T) rig {
		t.Helper()
		logs := captureLogs()
		proxy := testnats.StartProxy(t, testnats.URL(t))
		hold := testnats.StartReplyHold(t, proxy.URL())
		t.Cleanup(hold.Restore)
		client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithLogger(logs.logger))
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		conn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(conn.Close)
		direct, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream on a connection directly to the server: %v", err)
		}
		return rig{client: client, hold: hold, proxy: proxy, logs: logs, direct: direct}
	}
	ensure := func(t *testing.T, client *Client) <-chan error {
		return runHeld(func() error { return client.EnsureClickHouseDurable(testwait.Context(t)) })
	}
	lost := func(t *testing.T, r rig, what string, held <-chan *testnats.HeldReplies, answers <-chan error) {
		t.Helper()
		err := answeredWhileCut(t, r.hold, r.client, what, held, noFlush, answers)
		if !errors.Is(err, ErrRequestLostWithConnection) {
			t.Fatalf("the ensure whose %s the drop lost = %v, want ErrRequestLostWithConnection", what, err)
		}
		if warned := r.logs.recordsWithMsg(t, unread); len(warned) != 1 {
			t.Fatalf("the ensure whose %s the drop lost logged %d lines %q, want one: %v", what, len(warned), unread, warned)
		}
	}
	t.Run("the first read", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		lost(t, r, "read of the durable", heldNow(r.hold, read), ensure(t, r.client))
		if info, err := r.direct.ConsumerInfo(Stream, ClickHouseDurable); !errors.Is(err, nats.ErrConsumerNotFound) {
			t.Fatalf("the server holds %+v (%v) after the ensure whose read the drop lost, want no durable: the ensure creates none", info, err)
		}
		if err := r.client.EnsureClickHouseDurable(testwait.Context(t)); err != nil {
			t.Fatalf("the next start's ensure: %v", err)
		}
		if lines := r.logs.recordsWithMsg(t, created); len(lines) != 1 {
			t.Fatalf("the durable was created %d times, want once, by the next start's ensure", len(lines))
		}
		if _, err := r.direct.ConsumerInfo(Stream, ClickHouseDurable); err != nil {
			t.Fatalf("read the durable the next start's ensure created: %v", err)
		}
	})
	t.Run("the read after a create that found one", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		createHeld := r.proxy.Withhold(jsAPI("CONSUMER.CREATE", Stream, ClickHouseDurable), "")
		t.Cleanup(createHeld.Release)
		answers := ensure(t, r.client)
		testwait.Until(t, "the ensure's create of the durable to be held back from the server", func() (struct{}, bool) {
			select {
			case <-createHeld.Held():
				return struct{}{}, true
			case err := <-answers:
				t.Fatalf("the ensure answered %v before its create was held back", err)
			default:
			}
			return struct{}{}, false
		})
		other := ClickHouseDurableConfig()
		other.FilterSubjects = other.FilterSubjects[:len(other.FilterSubjects)-1]
		other.MaxAckPending = 5
		if _, err := r.direct.AddConsumer(Stream, &other); err != nil {
			t.Fatalf("make the other listener's durable: %v", err)
		}
		held := heldNow(r.hold, read)
		createHeld.Release()
		lost(t, r, "read of the durable its create found", held, answers)
		leftAsItIs := func(when string) {
			t.Helper()
			info, err := r.direct.ConsumerInfo(Stream, ClickHouseDurable)
			if err != nil {
				t.Fatalf("read the durable %s: %v", when, err)
			}
			if info.Config.MaxAckPending != 5 || len(info.Config.FilterSubjects) != len(other.FilterSubjects) {
				t.Fatalf("the durable %s is %+v, want the other listener's, with max_ack_pending 5 and %d filters", when, info.Config, len(other.FilterSubjects))
			}
		}
		leftAsItIs("after the ensure whose read the drop lost")
		if err := r.client.EnsureClickHouseDurable(testwait.Context(t)); err != nil {
			t.Fatalf("the next start's ensure: %v", err)
		}
		if lines := r.logs.recordsWithMsg(t, differs); len(lines) != 1 {
			t.Fatalf("the next start's ensure logged %d lines %q, want one", len(lines), differs)
		}
		leftAsItIs("after the next start's ensure")
		if lines := r.logs.recordsWithMsg(t, created); len(lines) != 0 {
			t.Fatalf("an ensure logged a create of a durable another listener made: %v", lines)
		}
	})
}
