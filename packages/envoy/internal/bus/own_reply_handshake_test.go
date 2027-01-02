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

const ownReplySubject = "envoy.test.own_reply.asked"

var ownReplyAsks = map[string]func(context.Context, *Client) error{
	"a read of the records of moves": func(ctx context.Context, client *Client) error {
		_, err := TransferReads(client).Requests.RequestWithContext(ctx, ownReplySubject, []byte("late"))
		return err
	},
	"a read of the records of moves on the own inbox": func(ctx context.Context, client *Client) error {
		_, err := TransferReadsOnOwnInbox(client).Requests.RequestWithContext(ctx, ownReplySubject, []byte("late"))
		return err
	},
}

func watchOwnReplySends(t *testing.T, url string) *nats.Subscription {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	asked, err := conn.SubscribeSync(ownReplySubject)
	if err != nil {
		t.Fatal(err)
	}
	testnats.RespondOn(t, conn, ownReplySubject, "answered")
	return asked
}

func requireNoOwnReplySend(t *testing.T, asked *nats.Subscription, client *Client) {
	t.Helper()
	if err := client.Connection().Publish(ownReplySubject, []byte("live")); err != nil {
		t.Fatal(err)
	}
	message, err := asked.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if string(message.Data) != "live" {
		t.Errorf("the server got the request %q after its caller had given up", message.Data)
	}
}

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

func TestARequestThatWaitedForTheConnectionPastItsCallerIsNotSent(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t)
	asked := watchOwnReplySends(t, testnats.URL(t))
	release := hold.HoldWriteLock(t, client.Connection())
	ctx, cancel := context.WithCancel(context.Background())
	looked := &lookedContext{Context: ctx, looked: make(chan struct{})}
	ended := make(chan error, 1)
	go func() {
		_, err := askOnce(looked, client.Connection(), TransferReplyPrefix, &nats.Msg{Subject: ownReplySubject, Data: []byte("late")})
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

func TestARequestOnItsOwnReplyEndsWithItsConnectionsClose(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	service, conn := testnats.Connect(t, url), testnats.Connect(t, url)
	t.Cleanup(service.Close)
	t.Cleanup(conn.Close)
	asked, err := service.SubscribeSync(ownReplySubject)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := askOnce(t.Context(), conn, TransferReplyPrefix, &nats.Msg{Subject: ownReplySubject})
		ended <- err
	}()
	if _, err := asked.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if err := testwait.Receive(t, "the end of a request whose connection closed", ended); !errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the request whose connection closed = %v, want nats.ErrConnectionClosed", err)
	}
}

// A connection's drain drains each subscription, and nats.go then ends one a second time that its question has ended
// meanwhile.
func TestAQuestionMayEndWhileItsInboxDrains(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	for drainedFirst := true; drainedFirst; {
		arrived := make(chan *nats.Msg, nats.RequestChanLen)
		replies, err := subscribeReplies(conn, conn.NewInbox(), arrived)
		if err != nil {
			t.Fatal(err)
		}
		if err := replies.Drain(); err != nil {
			t.Fatal(err)
		}
		err = replies.Unsubscribe()
		if drainedFirst = errors.Is(err, nats.ErrBadSubscription); err != nil && !drainedFirst {
			t.Fatal(err)
		}
		testwait.Until(t, "the drain of the inbox to end", func() (bool, bool) {
			draining := replies.IsDraining()
			return draining, !draining
		})
		select {
		case _, open := <-arrived:
			if open {
				t.Fatal("an inbox that nobody wrote to holds a message")
			}
		default:
			t.Fatal("the channel of an inbox that has ended is open")
		}
	}
}

// nats.go holds its connection lock through a reconnect's handshake, and a client holds its own while it waits for that
// one.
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
			t.Run(name+" and "+held, func(t *testing.T) {
				t.Parallel()
				client, handshake := heldHandshakeClient(t)
				asked := watchOwnReplySends(t, testnats.URL(t))
				release := sync.OnceFunc(hold(t, client, handshake))
				t.Cleanup(release)
				ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
				defer cancel()
				var err error
				testwait.Returns(t, name+" under a context of 200 ms beside "+held, func() { err = ask(ctx, client) })
				if err == nil {
					t.Fatal("the request was answered past a held lock")
				}
				release()
				requireNoOwnReplySend(t, asked, client)
			})
		}
	}
}
