//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoppedWindowRequestSendsNothingAfterItsSenderStopped(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := ConnectOwningStream([]string{url}, WithStreamSubjectsRefresh(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_stopped_request_%d", time.Now().UnixNano()))
	silent := testnats.Connect(t, url)
	arrived := make(chan *nats.Msg, 1)
	if _, err := silent.ChanSubscribe(subject, arrived); err != nil {
		t.Fatal(err)
	}
	if err := silent.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	w := client.WindowUntil(nil).(*window)
	subscribed, resume := make(chan struct{}), make(chan struct{})
	resumeLeaf := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(resumeLeaf)
	holdHere := func() {
		close(subscribed)
		<-resume
	}
	w.requestSubscribed.Store(&holdHere)
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	item := contracts.Envelope{EventID: "evt-stopped-request", Topic: subject}
	called := make(chan (<-chan error), 1)
	go func() {
		called <- SenderWithin(stop, w).Request(subject, item, RequestOptions{MsgID: "stopped-request", Timeout: time.Hour})
	}()
	testwait.Receive(t, "the request's leaf to subscribe its inbox before its send", subscribed)
	leaf := testwait.Until(t, "the request's leaf goroutine held after its subscribe", func() (uint64, bool) {
		for _, id := range goroutinetest.Running(".(*window).sendRequest(") {
			if trace, live := goroutinetest.Trace(id); live && strings.Contains(trace, "TestAStoppedWindowRequestSendsNothingAfterItsSenderStopped") {
				return id, true
			}
		}
		return 0, false
	})
	cancel()
	answer := testwait.Receive(t, "Request to answer its sender's stop before its send", called)
	if err := testwait.Receive(t, "the stopped request's outcome", answer); !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.Canceled) {
		t.Fatalf("a request stopped before its send answered %v, want ErrUnacknowledged and context.Canceled", err)
	}
	resumeLeaf()
	testwait.Eventually(t, "the request leaf's actual return after its sender stopped", func() bool { return !goroutinetest.Live(leaf) })
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := silent.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case msg := <-arrived:
		t.Fatalf("the request leaf sent %s after its sender had stopped waiting", msg.Data)
	default:
	}
}

func TestASenderWithinStopEndsItsWindowsWaitToPin(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithWindowClock(clocktest.Held()))
	w := client.WindowUntil(nil).(*window)
	waiting := make(chan struct{})
	entered := sync.OnceFunc(func() { close(waiting) })
	w.connectionWaitEntered.Store(&entered)
	unlock := hold.HoldWriteLock(t, client.Connection())
	t.Cleanup(unlock)
	stop, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	item := contracts.Envelope{Topic: "notifications.dispatch.issue.T-PIN.message.created", EventID: "pin-stop", DedupeKey: "pin-stop", Source: "dispatch"}
	called := make(chan (<-chan error), 1)
	go func() { called <- SenderWithin(stop, w).PublishAsync(item) }()
	testwait.Receive(t, "the send's wait to pin a connection behind the held connection lock", waiting)
	cancel()
	answer := testwait.Receive(t, "PublishAsync to answer its sender's stop while the connection lock still holds its pin", called)
	if err := testwait.Receive(t, "the unpinned send's answer", answer); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnacknowledged) || errors.Is(err, ErrUnavailable) {
		t.Fatalf("a send stopped before its window pinned a connection answered %v, want its stop's error, neither uncertain nor a lost connection", err)
	}
}
