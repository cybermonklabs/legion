//go:build natslive

// A catch-up attempt must not cross a connection drop: a replacement could reach a restored
// bucket. These rows observe the ended connection, its wire traffic and a lost acknowledgement
// against a server in the test process, without an image or container runtime.

package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAClientWithoutReconnectEndsEveryCallOnceItsConnectionDrops(t *testing.T) {
	t.Parallel()
	const bucket, stream, subject = "pinned", "KV_pinned", "$KV.pinned.key"
	for _, row := range []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{"PutKey", func(ctx context.Context, c *Client) error {
			_, err := c.PutKey(ctx, bucket, "key", []byte("next"))
			return err
		}},
		{"UpdateKey", func(ctx context.Context, c *Client) error {
			_, err := c.UpdateKey(ctx, bucket, "key", []byte("next"), 1)
			return err
		}},
		{"UpdateKeyAtStreamSequence", func(ctx context.Context, c *Client) error {
			_, err := c.UpdateKeyAtStreamSequence(ctx, bucket, "key", []byte("next"), 1, 1)
			return err
		}},
		{"LastBySubject", func(ctx context.Context, c *Client) error {
			_, err := c.LastBySubject(ctx, stream, subject)
			return err
		}},
		{"NextBySubject", func(ctx context.Context, c *Client) error {
			_, err := c.NextBySubject(ctx, stream, subject, 1)
			return err
		}},
		{"StreamStatus", func(ctx context.Context, c *Client) error {
			_, err := c.StreamStatus(ctx, stream, "")
			return err
		}},
		{"CreateKeyAtStreamSequence", func(ctx context.Context, c *Client) error {
			_, err := c.CreateKeyAtStreamSequence(ctx, bucket, "key.new", []byte("next"), 1)
			return err
		}},
		{"PublishIfLastSubjectSequence", func(ctx context.Context, c *Client) error {
			_, err := c.PublishIfLastSubjectSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("next")}, "", 1)
			return err
		}},
		{"PublishIfLastSubjectAndStreamSequence", func(ctx context.Context, c *Client) error {
			_, err := c.PublishIfLastSubjectAndStreamSequence(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("next")}, 1, 1)
			return err
		}},
		{"StoreMessage", func(ctx context.Context, c *Client) error {
			_, err := c.StoreMessage(ctx, stream, SubjectWrite{Subject: subject, Data: []byte("next")}, "publication")
			return err
		}},
		{"Send", func(ctx context.Context, c *Client) error {
			if err := c.Send(SubjectWrite{Subject: "pinned.core", Data: []byte("frame")}); err != nil {
				return err
			}
			return c.Flush(ctx)
		}},
		{"Flush", func(ctx context.Context, c *Client) error {
			return c.Flush(ctx)
		}},
		{"MessageAt", func(ctx context.Context, c *Client) error {
			_, err := c.MessageAt(ctx, stream, 1)
			return err
		}},
		{"RequestOnConnectionWithLockHeld", func(ctx context.Context, c *Client) error {
			_, err := RequestOnConnection(WithLockHeld(ctx), c, func(bound context.Context) (StreamStatus, error) {
				return c.StreamStatus(bound, stream, "")
			})
			return err
		}},
		{"RequestOnConnectionWithoutWait", func(ctx context.Context, c *Client) error {
			_, err := RequestOnConnectionWithoutWait(ctx, c, func(bound context.Context) (StreamStatus, error) {
				return c.StreamStatus(bound, stream, "")
			})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, proxy := withoutReconnectClient(t, stream, subject)
			if _, err := client.PutKey(testwait.Context(t), bucket, "key", []byte("first")); err != nil {
				t.Fatalf("seed the key: %v", err)
			}
			if err := row.call(testwait.Context(t), client); err != nil {
				t.Fatalf("call while connected: %v", err)
			}
			proxy.TakeSubjects(t)
			relayed := proxy.Relayed()
			changed := client.ConnectionChanged()
			proxy.Cut()
			testwait.Receive(t, "the connection drop's event", changed)
			for client.Connected() {
				changed = client.ConnectionChanged()
				if !client.Connected() {
					break
				}
				testwait.Receive(t, "the client to report its connection down", changed)
			}
			for _, phase := range []string{"cut", "restored", "closed"} {
				switch phase {
				case "restored":
					proxy.Restore()
				case "closed":
					client.Close()
				}
				err := row.call(testwait.Context(t), client)
				if !errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrUnacknowledged) {
					t.Errorf("call after %s = %v; want only ErrConnectionEnded, not a retriable loss or an unanswered write", phase, err)
				}
				if subjects := proxy.TakeSubjects(t); len(subjects) != 0 {
					t.Errorf("call after %s sent %v; want no subjects", phase, subjects)
				}
				if got := proxy.Relayed(); got != relayed {
					t.Errorf("connections relayed after %s = %d, want unchanged %d", phase, got, relayed)
				}
				if client.Connected() {
					t.Errorf("client connected after %s; want its one connection ended", phase)
				}
			}
		})
	}
	if errors.Is(ErrConnectionEnded, ErrRequestLostWithConnection) {
		t.Fatal("ErrConnectionEnded matches ErrRequestLostWithConnection")
	}
}

func TestAReadInFlightWhenAClientWithoutReconnectDropsAnswersConnectionEnded(t *testing.T) {
	t.Parallel()
	const stream, subject = "KV_pinned", "$KV.pinned.key"
	for _, row := range []struct {
		name    string
		request string
		call    func(context.Context, *Client) error
	}{
		{"LastBySubject", "$JS.API.STREAM.MSG.GET.KV_pinned", func(ctx context.Context, c *Client) error {
			_, err := c.LastBySubject(ctx, stream, subject)
			return err
		}},
		{"StreamStatus", "$JS.API.STREAM.INFO.KV_pinned", func(ctx context.Context, c *Client) error {
			_, err := c.StreamStatus(ctx, stream, "")
			return err
		}},
		{"ConsumerState", "$JS.API.CONSUMER.INFO.KV_pinned.durable", func(ctx context.Context, c *Client) error {
			_, err := c.ConsumerState(ctx, stream, "durable")
			return err
		}},
		{"RequestOnConnection", "$JS.API.STREAM.INFO.KV_pinned", func(ctx context.Context, c *Client) error {
			_, err := RequestOnConnection(ctx, c, func(bound context.Context) (StreamStatus, error) {
				return c.StreamStatus(bound, stream, "")
			})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, proxy := withoutReconnectClient(t, stream, subject)
			held := proxy.Withhold(row.request, "")
			defer held.Release()
			answered := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { answered <- row.call(ctx, client) }()
			testwait.Receive(t, "the read to be in flight", held.Held())
			proxy.Cut()
			err := testwait.Receive(t, "the read the connection drop ended", answered)
			if !errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrUnacknowledged) {
				t.Fatalf("read in flight = %v; want ErrConnectionEnded alone", err)
			}
		})
	}
}

func TestAClientWithoutReconnectRefusesAForcedReconnect(t *testing.T) {
	t.Parallel()
	client, proxy := withoutReconnectClient(t, "KV_pinned", "$KV.pinned.key")
	consumers := sessionConsumersOn(client, 0, nil)
	relayed := proxy.Relayed()
	if err := consumers.ForceReconnect(); err == nil {
		t.Fatal("ForceReconnect on a client without reconnect succeeded; want a refusal")
	}
	if !client.Connected() || proxy.Relayed() != relayed {
		t.Fatal("the refused ForceReconnect changed the client's connection")
	}
	if _, err := client.PutKey(testwait.Context(t), "pinned", "key", []byte("still connected")); err != nil {
		t.Fatalf("write after a refused ForceReconnect: %v", err)
	}
}

func TestAWriteInFlightWhenAClientWithoutReconnectDropsAnswersUnacknowledged(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		call func(context.Context, *Client) error
	}{
		{"PutKey", func(ctx context.Context, c *Client) error {
			_, err := c.PutKey(ctx, "pinned", "key", []byte("record"))
			return err
		}},
		{"StoreMessage", func(ctx context.Context, c *Client) error {
			_, err := c.StoreMessage(ctx, "KV_pinned", SubjectWrite{Subject: "$KV.pinned.key", Data: []byte("record")}, "publication")
			return err
		}},
		{"PublishCursorAt", func(ctx context.Context, c *Client) error {
			_, err := c.PublishCursorAt(ctx, "$KV.pinned.key", []byte("record"), 0)
			return err
		}},
		{"RequestOnConnection", func(ctx context.Context, c *Client) error {
			_, err := RequestOnConnection(ctx, c, func(bound context.Context) (uint64, error) {
				return c.PutKey(bound, "pinned", "key", []byte("record"))
			})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, proxy := withoutReconnectClient(t, "KV_pinned", "$KV.pinned.key")
			held := proxy.WithholdPublishAck("KV_pinned", 1)
			defer held.Release()
			answered := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { answered <- row.call(ctx, client) }()
			testwait.Receive(t, "the stored write's acknowledgement to be held", held.Held())
			proxy.Cut()
			err := testwait.Receive(t, "the write whose acknowledgement the drop lost", answered)
			if !errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrConnectionEnded) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("write in flight = %v; want ErrUnacknowledged, not ErrConnectionEnded or ErrRequestLostWithConnection", err)
			}
		})
	}
}

func TestConnectRefusesWithoutReconnectBesideConnectInBackground(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	client, err := Connect([]string{proxy.URL()}, answered(t, WithName(t.Name()), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect(), WithConnectInBackground())...)
	if client != nil {
		client.Close()
	}
	if err == nil || client != nil {
		t.Fatalf("Connect without reconnect in the background = %v, %v; want no client and a configuration refusal", client, err)
	}
	if got := proxy.Relayed(); got != 0 {
		t.Fatalf("the refused options dialled %d connections; want none", got)
	}
}

func withoutReconnectClient(t *testing.T, stream, subject string) (*Client, *testnats.Proxy) {
	t.Helper()
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.CreateStream(testwait.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{subject, subject + ".>"}, Storage: jetstream.MemoryStorage}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	client := serverClient(t, proxy.URL(), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect())
	return client, proxy
}
