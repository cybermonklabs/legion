package bus

import (
	"context"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestEachRequestFormAnswersEachConnectionEvent verifies that each request form returns a reply
// that was already queued in its inbox when the connection watch cancels the wait for a connection
// loss, rather than discarding the arrived reply as ErrRequestLostWithConnection.
func TestEachRequestFormAnswersEachConnectionEvent(t *testing.T) {
	t.Parallel()

	const wantReply = "the stored value"

	forms := []struct {
		name string
		call func(ctx context.Context, client *Client, subject string) (*nats.Msg, error)
	}{
		{
			name: "requestConfirmed",
			call: func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
				return client.requestConfirmed(ctx, subject, []byte("{}"))
			},
		},
		{
			name: "RequestCore",
			call: func(ctx context.Context, client *Client, subject string) (*nats.Msg, error) {
				return client.RequestCore(ctx, subject, client.Connection().NewInbox(), probeHeader)
			},
		},
	}

	for _, form := range forms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			t.Run("reply_already_queued_when_connection_is_lost", func(t *testing.T) {
				uri := testnats.URL(t)
				client := serverClient(t, uri)
				conn := client.Connection()

				responder := testnats.Connect(t, uri)
				t.Cleanup(responder.Close)

				const subject = "queued-reply.request"
				responded := make(chan struct{}, 1)
				if _, err := responder.Subscribe(subject, func(msg *nats.Msg) {
					if err := msg.Respond([]byte(wantReply)); err == nil {
						responded <- struct{}{}
					}
				}); err != nil {
					t.Fatalf("subscribe responder: %v", err)
				}
				if err := responder.Flush(); err != nil {
					t.Fatalf("flush responder subscription: %v", err)
				}

				waiting := make(chan struct{}, 1)
				goOn := make(chan struct{})
				release := sync.OnceFunc(func() { close(goOn) })
				replyWait := func() {
					waiting <- struct{}{}
					<-goOn
				}
				client.replyWaitBegins.Store(&replyWait)
				t.Cleanup(func() { client.replyWaitBegins.Store(nil) })

				reqCtx, cancelReq := context.WithCancel(testwait.Context(t))
				call := runCall(func() (*nats.Msg, error) {
					return form.call(reqCtx, client, subject)
				})
				t.Cleanup(func() {
					release()
					cancelReq()
					testwait.Receive(t, "the request goroutine to return during cleanup", call.done)
				})

				awaitFact := func(what string, fact <-chan struct{}) {
					t.Helper()
					select {
					case <-fact:
					case <-call.done:
						t.Fatalf("control: %s returned early while waiting for %s: reply=%v err=%v", form.name, what, call.value, call.err)
					case <-reqCtx.Done():
						t.Fatalf("control: gave up waiting for %s at the test's deadline", what)
					}
				}
				awaitFact("request to begin reply wait", waiting)
				awaitFact("responder to answer request", responded)

				// The server delivers the responder's reply before answering the client's flush,
				// so the reply bytes are queued in the request's inbox once both flushes pass.
				if err := responder.Flush(); err != nil {
					t.Fatalf("control: flush responder reply: %v", err)
				}
				if err := conn.Flush(); err != nil {
					t.Fatalf("control: flush client connection: %v", err)
				}

				beforeReconnects := conn.Stats().Reconnects
				reconnected := make(chan struct{}, 1)
				client.AddReconnectHook(func(_ context.Context, nc *nats.Conn) error {
					if nc.Stats().Reconnects > beforeReconnects {
						select {
						case reconnected <- struct{}{}:
						default:
						}
					}
					return nil
				})
				if err := conn.ForceReconnect(); err != nil {
					t.Fatalf("control: force reconnect: %v", err)
				}
				awaitFact("client reconnect hook to observe the reconnect event", reconnected)

				release()
				reply, err := call.await(t, form.name+" to return queued reply")
				var got []byte
				if reply != nil {
					got = reply.Data
				}
				if err != nil || string(got) != wantReply {
					t.Fatalf("%s returned %q, %v when reply was already queued at connection loss; want %q, nil", form.name, string(got), err, wantReply)
				}
			})
		})
	}
}
