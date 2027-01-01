//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestCoreProbeKeepsConnectionLossAfterItsDeadline(t *testing.T) {
	t.Parallel()
	for _, cut := range []bool{true, false} {
		name := "connection_lost_before_deadline"
		if !cut {
			name = "published_unanswered_control"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, responder := requestCoreClient(t)
			const target = "ses_probe_failure_facts"
			requests := make(chan *nats.Msg, 1)
			if _, err := responder.ChanSubscribe(DeliverSubject(target), requests); err != nil {
				t.Fatalf("subscribe the silent probe receiver: %v", err)
			}
			flushConn(t, "the silent probe receiver", responder)

			fake := clocktest.New(time.Now())
			parent, releaseParent := clock.WithShownDeadline(testwait.Context(t))
			defer releaseParent()
			ctx, cancel := fake.WithTimeout(parent, time.Second)
			defer cancel()
			captured := make(chan context.Context, 1)
			before := func(requestCtx context.Context) { captured <- requestCtx }
			client.beforeConfirmedPublish.Store(&before)
			waiting, goOn := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(goOn) })
			wait := func() {
				close(waiting)
				<-goOn
			}
			client.replyWaitBegins.Store(&wait)
			call := runCall(func() (*nats.Msg, error) {
				return client.RequestCore(ctx, DeliverSubject(target), SessionReplySubject(nats.NewInbox(), target), probeHeader)
			})
			t.Cleanup(func() {
				release()
				cancel()
				call.await(t, "the probe to stop during cleanup")
				client.beforeConfirmedPublish.Store(nil)
				client.replyWaitBegins.Store(nil)
			})
			requestCtx := testwait.Receive(t, "the probe's watched context", captured)
			testwait.Receive(t, "the confirmed probe to reach its reply wait", waiting)
			testwait.Receive(t, "the silent receiver to receive the published probe", requests)
			if cut {
				if err := client.Connection().ForceReconnect(); err != nil {
					t.Fatalf("cut the probe's connection: %v", err)
				}
				testwait.Receive(t, "connection loss to cancel the watched request", requestCtx.Done())
				if !errors.Is(context.Cause(requestCtx), ErrRequestLostWithConnection) || ctx.Err() != nil {
					t.Fatalf("before the deadline: request cause %v, probe error %v; want connection loss alone", context.Cause(requestCtx), ctx.Err())
				}
			}
			fake.Advance(time.Second)
			if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Fatalf("the probe's bound did not pass: %v", ctx.Err())
			}
			release()
			reply, err := call.await(t, "the probe to answer after its bound")
			if cut {
				if reply != nil || !errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, ErrNoReply) || RequestUnsent(err) {
					t.Fatalf("the published probe lost before its deadline answered %v, %v; want a sent connection loss, not silence", reply, err)
				}
			} else if reply != nil || !errors.Is(err, ErrNoReply) || !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrRequestLostWithConnection) {
				t.Fatalf("the published unanswered probe answered %v, %v; want silence at its deadline", reply, err)
			}
		})
	}
}

func TestCoreProbeReturnsAQueuedReplyAfterItsDeadline(t *testing.T) {
	t.Parallel()
	client, responder := requestCoreClient(t)
	const target = "ses_probe_queued_facts"
	requests := make(chan *nats.Msg, 1)
	if _, err := responder.ChanSubscribe(DeliverSubject(target), requests); err != nil {
		t.Fatalf("subscribe the probe receiver: %v", err)
	}
	flushConn(t, "the probe receiver", responder)
	fake := clocktest.New(time.Now())
	parent, releaseParent := clock.WithShownDeadline(testwait.Context(t))
	defer releaseParent()
	ctx, cancel := fake.WithTimeout(parent, time.Second)
	defer cancel()
	waiting, goOn := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(goOn) })
	wait := func() {
		close(waiting)
		<-goOn
	}
	client.replyWaitBegins.Store(&wait)
	call := runCall(func() (*nats.Msg, error) {
		return client.RequestCore(ctx, DeliverSubject(target), SessionReplySubject(nats.NewInbox(), target), probeHeader)
	})
	defer func() {
		release()
		cancel()
		call.await(t, "the queued probe to stop")
		client.replyWaitBegins.Store(nil)
	}()
	testwait.Receive(t, "the confirmed probe to reach its reply wait", waiting)
	request := testwait.Receive(t, "the probe to reach its receiver", requests)
	if err := request.Respond([]byte("answer")); err != nil {
		t.Fatalf("answer the probe: %v", err)
	}
	flushConn(t, "the probe receiver's answer", responder)
	flushConn(t, "the queued answer on the listener connection", client.Connection())
	fake.Advance(time.Second)
	release()
	reply, err := call.await(t, "the probe to return its queued answer")
	if err != nil || reply == nil || string(reply.Data) != "answer" {
		t.Fatalf("a reply queued before the deadline answered %v, %v; want the queued answer", reply, err)
	}
}
