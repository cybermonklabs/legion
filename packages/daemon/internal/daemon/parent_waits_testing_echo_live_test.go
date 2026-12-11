//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The mirror already shows the daemon's own testing, newer than the child's record, when the real
// checks close commits. The close's own source read finds that testing in Dispatch's event log as
// the daemon's phase echo, so the child keeps its close and the parent keeps its work.
func TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeBeforeTestingEcho(t)
	r.parentKeeps(before, mark, "the child's pending testing echo interrupted its parent after the close")
}

// The testing echo that the close overtook arrives after the close, and the close echo after it.
// Neither event is a move of the child's own: both are the daemon's writes coming back. The close
// sees the mirror at the record's own sequence, so the late echo's own event is the first the
// daemon reads of that testing.
func TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, before, mark := closeUnderTestingEcho(t, false, false)
	r.publishIssue(r.child, "testing", r.key, true)
	testwait.Eventually(t, "the late testing echo to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	child, mirror := r.childAndMirror(r.child)
	r.note("after the late testing echo: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	r.parentKeeps(before, mark, "the late testing echo interrupted the parent after the child's close")
	r.releaseClose()
	testwait.Eventually(t, "the child's done write to reach Dispatch", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done"
	})
	r.parentKeeps(before, mark, "the close echo after the late testing echo interrupted the parent")
	if child, _ := r.childAndMirror(r.child); child == nil || child.Phase != phase.Done || child.Status != "done" {
		t.Fatalf("the child is not closed after both echoes: %+v", child)
	}
}

// closeBeforeTestingEcho brings a child through its merge to verifying (mergeChildToVerifying)
// and commits its checks close before its record applies the echo of the daemon's testing write,
// which a controller listing has already put in the mirror (closeUnderTestingEcho, mirrored). The
// close's done write waits at its outbox barrier. It answers the parent's persisted work and the
// durable outbox mark at the close.
func closeBeforeTestingEcho(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	return closeUnderTestingEcho(t, false, true)
}

// closeUnderTestingEcho is closeBeforeTestingEcho with the close's done write held unrun in the
// outbox (holdDone) where held is set, rather than waiting at its barrier, so no write of the
// daemon's is under way when a proof stops it (parentWaitsCloseLive.restart).
//
// Where mirrored is set, a controller listing puts the daemon's testing in the mirror at the next
// sequence before the close: the close's own source read then finds that testing in Dispatch's
// event log, and the close may consume it. Otherwise the close sees the mirror at the record's own
// sequence, with nothing newer to consume, and the testing first reaches the daemon later, by its
// own event or a restart's listing.
func closeUnderTestingEcho(t *testing.T, held, mirrored bool) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
	if mirrored {
		// A controller listing can observe testing before its issue event reaches the child's record.
		r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: r.seq + 1})
	}
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.DispatchStatus != "retro" || child.LastDispatchSeq != r.seq ||
		mirrored && (mirror.Status != "testing" || mirror.Seq != r.seq+1) || !mirrored && mirror.Seq != r.seq {
		t.Fatalf("the delayed-testing-echo ordering was not established: child %+v, mirror %+v", child, mirror)
	}
	returned := r.imp.takeTask("")
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 || before.deliveryID != returned.DeliveryID ||
		before.deliveryEntry != before.entry || before.confirmed == 0 {
		t.Fatalf("the parent has no confirmed task to preserve: %+v", before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	r.holdDone.Store(held)
	r.holdReads.Store(false)
	if held {
		testwait.Eventually(t, "the checks close to commit with its done write held", func() bool {
			child, _ := r.childAndMirror(r.child)
			return child != nil && child.Phase == phase.Done && child.Status == "done"
		})
		if r.board.wrote(r.child, "done") {
			t.Fatalf("the held done write of %s reached Dispatch: %+v", r.child, r.board.writes())
		}
	} else {
		testwait.Receive(t, "the checks close to commit before its done write", r.closeBlocked)
	}
	child, mirror = r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		!mirrored && (child.DispatchStatus != "retro" || mirror.Seq != child.LastDispatchSeq) {
		t.Fatalf("the checks close did not commit before the testing echo reached the child's record: child %+v, mirror %+v", child, mirror)
	}
	r.note("the checks close committed before the testing echo reached the child's record: record done, DispatchStatus %s at %d, mirror %s at %d",
		child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	return r, before, mark
}

// parentKeeps runs three real admission passes and fails with what when one of them changes the
// parent's persisted work or the durable outbox history holds a parent effect after mark.
func (r *parentWaitsCloseLive) parentKeeps(before parentWaitsWork, mark int64, what string) {
	r.t.Helper()
	for range 3 {
		r.tick()
		if got := r.parentWork(); got != before {
			r.t.Fatalf("%s: got %+v, want %+v", what, got, before)
		}
		r.noParentEffects(mark)
	}
}
