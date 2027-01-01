//go:build testhooks

package bus_test

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARequestNobodyAnswersIsNotAcknowledgedWithinItsTimeout(t *testing.T) {
	t.Parallel()
	const timeout = time.Hour
	armed := make(chan time.Time, 1)
	expired := make(chan struct{}, 1)
	flushed := make(chan struct{})
	_, _, client := requestClient(t, bus.WithRequestExpiry(func(deadline time.Time) (<-chan struct{}, func()) {
		armed <- deadline
		return expired, func() { close(flushed) }
	}))
	const subject = "notifications.role.request-nobody"
	sentAfter := time.Now()
	outcome := client.WindowUntil(nil).Request(subject, forwardEnvelope("nobody"), bus.RequestOptions{MsgID: bus.ForwardMsgID("nobody", subject), Timeout: timeout})
	deadline := testwait.Receive(t, "the Request to arm its timeout", armed)
	if deadline.Before(sentAfter.Add(timeout)) || deadline.After(time.Now().Add(timeout)) {
		t.Fatalf("the Request armed deadline %s, want its %s timeout after the send", deadline, timeout)
	}
	select {
	case <-flushed:
	case err := <-outcome:
		t.Fatalf("the unanswered Request ended before its flush: %v", err)
	case <-testwait.Context(t).Done():
		t.Fatal("the unanswered Request did not flush")
	}
	select {
	case err := <-outcome:
		t.Fatalf("the unanswered Request ended before its expiry: %v", err)
	default:
	}
	expired <- struct{}{}
	if err := answerOf(t, outcome); !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrUnavailable) {
		t.Fatalf("an unanswered Request returned %v, want ErrNotAcknowledged, not ErrUnavailable", err)
	}
}

func TestAnUnansweredRequestSaysWhetherItsPublishWasConfirmed(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server, _, client := requestClient(t, bus.WithRequestExpiry(func(time.Time) (<-chan struct{}, func()) {
		switch requests.Add(1) {
		case 1:
			expired := make(chan struct{}, 1)
			expired <- struct{}{}
			return expired, nil
		case 2:
			expired := make(chan struct{}, 1)
			return expired, func() { expired <- struct{}{} }
		}
		return nil, nil
	}))
	window := client.WindowUntil(nil)

	for _, name := range []string{"confirmed", "confirmed-flushed-first"} {
		subject := "notifications.role.request-" + name
		err := answerOf(t, window.Request(subject, forwardEnvelope(name),
			bus.RequestOptions{MsgID: bus.ForwardMsgID(name, subject), Timeout: time.Hour}))
		if !errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrPublishUnconfirmed) {
			t.Fatalf("an unanswered Request (%s) whose publish was confirmed returned %v, want ErrNotAcknowledged and not ErrPublishUnconfirmed", name, err)
		}
	}

	thaw := server.Freeze(t)
	err := answerOf(t, window.Request("notifications.role.request-unconfirmed", forwardEnvelope("unconfirmed"),
		bus.RequestOptions{MsgID: bus.ForwardMsgID("unconfirmed", "notifications.role.request-unconfirmed"), Timeout: 500 * time.Millisecond}))
	connected := client.Connected()
	thaw()
	if !connected {
		t.Fatal("the client lost its connection while the server was frozen; the Request says nothing about an unconfirmed flush")
	}
	if !errors.Is(err, bus.ErrPublishUnconfirmed) || !errors.Is(err, bus.ErrNotAcknowledged) {
		t.Fatalf("an unanswered Request whose flush ran out of time returned %v, want ErrNotAcknowledged wrapping ErrPublishUnconfirmed", err)
	}
}

func TestARequestWhoseConnectionIsLostAnswersUnavailable(t *testing.T) {
	t.Parallel()
	lost := make(chan struct{})
	var sleepsOn atomic.Pointer[<-chan struct{}]
	server, _, client := requestClient(t,
		bus.WithBeforeRequestFlush(func() { <-lost }),
		bus.WithBeforeRequestWait(func(loss <-chan struct{}) { sleepsOn.Store(&loss) }))
	heard := make(chan struct{})
	client.AddDisconnectHook(sync.OnceFunc(func() { close(heard) }))
	release := make(chan struct{})
	endLife := sync.OnceFunc(func() { close(release) })
	t.Cleanup(endLife)
	bus.BeforeReportEndsLife(client.Connection(), func() { <-release })
	window := client.WindowUntil(nil)

	pending := window.Request("notifications.role.request-lost", forwardEnvelope("lost"), bus.RequestOptions{MsgID: bus.ForwardMsgID("lost", "notifications.role.request-lost"), Timeout: 24 * time.Hour})
	server.Stop(t)
	testwait.Until(t, "the client to see the stopped server's connection lost", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "the client holds no connection", true
		}
		status := conn.Status()
		return "the client's connection is " + status.String(), status != natsgo.CONNECTED
	})
	close(lost)
	testwait.Receive(t, "the client's disconnect hooks to run", heard)
	testwait.Until(t, "the request's wait to sleep on a loss it has not seen", func() (string, bool) {
		loss := sleepsOn.Load()
		if loss == nil {
			return "the wait has not slept yet", false
		}
		select {
		case <-*loss:
			return "the wait sleeps on a loss it has seen, and wakes", false
		default:
			return "the wait sleeps on a loss it has not seen", true
		}
	})
	endLife()
	select {
	case err := <-pending:
		if !errors.Is(err, bus.ErrUnavailable) || errors.Is(err, bus.ErrNotAcknowledged) {
			t.Fatalf("a Request whose connection was lost returned %v, want ErrUnavailable", err)
		}
	case <-time.After(requestLostAnswerWithin):
		t.Fatalf("a Request whose window's life ended after the client heard of the loss gave no answer within %s, want ErrUnavailable at the life's end", requestLostAnswerWithin)
	}

	select {
	case err := <-window.Request("notifications.role.request-lost", forwardEnvelope("after"), bus.RequestOptions{MsgID: bus.ForwardMsgID("after", "notifications.role.request-lost")}):
		if !errors.Is(err, bus.ErrUnavailable) {
			t.Fatalf("a Request on a lost window answered %v, want ErrUnavailable", err)
		}
	default:
		t.Fatal("a Request on a lost window returned with no answer, as if it had sent something")
	}
}

func TestARequestAFullStreamRefusesIsAnsweredByThatRefusalAtOnce(t *testing.T) {
	t.Parallel()
	const (
		limit   = 16 << 10
		timeout = 5 * time.Second
	)
	_, _, client := requestClient(t, bus.WithStreamMaxBytes(limit), bus.WithRequestExpiry(func(time.Time) (<-chan struct{}, func()) {
		return make(chan struct{}), nil
	}))
	bustest.FillStream(t, client)

	holder := contracts.LegacyAgentSubject("ses_request_full")
	item := forwardEnvelope("full")
	err := answerOf(t, client.WindowUntil(nil).Request(holder, item,
		bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, holder), Timeout: timeout}))
	if !errors.Is(err, bus.ErrStreamFull) || errors.Is(err, bus.ErrNotAcknowledged) || errors.Is(err, bus.ErrRefused) {
		t.Fatalf("a Request the full stream refused = %v, want bus.ErrStreamFull and neither bus.ErrNotAcknowledged nor bus.ErrRefused", err)
	}
	t.Logf("the full stream's refusal answered the Request: %v", err)
}
