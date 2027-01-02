package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ownWaitSpare() time.Duration { return testwait.Margin() + 5*time.Second }

func ownWait(t *testing.T) time.Duration { return testwait.Remaining(t, ownWaitSpare()) }

func heldClient(t *testing.T, opts ...ConnectOption) (*Client, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{hold.URL()}, append([]ConnectOption{WithReplicas(1)}, opts...)...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return client, hold
}

type flushes bool

const (
	withFlush flushes = true
	noFlush   flushes = false
)

func requireLostAtTheDrop(t *testing.T, hold *testnats.ReplyHold, client *Client, prefix string, flush flushes, send func(ctx context.Context) error) {
	t.Helper()
	report := watchDropReport(t, client.Connection())
	own, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	held := hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- send(own) }()
	waitFor := func(event <-chan struct{}, what string) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the hold to have %s of a request on %s", what, prefix), func() (struct{}, bool) {
			select {
			case <-event:
				return struct{}{}, true
			case err := <-answered:
				t.Fatalf("the request on %s answered %v before the hold %s", prefix, err, what)
			default:
			}
			return struct{}{}, false
		})
	}
	waitFor(held.Withheld(), "withheld its reply")
	if flush {
		waitFor(held.Flushed(), "forwarded the PONG of its flush")
	}
	dropped := time.Now()
	hold.Cut()
	defer hold.Restore()
	err := testwait.Receive(t, fmt.Sprintf("an answer of the request on %s whose reply the drop lost (want it failed at the drop)", prefix), answered)
	answeredAt := time.Now()
	took := answeredAt.Sub(dropped)
	reconnected := natsReadsConnected(client)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the request on %s whose reply the drop lost answered %v %s after the drop, want ErrRequestLostWithConnection", prefix, err, took)
	}
	if own.Err() != nil {
		t.Fatalf("the request on %s whose reply the drop lost answered %v only once its own deadline had fired, want it failed at the drop", prefix, err)
	}
	if reconnected {
		t.Fatalf("the request on %s whose reply the drop lost answered %v only once the client was connected again, want it failed while the client was disconnected", prefix, err)
	}
	t.Logf("the request on %s whose reply the drop lost failed %s after the drop and %s after nats.go reported the drop, its own deadline still running and the client still disconnected: %v", prefix, took, report.since(t, answeredAt), err)
}

func natsReadsConnected(client *Client) bool {
	return client.Connection().Status() == nats.CONNECTED
}

func madeAgainOnceBack(ctx context.Context, call func() error) error {
	err := call()
	for RequestUnsent(err) && Reconnected(ctx, err) {
		err = call()
	}
	return err
}

// If this test fails because it is brittle, delete it.
func TestARequestWhoseReplyTheDropLostFailsAtTheDrop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, prefix string
		flush        flushes
		prepare      func(*testing.T, *Client) func(context.Context) error
	}{
		{"core request", "$JS.API.STREAM.INFO.", withFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.requestConfirmed(ctx, "$JS.API.STREAM.INFO."+Stream, nil)
				return err
			}
		}},
		{"core request on a channel inbox", "envoy.lostreply.probe", withFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.requestCore(ctx, "envoy.lostreply.probe", nats.NewInbox(), nats.Header{ConnectionProbeHeader: []string{"1"}})
				return err
			}
		}},
		{"JetStream API call", "$JS.API.STREAM.INFO.", noFlush, func(_ *testing.T, c *Client) func(context.Context) error {
			return func(ctx context.Context) error {
				_, err := c.JS().StreamInfo(Stream, nats.Context(ctx))
				return err
			}
		}},
		{"KV read", "$JS.API.DIRECT.GET.KV_envoy_lost_reply", noFlush, func(t *testing.T, c *Client) func(context.Context) error {
			kv := lostReplyBucket(t, c)
			return func(ctx context.Context) error {
				_, _, err := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
				return err
			}
		}},
		{"KV write", "$KV.envoy_lost_reply.", noFlush, func(t *testing.T, c *Client) func(context.Context) error {
			kv := lostReplyBucket(t, c)
			return func(ctx context.Context) error {
				_, _, err := BoundedOn(ctx, kv, func() (uint64, error) { return kv.Put("key", []byte("value")) })
				return err
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, hold := heldClient(t)
			requireLostAtTheDrop(t, hold, client, row.prefix, row.flush, row.prepare(t, client))
		})
	}
}

func lostReplyBucket(t *testing.T, c *Client) KeyValue {
	t.Helper()
	js, err := c.Conn.JetStream(nats.MaxWait(ownWait(t)))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	kv, err := EnsureKeyValue(t.Context(), c.Conn, js, &nats.KeyValueConfig{Bucket: "envoy_lost_reply", Storage: nats.MemoryStorage})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	return kv
}

type dropReport struct {
	at <-chan time.Time
}

func watchDropReport(t *testing.T, conn *nats.Conn) dropReport {
	t.Helper()
	reports := conn.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)
	t.Cleanup(func() { conn.RemoveStatusListener(reports) })
	at := make(chan time.Time, 1)
	go func() {
		if _, open := <-reports; open {
			at <- time.Now()
		}
	}()
	return dropReport{at: at}
}

func (r dropReport) since(t *testing.T, answeredAt time.Time) time.Duration {
	t.Helper()
	reported := testwait.Receive(t, "nats.go's report of the connection's drop", r.at)
	return answeredAt.Sub(reported)
}
