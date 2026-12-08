//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAChildCloseBeforeItsTestingEchoKeepsTheParentsTaskLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := newParentWaitsCloseLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.heldOn(r.child, "the merging child holds its parent")
	r.imp.endTurn()
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the parent working again", func(state api.State) bool {
		parent := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && parent.Phase == phase.Implementing && parent.Slot != nil &&
			parent.PhaseEntry > 0 && parent.PhaseEntry == parent.GivenEntry
	})
	testwait.Eventually(t, "Dispatch to accept the child's testing write", func() bool { return r.board.wrote(r.child, "testing") })
	// A controller listing can observe testing before its issue event reaches the child's record.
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
	r.holdReads.Store(false)
	testwait.Receive(t, "the checks close to commit before its done write", r.closeBlocked)
	child, mirror = r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "retro" ||
		mirror.Status != "testing" || !child.Behind(mirror.Seq) {
		t.Fatalf("the close did not precede its testing echo: child %+v, mirror %+v", child, mirror)
	}
	r.note("the checks close committed before the testing echo: record done, DispatchStatus retro at %d, mirror testing at %d",
		child.LastDispatchSeq, mirror.Seq)
	for range 3 {
		r.tick()
		if got := r.parentWork(); got != before {
			t.Fatalf("the child's pending testing echo interrupted its parent after the close: got %+v, want %+v", got, before)
		}
		r.noParentEffects(mark)
	}
}
