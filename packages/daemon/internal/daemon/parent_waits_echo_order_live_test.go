//go:build e2e

package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A person reopens the child after Dispatch took the daemon's done write, and a controller
// listing puts that reopen in the mirror before the child's record applies the close echo. Once
// the close echo and then the reopen reach the record, the reopen holds the parent.
func TestAReopenSeenBeforeTheCloseEchoHoldsTheParentOnceTheEchoAppliesLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := newParentWaitsCloseLive(t)
	r.mergedChildReturnsTheParent()
	r.holdReads.Store(false)
	testwait.Receive(t, "the checks close to commit before its done write", r.closeBlocked)
	r.releaseClose()
	testwait.Eventually(t, "the child's done write to reach Dispatch", func() bool { return r.board.wrote(r.child, "done") })
	reopen := r.seq + 2
	r.board.place(r.child, "todo", r.key, false)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "todo", Seq: reopen})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "done" || child.DispatchStatus != "testing" || mirror.Status != "todo" || mirror.Seq != reopen {
		t.Fatalf("the reopen-before-close-echo ordering was not established: child %+v, mirror %+v", child, mirror)
	}
	r.note("reopen in the mirror before the close echo: record done, DispatchStatus %s at %d; mirror todo at %d; parent %+v",
		child.DispatchStatus, child.LastDispatchSeq, mirror.Seq, r.parentWork())
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq
	})
	if _, mirror := r.childAndMirror(r.child); mirror.Status != "todo" || mirror.Seq != reopen {
		t.Fatalf("the close echo replaced the newer reopen in the mirror: %+v", mirror)
	}
	r.tick()
	r.heldOn(r.child, "the reopen seen before the close echo holds the parent once the close echo applies")
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the reopen to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == reopen && child.Phase != phase.Done && record.InWorkflow(*child)
	})
	for range 3 {
		r.tick()
		r.heldOn(r.child, "the applied reopen still holds the parent")
	}
}

// A person moves the closed child to in_progress after its record applied the daemon's testing
// echo, while the close's done write stays unrun, so neither the close echo nor the move's own
// event reaches the record. The actual controller reading puts that in_progress in the mirror,
// and the newest status change Dispatch's event log holds at or below it is the person's, not the
// daemon's. The parent waits on the child before the move's event applies, with the child still
// recorded done, and stays held once the event applies, the close echo still withheld.
func TestAPersonsNewerInProgressReadingHoldsBeforeItsEventAndTheCloseEchoLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := newParentWaitsCloseLive(t)
	r.mergedChildReturnsTheParent()
	r.holdDone.Store(true)
	r.holdReads.Store(false)
	testwait.Eventually(t, "the real checks close with its done write unrun", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Phase == phase.Done && child.Status == record.DoneStatus && child.ClosedOnChecksAt != nil
	})
	applied := r.seq
	r.board.listing()
	r.board.retainStatusChange(r.child, applied+1, "in_progress", r.key, false)
	moved := r.retainedStatus("in_progress", false)
	r.readControllerTurn()
	if work := r.parentWork(); work.phase != phase.AwaitingChildren || work.slot != -1 {
		t.Fatalf("the person's newer in_progress reading did not hold its parent before its own event: %+v", work)
	}
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != applied ||
		mirror.Status != "in_progress" || mirror.Seq != moved.seq || r.board.wrote(r.child, "done") {
		t.Fatalf("the in_progress reading is not the mirror's alone, ahead of a close whose echo is withheld: child %+v, mirror %+v, writes %+v",
			child, mirror, r.board.writes())
	}
	r.heldOn(r.child, "the person's newer in_progress reading holds the parent before its event")
	r.publishRetained(moved)
	child, _ = r.childAndMirror(r.child)
	if child == nil || child.Status != "in_progress" || child.DispatchStatus != "in_progress" || child.LastDispatchSeq != moved.seq ||
		r.board.wrote(r.child, "done") {
		t.Fatalf("the person's applied in_progress did not reopen the closed child before its close echo: %+v", child)
	}
	for range 3 {
		r.tick()
		r.heldOn(r.child, "the person's applied in_progress still holds the parent")
	}
}

// A closed child that ran as a tree of its own is moved back to in_progress by a person, and a
// controller listing puts that move in the mirror before its event. Without the legion label the
// move re-admits nothing, so the child's own record reads it closed once the event applies: the
// running parent keeps its work before the event and after it.
func TestAClosedChildThatIsATreeOfItsOwnMovedToInProgressKeepsItsParentLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := newClosedRootChildLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: r.seq})
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 {
		t.Fatalf("the parent is not working in its slot: %+v", before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	moved := r.seq + 1
	r.board.place(r.child, "in_progress", r.key, false)
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "in_progress", Seq: moved})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "done" || child.DispatchStatus != "done" || mirror.Status != "in_progress" || mirror.Seq != moved {
		t.Fatalf("the move-before-event ordering was not established: child %+v, mirror %+v", child, mirror)
	}
	if got := r.parentWork(); got != before {
		t.Fatalf("moving the closed child that is a tree of its own to in_progress interrupted its parent before the event: got %+v, want %+v", got, before)
	}
	r.noParentEffects(mark)
	r.publishIssue(r.child, "in_progress", r.key, false)
	testwait.Eventually(t, "the move to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == moved
	})
	child, _ = r.childAndMirror(r.child)
	r.note("after the move's event: record phase %s, status %s, tree %s, in the workflow %t", child.Phase, child.Status, child.Tree, record.InWorkflow(*child))
	r.parentKeeps(before, mark, "moving the closed child that is a tree of its own to in_progress interrupted its parent after the event")
}

// newClosedRootChildLive boots the daemon over the parent seed implements, implementing in its
// slot, with a closed Dispatch child of it that ran as the root of a tree of its own: recorded
// done under its own key, and done in Dispatch at the first sequence.
func newClosedRootChildLive(t *testing.T) *parentWaitsCloseLive {
	t.Helper()
	p := &parentWaitsLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/parent-waits.sh", parentWaitsBase, "the parent of a closed child that ran as a tree of its own")}
	p.child, p.childPR, p.seq = p.cfg.Project+"-2", p.number+1, 1
	p.serveParentWaitsGitHub()
	p.seed()
	ctx := context.Background()
	p.board.place(p.child, "done", p.key, false)
	p.write("the closed child that ran as a tree of its own", func(tx pgx.Tx) error {
		return p.records.PutIssue(ctx, tx, record.Issue{
			Key: p.child, Repo: liveRepo, DefaultBranch: parentWaitsBase, GitHubRepo: liveRepo,
			Tree: p.child, Parent: record.ParentOf(p.key), Project: p.cfg.Project, Title: p.child,
			Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 1,
		})
	})
	p.note("seeded: %s done as the root of its own tree, under %s, done in Dispatch at sequence 1", p.child, p.key)
	r := &parentWaitsCloseLive{parentWaitsLive: p, closeBlocked: make(chan struct{}, 1), releaseClose: func() {}}
	r.appliers = make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	recordOutboxWrites(t, r.st.Pool())
	r.tune = func(o *overrides) {
		o.controllerTicks = make(chan time.Time)
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.appliers <- apply
		}
	}
	r.boot(r.tune)
	r.apply = <-r.appliers
	return r
}

// A completed own-tree child can still show its previously applied todo in Dispatch before the
// daemon's queued phase and close writes echo. Reading that same sequence is not a new reopen.
func TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsParentLive(t *testing.T) {
	// Not parallel: this proof owns the stream and daemon log supplied by its runner.
	r := newClosedRootChildLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: r.seq})
	before := r.parentWork()
	if before.phase != phase.Implementing || before.slot < 0 {
		t.Fatalf("the parent is not working in its slot: %+v", before)
	}
	var mark int64
	if err := r.st.Pool().QueryRow(t.Context(), "select coalesce(max(id), 0) from outbox_written").Scan(&mark); err != nil {
		t.Fatal(err)
	}
	r.restart(func() {
		// Seed the closed child's last applied observation as todo, with the legion label still
		// present. This is a fixture snapshot, not a simulated status-change event or move proof.
		r.write("the closed own-tree child whose last applied observation is still todo", func(tx pgx.Tx) error {
			child, err := r.records.Issue(context.Background(), tx, r.child)
			if err != nil {
				return err
			}
			if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != 1 {
				t.Fatalf("invalid closed own-tree fixture before boot: %+v", child)
			}
			child.DispatchStatus, child.HandedOver = "todo", true
			return r.records.PutIssue(context.Background(), tx, *child)
		})
		r.board.place(r.child, "todo", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.LastDispatchSeq != 1 {
		t.Fatalf("equal-sequence todo listing re-admitted the committed close of own-tree child %s: got %+v", r.child, child)
	}
	r.parentKeeps(before, mark, "equal-sequence todo listing of closed own-tree child interrupted the parent")
}
