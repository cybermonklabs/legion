//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

<<<<<<< HEAD
||||||| merged common ancestors
//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	r.restart(func() {
		r.publishIssue(r.child, "testing", r.key, true)
		r.board.retainStatusChange(r.child, r.seq, "testing", r.key, true)
		r.board.listing()
	})
	testwait.Eventually(t, "the late testing echo to reach the child's record after the restart", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	child, mirror := r.childAndMirror(r.child)
	r.note("after the restart and the late testing echo: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.Status != "done" {
		t.Fatalf("the late testing echo replaced the committed close across the restart: %+v", child)
	}
	r.parentKeeps(before, mark, "the restart before the late testing echo interrupted the parent")
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's done write to reach Dispatch after the restart", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done"
	})
	r.parentKeeps(before, mark, "the close echo after the restart interrupted the parent")
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the restart holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	echo := r.seq + 1
	r.undisturbed(before, mark, "testing", echo)
	r.restart(func() {
		r.seq = echo
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != echo {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			echo, child, mirror)
	}
	r.note("after the caught-up restart's listing: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "testing" {
		t.Fatalf("the caught-up listing of the daemon's own testing at %d replaced the committed close across the restart: %+v", echo, child)
	}
	r.undisturbed(before, mark, "testing", echo)
	for _, changed := range [][]string{{"title"}, nil} {
		r.restart(func() {
			r.seq++
			r.board.retainIssueUpdate(r.child, r.seq, "testing", r.key, false, changed...)
			r.dispatchCaughtUp()
		})
		child, mirror := r.childAndMirror(r.child)
		if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "testing" || child.LastDispatchSeq != r.seq ||
			mirror.Status != "testing" || mirror.Seq != r.seq {
			t.Fatalf("the caught-up listing of a person's update changing %v replaced the committed close: child %+v, mirror %+v", changed, child, mirror)
		}
		r.undisturbed(before, mark, "testing", r.seq)
	}
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's done write to reach Dispatch after the restart", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done" && mirror.Seq == r.seq
	})
	r.undisturbed(before, mark, "done", r.seq)
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the caught-up restart holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	echo, moved := r.seq+1, r.seq+2
	r.undisturbed(before, mark, "testing", echo)
	r.restart(func() {
		r.seq = moved
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.retainStatusChange(r.child, moved, "in_progress", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != moved {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			moved, child, mirror)
	}
	r.note("after the caught-up restart's listing of the person's move: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Status != "in_progress" || child.DispatchStatus != "in_progress" || mirror.Status != "in_progress" || mirror.Seq != moved {
		t.Fatalf("the caught-up listing hid the person's in_progress at %d behind the daemon's own testing at %d: child %+v, mirror %+v",
			moved, echo, child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's in_progress the caught-up listing applied holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	r.publishIssue(r.child, "testing", r.key, true)
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatalf("read the Dispatch consumer before the person's round trip: %v", err)
	}
	testwait.Eventually(t, "the testing echo to be observed and acknowledged before the person's round trip", func() bool {
		child, mirror := r.childAndMirror(r.child)
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatalf("read the Dispatch consumer's acknowledgement of testing: %v", err)
		}
		return child != nil && child.Phase == phase.Done && child.Status == "done" && child.DispatchStatus == "testing" &&
			child.LastDispatchSeq == r.seq && mirror.Status == "testing" && mirror.Seq == r.seq && info.NumPending == 0 && info.NumAckPending == 0
	})
	observed, away, back := r.seq, r.seq+1, r.seq+2
	r.board.retainStatusChange(r.child, observed, "testing", r.key, true)
	r.undisturbed(before, mark, "testing", observed)
	r.restart(func() {
		r.seq = back
		r.board.retainStatusChange(r.child, away, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, back, "testing", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.DispatchStatus != "testing" || child.LastDispatchSeq != back ||
		mirror.Status != "testing" || mirror.Seq != back {
		t.Fatalf("the caught-up listing treated the person's testing round trip at %d through %d as an edit of the committed close: child %+v, mirror %+v",
			away, back, child, mirror)
	}
	r.note("the person's history-only round trip from testing at %d through in_progress at %d to testing at %d applied: record %s at %d",
		observed, away, back, child.Status, child.LastDispatchSeq)
	r.tick()
	r.heldOn(r.child, "the person's testing round trip the caught-up listing applied holds the parent")
}

=======
//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	r.restart(func() {
		r.publishIssue(r.child, "testing", r.key, true)
		r.board.retainStatusChange(r.child, r.seq, "testing", r.key, true)
		r.board.listing()
	})
	testwait.Eventually(t, "the late testing echo to reach the child's record after the restart", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	child, mirror := r.childAndMirror(r.child)
	r.note("after the restart and the late testing echo: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.ClosedOnChecksAt == nil {
		t.Fatalf("the late testing echo replaced the committed close across the restart: %+v", child)
	}
	r.parentKeeps(before, mark, "the restart before the late testing echo interrupted the parent")
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's close to reach Dispatch after the restart", func() bool { return r.board.askedClose(r.child) })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done"
	})
	r.parentKeeps(before, mark, "the close echo after the restart interrupted the parent")
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the restart holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	echo := r.seq + 1
	r.undisturbed(before, mark, "testing", echo)
	r.restart(func() {
		r.seq = echo
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != echo {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			echo, child, mirror)
	}
	r.note("after the caught-up restart's listing: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" {
		t.Fatalf("the caught-up listing of the daemon's own testing at %d replaced the committed close across the restart: %+v", echo, child)
	}
	r.undisturbed(before, mark, "testing", echo)
	for _, changed := range [][]string{{"title"}, nil} {
		r.restart(func() {
			r.seq++
			r.board.retainIssueUpdate(r.child, r.seq, "testing", r.key, false, changed...)
			r.dispatchCaughtUp()
		})
		child, mirror := r.childAndMirror(r.child)
		if child == nil || child.Phase != phase.Done || child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != r.seq ||
			mirror.Status != "testing" || mirror.Seq != r.seq {
			t.Fatalf("the caught-up listing of a person's update changing %v replaced the committed close: child %+v, mirror %+v", changed, child, mirror)
		}
		r.undisturbed(before, mark, "testing", r.seq)
	}
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's close to reach Dispatch after the restart", func() bool { return r.board.askedClose(r.child) })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done" && mirror.Seq == r.seq
	})
	r.undisturbed(before, mark, "done", r.seq)
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the caught-up restart holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	echo, moved := r.seq+1, r.seq+2
	r.undisturbed(before, mark, "testing", echo)
	r.restart(func() {
		r.seq = moved
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.retainStatusChange(r.child, moved, "in_progress", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != moved {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			moved, child, mirror)
	}
	r.note("after the caught-up restart's listing of the person's move: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Status != "in_progress" || child.DispatchStatus != "in_progress" || mirror.Status != "in_progress" || mirror.Seq != moved {
		t.Fatalf("the caught-up listing hid the person's in_progress at %d behind the daemon's own testing at %d: child %+v, mirror %+v",
			moved, echo, child, mirror)
	}
	r.tick()
	r.heldOn(r.child, "the person's in_progress the caught-up listing applied holds the parent")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive(t *testing.T) {
	r, before, mark := closeUnderTestingEcho(t, true)
	r.publishIssue(r.child, "testing", r.key, true)
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatalf("read the Dispatch consumer before the person's round trip: %v", err)
	}
	testwait.Eventually(t, "the testing echo to be observed and acknowledged before the person's round trip", func() bool {
		child, mirror := r.childAndMirror(r.child)
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatalf("read the Dispatch consumer's acknowledgement of testing: %v", err)
		}
		return child != nil && child.Phase == phase.Done && child.ClosedOnChecksAt != nil && child.DispatchStatus == "testing" &&
			child.LastDispatchSeq == r.seq && mirror.Status == "testing" && mirror.Seq == r.seq && info.NumPending == 0 && info.NumAckPending == 0
	})
	observed, away, back := r.seq, r.seq+1, r.seq+2
	r.board.retainStatusChange(r.child, observed, "testing", r.key, true)
	r.undisturbed(before, mark, "testing", observed)
	r.restart(func() {
		r.seq = back
		r.board.retainStatusChange(r.child, away, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, back, "testing", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.DispatchStatus != "testing" || child.LastDispatchSeq != back ||
		mirror.Status != "testing" || mirror.Seq != back {
		t.Fatalf("the caught-up listing treated the person's testing round trip at %d through %d as an edit of the committed close: child %+v, mirror %+v",
			away, back, child, mirror)
	}
	r.note("the person's history-only round trip from testing at %d through in_progress at %d to testing at %d applied: record %s at %d",
		observed, away, back, child.Status, child.LastDispatchSeq)
	r.tick()
	r.heldOn(r.child, "the person's testing round trip the caught-up listing applied holds the parent")
}

>>>>>>> d4c493a1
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
