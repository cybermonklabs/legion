//go:build e2e

package daemon

<<<<<<< HEAD
||||||| merged common ancestors
import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeBeforeTestingEcho(t)
	r.parentKeeps(before, mark, "the child's pending testing echo interrupted its parent after the close")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeBeforeTestingEcho(t)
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

func closeBeforeTestingEcho(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	return closeUnderTestingEcho(t, false)
}

func closeUnderTestingEcho(t *testing.T, held bool) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: r.seq + 1})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.DispatchStatus != "retro" || child.LastDispatchSeq != r.seq ||
		mirror.Status != "testing" || mirror.Seq != r.seq+1 {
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
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "retro" ||
		mirror.Status != "testing" || !child.Behind(mirror.Seq) {
		t.Fatalf("the close did not precede its testing echo: child %+v, mirror %+v", child, mirror)
	}
	r.note("the checks close committed before the testing echo: record done, DispatchStatus retro at %d, mirror testing at %d",
		child.LastDispatchSeq, mirror.Seq)
	return r, before, mark
}

=======
import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeBeforeTestingEcho(t)
	r.parentKeeps(before, mark, "the child's pending testing echo interrupted its parent after the close")
}

//nolint:paralleltest // this proof owns the NATS stream and daemon log supplied by its runner.
func TestALateTestingEchoAfterTheChildCloseKeepsTheParentsTaskLive(t *testing.T) {
	r, before, mark := closeBeforeTestingEcho(t)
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
	testwait.Eventually(t, "the child's close to reach Dispatch", func() bool { return r.board.askedClose(r.child) })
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

func closeBeforeTestingEcho(t *testing.T) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	return closeUnderTestingEcho(t, false)
}

func closeUnderTestingEcho(t *testing.T, held bool) (*parentWaitsCloseLive, parentWaitsWork, int64) {
	t.Helper()
	r := newParentWaitsCloseLive(t)
	r.mergeChildToVerifying()
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: r.seq + 1})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.DispatchStatus != "retro" || child.LastDispatchSeq != r.seq ||
		mirror.Status != "testing" || mirror.Seq != r.seq+1 {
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
			return child != nil && child.Phase == phase.Done && child.ClosedOnChecksAt != nil
		})
		if r.board.askedClose(r.child) {
			t.Fatalf("the held close of %s reached Dispatch: %+v", r.child, r.board.closeRequestsOf(r.child))
		}
	} else {
		testwait.Receive(t, "the checks close to commit before its done write", r.closeBlocked)
	}
	child, mirror = r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.ClosedOnChecksAt == nil || child.DispatchStatus != "retro" ||
		mirror.Status != "testing" || !child.Behind(mirror.Seq) {
		t.Fatalf("the close did not precede its testing echo: child %+v, mirror %+v", child, mirror)
	}
	r.note("the checks close committed before the testing echo: record done, DispatchStatus retro at %d, mirror testing at %d",
		child.LastDispatchSeq, mirror.Seq)
	return r, before, mark
}

>>>>>>> d4c493a1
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
