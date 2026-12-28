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

var ownReplyRequests = map[string]func(context.Context, *Client) error{
	"a session access request": func(ctx context.Context, client *Client) error {
		_, err := NewDispatchSessionAccess(client).Request(ctx, DispatchSessionAccessRequest{Session: "asking"})
		return err
	},
	"a read of the privacy answer": func(ctx context.Context, client *Client) error {
		_, err := ReadPrivacyAnswer(ctx, client)
		return err
	},
	"a write of the privacy answer": func(ctx context.Context, client *Client) error {
		_, err := WritePrivacyAnswer(ctx, client, PrivacyAnswerRestricted, nil)
		return err
	},
}

// ownReplySends is where a request of ownReplyRequests would leave a mark: the bucket, and a subscription to the session
// access requests.
type ownReplySends struct {
	js    nats.JetStreamContext
	asked *nats.Subscription
}

func watchOwnReplySends(t *testing.T, url string) ownReplySends {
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
	asked, err := conn.SubscribeSync(DispatchSessionAccessSubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return ownReplySends{js: js, asked: asked}
}

// requireNone sends one marked message to each place over client's connection, behind whatever client sent before.
func (s ownReplySends) requireNone(t *testing.T, client *Client) {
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
	message, err := s.asked.NextMsgWithContext(ctx)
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
	sends := watchOwnReplySends(t, url)
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for range 20 {
		for name, ask := range ownReplyRequests {
			if err := ask(ended, client); !errors.Is(err, context.Canceled) {
				t.Fatalf("%s under a context that has ended = %v, want context.Canceled", name, err)
			}
		}
	}
	sends.requireNone(t, client)
}

// TestARequestThatWaitedForTheConnectionPastItsCallerIsNotSent: the caller gives up while the request waits for nats.go's
// connection lock to subscribe its address. Control: take the look at ctx right before the send out of askOnce.
func TestARequestThatWaitedForTheConnectionPastItsCallerIsNotSent(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	sends := watchOwnReplySends(t, testnats.URL(t))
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
	sends.requireNone(t, client)
}

// lookedContext closes looked once its first Err has been answered.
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

// TestARequestOnItsOwnReplyEndsWithItsContextDuringAHeldHandshake: nats.go holds its connection lock through a reconnect's
// handshake. Control: call askOnce in the caller's own goroutine.
func TestARequestOnItsOwnReplyEndsWithItsContextDuringAHeldHandshake(t *testing.T) {
	t.Parallel()
	for name, ask := range ownReplyRequests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, hold := heldHandshakeClient(t)
			sends := watchOwnReplySends(t, testnats.URL(t))
			testnats.OwnConnectTimeout(t, client.Connection())
			heard := heardReconnects(client)
			hold.HoldReconnect(t, client.Connection())
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			var err error
			testwait.Returns(t, name+" under a context of 200 ms while the handshake is held", func() { err = ask(ctx, client) })
			if err == nil {
				t.Fatal("the request was answered through a held handshake")
			}
			hold.Release()
			testwait.Receive(t, "the client's reconnect once the handshake is released", heard)
			sends.requireNone(t, client)
		})
	}
}
