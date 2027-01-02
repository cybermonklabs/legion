//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *parentWaitsCloseLive) dispatchCaughtUp() {
	r.t.Helper()
	ctx := r.t.Context()
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		r.t.Fatalf("read the Dispatch consumer %s of the stopped daemon: %v", name, err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		r.t.Fatalf("read the position of the Dispatch consumer %s: %v", name, err)
	}
	if info.NumPending != 0 || info.NumAckPending != 0 {
		r.t.Fatalf("the Dispatch consumer %s of the stopped daemon has %d messages waiting and %d awaiting acknowledgement, want it caught up",
			name, info.NumPending, info.NumAckPending)
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	subject := "notifications.dispatch.issue." + r.child + ".issue.updated"
	if message, err := stream.GetLastMsgForSubject(ctx, subject); err == nil {
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			r.t.Fatalf("decode the stored envelope on %s: %v", subject, err)
		}
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Seq <= 0 {
			r.t.Fatalf("read the issue sequence of the stored envelope on %s: seq %d, %v", subject, event.Seq, err)
		}
		child, _ := r.childAndMirror(r.child)
		if child == nil || event.Seq > child.LastDispatchSeq || message.Sequence > info.AckFloor.Stream {
			r.t.Fatalf("the stream holds an unapplied or unacknowledged envelope on %s at issue sequence %d, stream sequence %d: child %+v, ack floor %d",
				subject, event.Seq, message.Sequence, child, info.AckFloor.Stream)
		}
		r.note("the last stored envelope on %s at issue sequence %d is already applied and acknowledged; the new moves are in HTTP history alone", subject, event.Seq)
	} else if !errors.Is(err, jetstream.ErrMsgNotFound) {
		r.t.Fatalf("read the last envelope on %s: %v", subject, err)
	}
	r.note("the Dispatch consumer %s of the stopped daemon has nothing waiting or awaiting acknowledgement, at stream sequence %d, and the stream holds no new envelope on %s",
		name, info.AckFloor.Stream, subject)
}

func (r *parentWaitsCloseLive) restart(between func()) {
	r.t.Helper()
	r.d.stop()
	r.note("stopped the daemon")
	between()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot(r.tune)
	r.apply = <-r.appliers
	r.note("booted the daemon again on the same store, broker and Dispatch board")
	r.arch.reconnect()
	r.imp.reconnect()
	r.d.tells(r.imp.token, supervise.StreamTurnStart{Claim: r.imp.token, Generation: r.imp.generation})
	testwait.Eventually(r.t, "the implementer's claim working again after the restart", func() bool {
		return claimHeldIn(r.d.claim(r.imp.token), supervise.StateWorking, nil)
	})
}

// reconnect gives the daemon that booted again the first report of the launcher that kept the agent through the restart.
func (c *liveSession) reconnect() {
	c.p.t.Helper()
	c.p.d.tells(c.token, supervise.StreamHello{Claim: c.token, Generation: c.generation})
}
