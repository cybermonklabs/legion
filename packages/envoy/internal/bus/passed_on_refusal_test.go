//go:build testhooks

package bus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const passedOnSubject = "notifications.passed-on"

type flushBoundClock struct {
	clock.Clock
	bound atomic.Pointer[func()]
}

func (c *flushBoundClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if bound := c.bound.Swap(nil); bound != nil {
		(*bound)()
	}
	return c.Clock.WithTimeout(ctx, d)
}

func TestAnOlderRefusalEndsNoWaitingSendThatTheServerTook(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		request func(overlapRig) overlapRequest
		hides   []connStep
	}{
		{name: "a forward", request: func(rig overlapRig) overlapRequest { return rig.forward }},
		{name: "a forward after a slow consumer", request: func(rig overlapRig) overlapRequest { return rig.forward }, hides: []connStep{slowConsumer}},
		{name: "a confirmed request", request: func(rig overlapRig) overlapRequest { return rig.confirmed }},
		{name: "a core request", request: func(rig overlapRig) overlapRequest { return rig.core }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			flushes := &flushBoundClock{Clock: clock.Real()}
			rig := overlapRig{grant: testnats.StartNkeyGranted(t, public, "_INBOX.>")}
			client, err := Connect([]string{rig.grant.URL}, WithEnvironment(testnats.SeedOnly(seed)), WithWindowClock(flushes))
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			rig.client = client
			conn, taken := client.Connection(), make(chan *nats.Msg, 1)
			if _, err := conn.ChanSubscribe(passedOnSubject, taken); err != nil {
				t.Fatalf("subscribe to the sends that the server takes: %v", err)
			}
			release, handled := holdErrors(t, conn)
			drawRefusal(t, conn, passedOnSubject)
			for _, hide := range row.hides {
				hide(t, conn)
			}
			rig.grant.Grant(t, "_INBOX.>", passedOnSubject)
			refuseAnother := func() { _ = conn.Publish(hidingSubject, nil) }
			flushes.bound.Store(&refuseAnother)

			answered := make(chan error, 1)
			go func() {
				_, err := row.request(rig)(testwait.Context(t), passedOnSubject)
				answered <- err
			}()
			sent := testwait.Receive(t, "the server to take the send", taken)
			testwait.Eventually(t, "the server to refuse the publish beside it", func() bool { return publishDenial(conn.LastError(), hidingSubject) != nil })
			release()
			for publishDenial(testwait.Receive(t, "the client to handle the refusal beside it", handled), hidingSubject) == nil {
			}
			testwait.Quiet(t, "an answer to the waiting send before its receiver's", answered, 500*time.Millisecond,
				"an older refusal that counts ends the send once the client has handled the last error")
			if err := sent.Respond([]byte(`{"stream":"passed-on","seq":1}`)); err != nil {
				t.Fatalf("answer the send: %v", err)
			}
			if err := testwait.Receive(t, "the answer to the send", answered); err != nil {
				t.Fatalf("the answered send ended with %v", err)
			}
		})
	}
}
