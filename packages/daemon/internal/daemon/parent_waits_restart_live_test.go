//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The daemon restarts after a child's checks close commits, with the mirror at the record's own
// sequence, and before Dispatch echoes the daemon's earlier testing write, with the close's done
// write not made yet. Dispatch's event log has held that testing since the write landed. While no
// daemon runs, its echo reaches the stream, and Dispatch's listing shows the child at testing with
// its event log run to it. The boot's listing finds the child behind that log while the Dispatch
// consumer is short of the stream position the boot measured, so admission would hold its summary
// (admit's Reconcile, applySummary with hold) and its pass would read the mirror's newer testing.
// The listing's own read of the child's log after its record finds the daemon's testing, so the
// workflow first records that reading with the committed done kept (workflow's
// KeepListedClosedReadings, echoUnderClose), and the echo the consumer applies later is outdated
// by it. The parent keeps its phase, phase entry, slot and confirmed task across the
// restart, the late echo, the done write and the close echo, and a person's reopen after both
// echoes still holds it.
func TestARestartBeforeTheLateTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeUnderTestingEcho(t, true, false)
	echo := r.retainedStatus("testing", false)
	r.restart(func() {
		r.sendRetained(echo)
		r.seq = echo.seq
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
	// A person's reopen after both echoes is a move of the child's own, and it holds the parent.
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the restart holds the parent")
}

// The same restart, but the stream never carries the echo of the daemon's testing write: only
// Dispatch's event log holds it, as that log holds every event of the issue, and the listing shows
// the child at testing with its log run to the echo. The close saw the mirror at the record's own
// sequence, so this listing is the first the daemon reads of that testing. No envelope reaches the
// stream while no daemon runs, so the Dispatch consumer stands caught up at the boot
// (dispatchCaughtUp) and admission applies the boot's listing at once (admit's Reconcile). The
// listing's preparation reads the child's log over the HTTP route, since its record holds a close
// committed, and the newest status change at or below the listing's sequence is the daemon's own
// (listedWrite): the listed testing is the echo it is, and the record keeps the committed done at
// the listing's sequence. The parent keeps its phase, phase entry, slot, admission place and
// confirmed task, with no parent effect in the durable outbox history, before the restart and
// after it. Two further caught-up restarts show a person's title edit and same-status write,
// without a new status change: neither replaces the done or interrupts the parent. The done write
// and its echo still preserve the parent's work, and a person's reopen after both echoes still
// holds it.
func TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheParentsTaskLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeUnderTestingEcho(t, true, false)
	echo := r.seq + 1
	r.parentKeeps(before, mark, "the checks close interrupted the parent before the caught-up restart")
	r.restart(func() {
		// The daemon's testing has stood in the log at echo since its write landed (mergeChildToVerifying).
		r.seq = echo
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
	// The old testing change stays in HTTP history, below EventsAfter's lower bound. Each new
	// update advances the listing, but changes no status and must not reuse movement authority.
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
	// A person's reopen after both echoes is a move of the child's own, and it holds the parent.
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	r.tick()
	r.heldOn(r.child, "the person's reopen after the caught-up restart holds the parent")
}

// The same caught-up restart, but a person moved the closed child to in_progress after the echo of
// the daemon's testing write, and the stream carries neither event: Dispatch's event log holds
// both, and the listing shows in_progress with the log run to the person's move. The close saw the
// mirror at the record's own sequence, so this listing is the first the daemon reads of either. The
// listing's preparation reads the log as above, and the newest status change at or below the
// listing's sequence is the person's, so the listed fact carries no daemon author (listedWrite)
// though the daemon wrote the status before it, and the listing applies the move as the move's own
// event would: the record takes in_progress at the listing's sequence, and the open child holds its
// parent at the next admission pass.
func TestACaughtUpRestartListingOfAPersonsMoveHoldsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeUnderTestingEcho(t, true, false)
	echo, moved := r.seq+1, r.seq+2
	r.parentKeeps(before, mark, "the checks close interrupted the parent before the person's move")
	r.restart(func() {
		r.seq = moved
		// The daemon's testing has stood in the log at echo since its write landed (mergeChildToVerifying).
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

// A testing echo is first applied through the real consumer, leaving the committed done and the
// last observed Dispatch status testing. A person then moves away and back while no daemon runs,
// with both moves retained only in HTTP history. The naturally caught-up listing must apply that
// person's testing even though its endpoint equals the record's last observed Dispatch status.
func TestACaughtUpRestartListingOfAPersonsRoundTripHoldsTheParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeUnderTestingEcho(t, true, false)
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
	// The daemon's testing at observed has stood in the log since its write landed (mergeChildToVerifying).
	observed, away, back := r.seq, r.seq+1, r.seq+2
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

// dispatchCaughtUp fails unless the stopped daemon's Dispatch consumer stands caught up as the next
// boot's reconcile reads it, and the child's new moves are in Dispatch's event log alone: the
// consumer has no message waiting to be delivered and none awaiting its acknowledgement, and the
// stream holds no child issue.updated envelope newer than the record's applied issue sequence.
// An older, already acknowledged testing echo may remain stored. The reconcile then reads the
// consumer idle (intake.Consumers.ReconcilePosition: nothing pending or awaiting an acknowledgement,
// and no message stored after the consumer's delivered sequence on its subjects), its position has
// reached every target (intake.DispatchConsumerPosition.Reached), and admission applies the boot's
// listing at once rather than holding the child's summary for the consumer (admit's Reconcile).
// It reads JetStream and the record alone, setting nothing in the daemon to force catch-up.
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

// restart stops the daemon, runs between while none runs, and boots the next daemon on the same
// store, broker, board and seams (tune), as a deploy restarts it. The parent's architect and
// implementer reconnect with the boot tokens of their launches, as their panes' shims do, the
// implementer still in the turn of its confirmed task. restart returns once the daemon holds the
// implementer's claim working again.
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
		return r.d.claim(r.imp.token).State == string(supervise.StateWorking)
	})
}

// reconnect dials the daemon that runs now with the boot token of this claim's latest launch, as
// the pane's shim does after a daemon restart, and answers the daemon's negotiation and state
// questions on the new connection from then on, streaming while inTurn. A prompt on it is
// acknowledged and logged: what the parent's work must keep is judged on the store (parentWork,
// noParentEffects), not on what reached the connection.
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
