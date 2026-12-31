//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	r.arch.reconnect(false)
	r.imp.reconnect(true)
	testwait.Eventually(r.t, "the implementer's claim working again after the restart", func() bool {
		return claimHeldIn(r.d.claim(r.imp.token), supervise.StateWorking, nil)
	})
}

func (c *liveSession) reconnect(inTurn bool) {
	t := c.p.t
	t.Helper()
	c.p.built.mu.Lock()
	address := c.p.built.address
	c.p.built.mu.Unlock()
	sh := dialShimUntilAcked(t, address, lastLaunch(t, c.p.rt, c.token).BootToken)
	sh.inTurn.Store(inTurn)
	c.sh = sh
	role := c.role
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch got := frame.(type) {
			case shimwire.NegotiateProtocol:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				message := got.Message
				if len(message) > 200 {
					message = message[:200]
				}
				t.Logf("the %s was prompted after the restart: %q", role, message)
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypePrompt, Success: true})
			}
		}
	})
}
