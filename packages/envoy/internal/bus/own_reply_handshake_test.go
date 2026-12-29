//go:build unix

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var ownReplyAsks = map[string]func(context.Context, *Client) error{
	"a session access request": func(ctx context.Context, client *Client) error {
		_, err := NewDispatchSessionAccess(client).Request(ctx, DispatchSessionAccessRequest{Session: "asking"})
		return err
	},
	"a read of the privacy answer": func(ctx context.Context, client *Client) error {
		_, err := ReadPrivacyAnswer(ctx, client)
		return err
	},
	"a read of the privacy answer on the own inbox": func(ctx context.Context, client *Client) error {
		_, err := ReadPrivacyAnswerOnOwnInbox(ctx, client)
		return err
	},
	"a write of the privacy answer": func(ctx context.Context, client *Client) error {
		_, err := WritePrivacyAnswer(ctx, client, PrivacyAnswerRestricted, nil)
		return err
	},
}

func watchOwnReplySends(t *testing.T, url string) (asked *nats.Subscription) {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: PrivacyAnswerBucket, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	asked, err = conn.SubscribeSync(DispatchSessionAccessSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return asked
}

func requireNoOwnReplySend(t *testing.T, asked *nats.Subscription, client *Client) {
	t.Helper()
	ctx := testwait.Context(t)
	stored, err := WritePrivacyAnswer(ctx, client, PrivacyAnswerOpen, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stored != 1 {
		t.Errorf("a write after its caller had given up was stored: the first live write is revision %d, want 1", stored)
	}
	if err := client.Connection().Publish(DispatchSessionAccessSubject, []byte("live")); err != nil {
		t.Fatal(err)
	}
	message, err := asked.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(message.Data) != "live" {
		t.Errorf("Dispatch got %s after its caller had given up", message.Data)
	}
}

// TestARequestWhoseCallerHasGivenUpIsNotSent: control: take both looks at ctx out of askOnce.
func TestARequestWhoseCallerHasGivenUpIsNotSent(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	asked := watchOwnReplySends(t, url)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		for name, ask := range ownReplyAsks {
			if err := ask(ended, client); !errors.Is(err, context.Canceled) {
				t.Fatalf("%s under a context that has ended = %v, want context.Canceled", name, err)
			}
		}
	}
	requireNoOwnReplySend(t, asked, client)
}

// TestARequestThatWaitedForTheConnectionPastItsCallerIsNotSent: the caller gives up while the request waits for nats.go's
// connection lock to subscribe its address. Control: take the look at ctx right before the send out of askOnce.
func TestARequestThatWaitedForTheConnectionPastItsCallerIsNotSent(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	asked := watchOwnReplySends(t, testnats.URL(t))
	release := hold.HoldWriteLock(t, client.Connection())
	ctx, cancel := context.WithCancel(context.Background())
	looked := &lookedContext{Context: ctx, looked: make(chan struct{})}
	ended := make(chan error, 1)
	go func() {
		_, err := askOnce(looked, client.Connection(), PrivacyAnswerReplyPrefix, &nats.Msg{Subject: privacyAnswerSubject, Data: []byte(PrivacyAnswerRestricted)})
		ended <- err
	}()
	testwait.Receive(t, "the request's first look at its context", looked.looked)
	cancel()
	release()
	if err := testwait.Receive(t, "the request's end once the lock is free", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("the request = %v, want context.Canceled", err)
	}
	requireNoOwnReplySend(t, asked, client)
}

type lookedContext struct {
	context.Context
	once   sync.Once
	looked chan struct{}
}

func (c *lookedContext) Err() error {
	err := c.Context.Err()
	c.once.Do(func() { close(c.looked) })
	return err
}

// TestARequestOnItsOwnReplyEndsWithItsContextWhileALockIsHeld: nats.go holds its connection lock through a reconnect's
// handshake, and a client holds its own while it waits for that one. A caller can hold a lock too. Controls: call askOnce in
// the caller's own goroutine; take the connection's inbox before askOnOwnReply; let watchConnectionWithin read the client's
// connection in the caller's own goroutine.
func TestARequestOnItsOwnReplyEndsWithItsContextWhileALockIsHeld(t *testing.T) {
	t.Parallel()
	for held, hold := range map[string]func(*testing.T, *Client, *testnats.HandshakeHold) (release func()){
		"a reconnect's handshake": func(t *testing.T, client *Client, hold *testnats.HandshakeHold) func() {
			testnats.OwnConnectTimeout(t, client.Connection())
			heard := heardReconnects(client)
			hold.HoldReconnect(t, client.Connection())
			return func() {
				hold.Release()
				testwait.Receive(t, "the client's reconnect once the handshake is released", heard)
			}
		},
		"the client's lock": func(_ *testing.T, client *Client, _ *testnats.HandshakeHold) func() {
			client.mu.Lock()
			return client.mu.Unlock
		},
	} {
		for name, ask := range ownReplyAsks {
			run := func(name string, marked func(context.Context) context.Context) {
				t.Run(name+" and "+held, func(t *testing.T) {
					t.Parallel()
					client, handshake := heldHandshakeClient(t)
					asked := watchOwnReplySends(t, testnats.URL(t))
					release := sync.OnceFunc(hold(t, client, handshake))
					t.Cleanup(release)
					ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
					defer cancel()
					var err error
					testwait.Returns(t, name+" under a context of 200 ms beside "+held, func() { err = ask(marked(ctx), client) })
					if err == nil {
						t.Fatal("the request was answered past a held lock")
					}
					release()
					requireNoOwnReplySend(t, asked, client)
				})
			}
			run(name, func(ctx context.Context) context.Context { return ctx })
			run(name+" of a caller that holds a lock", WithLockHeld)
		}
	}
}
