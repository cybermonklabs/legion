package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const endedBucket, endedStream, endedSubject = "ended", "KV_ended", "$KV.ended.key"

// endedCase is a client made with WithoutReconnect on a server of the test's own, through a proxy
// that can drop its connection, with a bucket opened on that connection whose key holds revision 1.
type endedCase struct {
	server *testnats.Server
	proxy  *testnats.Proxy
	admin  jetstream.JetStream
	client *Client
	kv     KeyValue
}

func startEndedCase(t *testing.T, options ...ConnectOption) *endedCase {
	t.Helper()
	server, uri := testnats.Start(t)
	admin, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	c := &endedCase{server: server, proxy: testnats.StartProxy(t, uri), admin: admin}
	c.createBucket(t)
	c.client = serverClient(t, c.proxy.URL(), append([]ConnectOption{WithEnvironment(lookupOf(nil))}, options...)...)
	if c.kv, err = OpenKeyValue(testwait.Context(t), c.client.Connection(), c.client.JS(), endedBucket); err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if revision, err := c.kv.PutWithin(testwait.Context(t), "key", []byte("first")); err != nil || revision != 1 {
		t.Fatalf("seed the key = revision %d, %v; want revision 1", revision, err)
	}
	return c
}

func (c *endedCase) createBucket(t *testing.T) {
	t.Helper()
	if _, err := c.admin.CreateKeyValue(testwait.Context(t), jetstream.KeyValueConfig{Bucket: endedBucket, Storage: jetstream.MemoryStorage, History: 5}); err != nil {
		t.Fatalf("create the bucket: %v", err)
	}
}

func (c *endedCase) lastSequence(t *testing.T) uint64 {
	t.Helper()
	stream, err := c.admin.Stream(testwait.Context(t), endedStream)
	if err != nil {
		t.Fatalf("read the bucket's stream: %v", err)
	}
	return stream.CachedInfo().State.LastSeq
}

// connections is how many clients the server has: the test's own, and each connection of the
// client's.
func (c *endedCase) connections(t *testing.T) int {
	t.Helper()
	connz, err := c.server.Connz()
	if err != nil {
		t.Fatalf("read the server's connections: %v", err)
	}
	return connz.NumConns
}

func (c *endedCase) drop(t *testing.T) {
	t.Helper()
	c.proxy.Cut()
	for {
		changed := c.client.ConnectionChanged()
		if !c.client.Connected() {
			break
		}
		testwait.Receive(t, "the client to report its connection down", changed)
	}
	testwait.Until(t, "the server to have the test's own connection alone", func() (int, bool) {
		n := c.connections(t)
		return n, n == 1
	})
}

type endedCall struct {
	name string
	call func(context.Context, *endedCase) error
}

func endedWrites() []endedCall {
	return []endedCall{
		{"CreateWithin", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.CreateWithin(ctx, "new", []byte("next"))
			return err
		}},
		{"UpdateWithin", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.UpdateWithin(ctx, "key", []byte("next"), 1)
			return err
		}},
		{"PutWithin", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.PutWithin(ctx, "key", []byte("next"))
			return err
		}},
		{"DeleteAt", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.DeleteAt(ctx, "key", 1)
			return err
		}},
		{"Update", func(_ context.Context, c *endedCase) error {
			_, err := c.kv.Update("key", []byte("next"), 1)
			return err
		}},
		{"PublishCursorAt", func(ctx context.Context, c *endedCase) error {
			_, err := c.client.PublishCursorAt(ctx, endedSubject, []byte("next"), 1)
			return err
		}},
		{"RequestOnConnection of UpdateWithin", func(ctx context.Context, c *endedCase) error {
			_, err := RequestOnConnection(ctx, c.client, func(bound context.Context) (uint64, error) {
				return c.kv.UpdateWithin(bound, "key", []byte("next"), 1)
			})
			return err
		}},
		{"RequestOnConnection of PublishCursorAt", func(ctx context.Context, c *endedCase) error {
			_, err := RequestOnConnection(ctx, c.client, func(bound context.Context) (uint64, error) {
				return c.client.PublishCursorAt(bound, endedSubject, []byte("next"), 1)
			})
			return err
		}},
	}
}

func endedReads() []endedCall {
	streamInfo := func(ctx context.Context, c *endedCase) (*nats.Msg, error) {
		return c.client.APIRequester().RequestWithContext(ctx, jsAPI("STREAM.INFO", endedStream), nil)
	}
	return []endedCall{
		{"GetFromLeader", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.GetFromLeader(ctx, "key")
			return err
		}},
		{"ReadFromLeader", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.ReadFromLeader(ctx, "key")
			return err
		}},
		{"GetWithin", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.GetWithin(ctx, "key")
			return err
		}},
		{"ReadStreamState", func(ctx context.Context, c *endedCase) error {
			_, err := c.kv.ReadStreamState(ctx)
			return err
		}},
		{"ReadSubject", func(ctx context.Context, c *endedCase) error {
			_, err := ReadSubject(ctx, JetStreamAPI{Requests: c.client.APIRequester()}, endedStream, endedSubject, "the test")
			return err
		}},
		{"StoredHeaderBlock", func(ctx context.Context, c *endedCase) error {
			_, err := c.client.StoredHeaderBlock(ctx, endedStream, 1)
			return err
		}},
		{"RequestOnConnection", func(ctx context.Context, c *endedCase) error {
			_, err := RequestOnConnection(ctx, c.client, func(bound context.Context) (*nats.Msg, error) { return streamInfo(bound, c) })
			return err
		}},
		{"RequestOnConnection with a lock held", func(ctx context.Context, c *endedCase) error {
			_, err := RequestOnConnection(WithLockHeld(ctx), c.client, func(bound context.Context) (*nats.Msg, error) { return streamInfo(bound, c) })
			return err
		}},
		{"RequestOnConnectionWithoutWait", func(ctx context.Context, c *endedCase) error {
			_, err := RequestOnConnectionWithoutWait(ctx, c.client, func(bound context.Context) (*nats.Msg, error) { return streamInfo(bound, c) })
			return err
		}},
	}
}

// saysEnded reports whether err is ErrConnectionEnded and neither a loss that a caller waits out nor
// a write that the server may have stored.
func saysEnded(err error) bool {
	return errors.Is(err, ErrConnectionEnded) && !errors.Is(err, ErrRequestLostWithConnection) && !errors.Is(err, ErrUnacknowledged)
}

// A call on a client made with WithoutReconnect whose connection is down answers ErrConnectionEnded
// and reaches no server, while the server is away, once it is back and after the client's Close:
// the client dials no other connection, and the bucket holds what it held.
func TestAClientWithoutReconnectEndsEveryCallOnceItsConnectionDrops(t *testing.T) {
	t.Parallel()
	for _, row := range slices.Concat(endedWrites(), endedReads()) {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startEndedCase(t, WithoutReconnect())
			if err := row.call(testwait.Context(t), c); err != nil {
				t.Fatalf("the call while connected: %v", err)
			}
			stored := c.lastSequence(t)
			c.drop(t)
			for _, phase := range []string{"while the server is away", "once the server is back", "after Close"} {
				switch phase {
				case "once the server is back":
					c.proxy.Restore()
				case "after Close":
					c.client.Close()
				}
				if err := row.call(testwait.Context(t), c); !saysEnded(err) {
					t.Errorf("the call %s = %v, want ErrConnectionEnded alone", phase, err)
				}
				if n := c.connections(t); n != 1 || c.client.Connected() {
					t.Errorf("%s the server has %d connections and the client reports itself connected: %t; want the test's own connection alone", phase, n, c.client.Connected())
				}
			}
			if got := c.lastSequence(t); got != stored {
				t.Errorf("the bucket's stream is at %d after the calls on the ended connection, want %d as before them", got, stored)
			}
		})
	}
}

// The case that WithoutReconnect is for: a revision read before the drop is written after the server
// came back with an empty bucket. A create would succeed there, so nothing may be sent.
func TestAWriteOfAnEarlierReadNeverReachesAnEmptyBucketAfterADrop(t *testing.T) {
	t.Parallel()
	for _, row := range endedWrites() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startEndedCase(t, WithoutReconnect())
			if read, err := c.kv.GetFromLeader(testwait.Context(t), "key"); err != nil || read.Revision() != 1 {
				t.Fatalf("the read before the drop = %v, %v; want revision 1", read, err)
			}
			c.drop(t)
			if err := c.admin.DeleteKeyValue(testwait.Context(t), endedBucket); err != nil {
				t.Fatalf("empty the server's store: %v", err)
			}
			c.createBucket(t)
			c.proxy.Restore()
			if err := row.call(testwait.Context(t), c); !saysEnded(err) {
				t.Errorf("the write = %v, want ErrConnectionEnded alone", err)
			}
			if got := c.lastSequence(t); got != 0 {
				t.Errorf("the empty bucket's stream is at %d after the write, want 0", got)
			}
		})
	}
}

// A write whose acknowledgement the drop cut off answers ErrUnacknowledged, since the bucket holds
// it, and never ErrConnectionEnded, which says that it changed nothing.
func TestAWriteInFlightWhenAClientWithoutReconnectDropsAnswersUnacknowledged(t *testing.T) {
	t.Parallel()
	for _, row := range endedWrites() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startEndedCase(t, WithoutReconnect())
			held := c.proxy.WithholdPublishAck(endedStream, 2)
			answered := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { answered <- row.call(ctx, c) }()
			testwait.Receive(t, "the write's acknowledgement to be held", held.Held())
			c.proxy.Cut()
			err := testwait.Receive(t, "the write whose acknowledgement the drop lost", answered)
			if !errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Errorf("the write in flight = %v, want ErrUnacknowledged and neither ErrConnectionEnded nor ErrRequestLostWithConnection", err)
			}
			if got := c.lastSequence(t); got != 2 {
				t.Errorf("the bucket's stream is at %d, want the write at 2", got)
			}
		})
	}
}

func TestAReadInFlightWhenAClientWithoutReconnectDropsAnswersConnectionEnded(t *testing.T) {
	t.Parallel()
	for _, row := range endedReads() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := startEndedCase(t, WithoutReconnect())
			held := []*testnats.Withheld{
				c.proxy.Withhold(jsAPI("STREAM.INFO", endedStream), ""),
				c.proxy.Withhold(jsAPI("STREAM.MSG.GET", endedStream), ""),
				c.proxy.Withhold(jsAPI("DIRECT.GET", endedStream)+"."+endedSubject, ""),
			}
			answered := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { answered <- row.call(ctx, c) }()
			select {
			case <-held[0].Held():
			case <-held[1].Held():
			case <-held[2].Held():
			case err := <-answered:
				t.Fatalf("the read answered %v before the proxy held it", err)
			case <-ctx.Done():
				t.Fatal("the proxy held no request of the read")
			}
			c.proxy.Cut()
			if err := testwait.Receive(t, "the read that the drop cut off", answered); !saysEnded(err) {
				t.Errorf("the read in flight = %v, want ErrConnectionEnded alone", err)
			}
		})
	}
}

// The owner of a client made with WithoutReconnect learns of its end without a call of its own: from
// ConnectionChanged with Connected, and from a disconnect hook.
func TestAClientWithoutReconnectTellsItsOwnerThatItEnded(t *testing.T) {
	t.Parallel()
	c := startEndedCase(t, WithoutReconnect())
	ran := make(chan struct{}, 2)
	c.client.AddDisconnectHook(func() { ran <- struct{}{} })
	changed := c.client.ConnectionChanged()
	if !c.client.Connected() {
		t.Fatal("the client is not connected before the drop")
	}
	c.proxy.Cut()
	testwait.Receive(t, "the end on ConnectionChanged", changed)
	testwait.Receive(t, "the disconnect hook", ran)
	testwait.Until(t, "the client to report that it is not connected", func() (bool, bool) {
		connected := c.client.Connected()
		return connected, !connected
	})
}

func TestAClientWithoutReconnectRefusesAForcedReconnect(t *testing.T) {
	t.Parallel()
	c := startEndedCase(t, WithoutReconnect())
	conn := c.client.Connection()
	if err := sessionConsumersOn(c.client, 0, nil).ForceReconnect(); err == nil {
		t.Fatal("ForceReconnect on a client without reconnect succeeded, want a refusal")
	}
	if !c.client.Connected() || c.client.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the refused ForceReconnect changed the client's connection")
	}
}

func TestConnectRefusesWithoutReconnectBesideConnectInBackground(t *testing.T) {
	t.Parallel()
	client, err := Connect([]string{"nats://127.0.0.1:1"}, WithEnvironment(lookupOf(nil)), WithoutReconnect(), WithConnectInBackground())
	if client != nil {
		client.Close()
	}
	if err == nil || client != nil {
		t.Fatalf("Connect without reconnect in the background = %v, %v; want no client and a refusal", client, err)
	}
}

type keeperRuns chan struct{}

func (r keeperRuns) Keep(context.Context, *nats.Conn) { r <- struct{}{} }

// A credential's keeper moves its connection to a later token by a reconnect in place, so a client
// made with WithoutReconnect runs none, and any other client runs it.
func TestAClientWithoutReconnectRunsNoCredentialKeeper(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options []ConnectOption
		runs    bool
	}{
		{"with reconnects", nil, true},
		{"without reconnect", []ConnectOption{WithoutReconnect()}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kept := make(keeperRuns, 1)
			startEndedCase(t, append(row.options, WithCredential(func(*nats.Options) error { return nil }, kept))...)
			if row.runs {
				testwait.Receive(t, "the keeper to run", kept)
				return
			}
			select {
			case <-kept:
				t.Fatal("the keeper ran beside a connection made without reconnect")
			case <-time.After(200 * time.Millisecond):
			}
		})
	}
}
