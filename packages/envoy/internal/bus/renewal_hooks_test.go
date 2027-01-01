//go:build testhooks

package bus

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
)

type gatedCall struct{}

func TestAGatedRequestWhoseConnectionChangesWhileItReadsTheMarkerIsMadeOnTheNewConnection(t *testing.T) {
	t.Parallel()
	const subject = "renewal.gated.probe"
	uri := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)

	var (
		armed, holdEnd, remade atomic.Bool
		sends                  atomic.Int32
		cutFrom                atomic.Uint64
		client                 atomic.Pointer[Client]
		reached                = make(chan struct{})
		letEnd                 = make(chan struct{})
		cutErr                 = make(chan error, 1)
	)
	endLetGo := sync.OnceFunc(func() { close(letEnd) })
	beforeSend := func() {
		if !armed.Load() {
			return
		}
		c := client.Load()
		if gate := c.marker.Load(); gate != nil && gate.admits(c.Connection()) == nil {
			remade.Store(true)
		}
		if sends.Add(1) != 2 {
			return
		}
		conn := c.Connection()
		if err := conn.ForceReconnect(); err != nil {
			cutErr <- err
			return
		}
		cutErr <- testwait.InHelper("the marker read's send", "the connection to come back after the reconnect forced at the marker read", func() bool {
			return conn.IsConnected() && conn.Stats().Reconnects == cutFrom.Load()+1
		})
		holdEnd.Store(true)
	}
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond), withBeforeRequestSend(beforeSend), withLifeEndGate(func() {
		if !holdEnd.CompareAndSwap(true, false) {
			return
		}
		close(reached)
		<-letEnd
	}))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	t.Cleanup(endLetGo)
	client.Store(consumers.client)

	var holding atomic.Bool
	held := make(chan struct{}, 2)
	release := make(chan struct{})
	consumers.client.AddReconnectHook(func(ctx context.Context, _ *natsgo.Conn) error {
		if !holding.Load() {
			return nil
		}
		select {
		case held <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	})
	t.Cleanup(func() { close(release) })
	consumers.GateOnMarker(nil)
	if err := consumers.ReadMarker(ctx); err != nil {
		t.Fatalf("the start's read of the marker: %v", err)
	}

	returned := make(chan struct{})
	responder, err := natsgo.Connect(uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(responder.Close)
	if _, err := responder.Subscribe(subject, func(msg *natsgo.Msg) {
		go func() {
			if !remade.Load() {
				select {
				case <-reached:
					<-returned
				default:
				}
			}
			_ = msg.Respond([]byte("answer"))
		}()
	}); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}

	var requestCtx atomic.Pointer[context.Context]
	publish := func(request context.Context) {
		if request.Value(gatedCall{}) == nil {
			return
		}
		requestCtx.Store(&request)
		if remade.Load() {
			return
		}
		select {
		case <-reached:
		case <-request.Done():
		}
	}
	consumers.client.beforeConfirmedPublish.Store(&publish)
	t.Cleanup(func() { consumers.client.beforeConfirmedPublish.Store(nil) })
	replyWait := func() {
		request := requestCtx.Swap(nil)
		if request == nil || remade.Load() {
			return
		}
		select {
		case <-reached:
			endLetGo()
			<-(*request).Done()
		default:
		}
	}
	consumers.client.replyWaitBegins.Store(&replyWait)
	t.Cleanup(func() { consumers.client.replyWaitBegins.Store(nil) })

	holding.Store(true)
	conn := consumers.client.Connection()
	if !natscred.Renew(ctx, conn) {
		t.Fatal("the planned renewal never read its connection connected again")
	}
	testwait.Receive(t, "the reconnect hooks to run on the renewed connection and hold before the gate's marker read", held)
	cutFrom.Store(conn.Stats().Reconnects)
	armed.Store(true)
	reply, err := consumers.client.requestGated(context.WithValue(ctx, gatedCall{}, true), &natsgo.Msg{Subject: subject, Data: []byte("{}")})
	armed.Store(false)
	holdEnd.Store(false)
	close(returned)

	select {
	case cut := <-cutErr:
		if cut != nil {
			t.Fatalf("UNKNOWN: the reconnect forced at the marker read: %v", cut)
		}
	default:
		t.Fatal("UNKNOWN: no reconnect was forced at the marker read, so the request's connection never changed while it read the marker")
	}
	if err != nil || reply == nil || string(reply.Data) != "answer" {
		answer := "no reply"
		if reply != nil {
			answer = string(reply.Data)
		}
		t.Fatalf("a gated request after a planned renewal, whose connection changed while it read the marker, answered %q, %v; want the answer from the request made on the new connection", answer, err)
	}
}
