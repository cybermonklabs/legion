package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The fence's cases on the DELIVERY path: each stop arrives as the intake fact the receiving
// daemon builds from Dispatch's notification and goes through Engine.stopReached, which claims
// the fence. Every assertion reads the fence's own row beside the issue, because the end state
// alone cannot tell "the fence refused this" from "the fence was never asked".
//
// The cause is `cancelled`: a stop that crossed projects because its source was closed as
// cancelled, by a reasoned close or by a fold.
const (
	fenceRoot   = "LEGION-208"
	fenceChild  = "LEGION-209"
	fenceSource = "OTHER-7"
)

type deliveryFence struct {
	t          *testing.T
	pool       *pgxpool.Pool
	apply      func(id string, fact intake.Fact) intake.Result
	seq        int64
	deliveries int
}

func newDeliveryFence(t *testing.T) *deliveryFence {
	t.Helper()
	pool := migratedPool(t)
	root := liveRootOf(t, pool, fenceRoot, 0)
	root.Parent = record.ParentOf(fenceSource)
	seedAt(t, pool, root, phase.Implementing)
	seedAt(t, pool, record.Issue{
		Key: fenceChild, Repo: root.Repo, DefaultBranch: root.DefaultBranch, GitHubRepo: root.GitHubRepo,
		Tree: fenceRoot, Parent: record.ParentOf(fenceRoot), Project: root.Project, Title: fenceChild, Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true,
	}, phase.Implementing)
	seedWorkingClaim(t, pool, fenceChild, fenceRoot)
	return &deliveryFence{t: t, pool: pool, apply: applyFacts(t, pool, readsAfter(3*time.Minute)), seq: 1}
}

// deliver hands the stop to an engine whose clock has moved on since the last delivery. The
// fence stamps each claim with the engine's clock, so under one fixed clock a second claim at the
// SAME sequence would rewrite the row with identical values and the row could not show it.
// Measured: with a fixed clock, a fence planted to re-claim equal sequences left the row unchanged,
// and only the child's end state caught it.
func (d *deliveryFence) deliver(id string, bySeq int64) {
	d.t.Helper()
	d.deliveries++
	engine := readsAfter(3*time.Minute + time.Duration(d.deliveries)*time.Minute)
	d.seq++
	applyFacts(d.t, d.pool, engine)(id, intake.StopReached{Issue: fenceChild, By: fenceSource, Cause: record.StopCancelled, BySeq: bySeq, Seq: d.seq})
}

// held answers the fence's row for the child and its source.
func (d *deliveryFence) held() (record.StopSeen, bool) {
	d.t.Helper()
	tx, err := d.pool.Begin(d.t.Context())
	if err != nil {
		d.t.Fatalf("begin a read of the fence: %v", err)
	}
	defer func() { _ = tx.Rollback(d.t.Context()) }()
	seen, err := record.NewStore().StopsSeen(d.t.Context(), tx, fenceChild)
	if err != nil {
		d.t.Fatalf("read the fence of %s: %v", fenceChild, err)
	}
	got, ok := seen[fenceSource]
	return got, ok
}

func (d *deliveryFence) child() record.Issue {
	d.t.Helper()
	return *issueRecord(d.t, d.pool, fenceChild)
}

// resumeOnItsOwnMove is the child's own authorized move to todo, through the engine. It is how a
// stopped descendant comes back into the workflow — and so the only state in which a stale or
// replayed stop can reach the fence at all.
func (d *deliveryFence) resumeOnItsOwnMove() {
	d.t.Helper()
	got := d.child()
	d.seq = max(d.seq, got.LastDispatchSeq) + 1
	d.apply("own-todo", intake.DispatchIssue{Key: fenceChild, Type: "issue.updated", Seq: d.seq, Status: "todo",
		StatusChanged: true, Title: got.Title, Parent: fenceRoot, Rank: got.Rank, ResolvedRepo: got.Repo,
		HandedOver: true, PersonActor: "a person"})
	// The fence needs only that the child is back in the workflow: that is the one state in which
	// stopReached reaches the claim. Whether its own todo also clears the stop mark is a separate
	// question about the resume, recorded here rather than assumed either way.
	back := d.child()
	if !record.InWorkflow(back) {
		d.t.Fatalf("premise: %s after its own todo stands at %s/%s; want it back in the workflow", fenceChild, back.Phase, back.Status)
	}
	d.t.Logf("after its own todo %s stands at %s/%s, generation %d, stopped by %q",
		fenceChild, back.Phase, back.Status, back.Generation, back.StoppedBy)
}

func (d *deliveryFence) stopped(by string) bool {
	got := d.child()
	return !record.InWorkflow(got) && got.StoppedBy == by
}

// TestAReplayedStopCannotStopAChildThatRanAgainOnItsOwnMove is REPLAY on the delivery path. The
// child is stopped, resumes on its own authorized move, and then the SAME notification is
// delivered again. Without the fence, the replay would stop a child a person had legitimately
// restarted. The row's claim time is the fence's own answer: a refused claim leaves it as it was.
func TestAReplayedStopCannotStopAChildThatRanAgainOnItsOwnMove(t *testing.T) {
	t.Parallel()
	d := newDeliveryFence(t)
	d.deliver("first", 14)
	first, held := d.held()
	if !held || first.BySeq != 14 || !d.stopped(fenceSource) {
		t.Fatalf("premise: the first delivery left the fence %+v (held %t) and %s stopped %t; want it claimed at 14 and the child stopped",
			first, held, fenceChild, d.stopped(fenceSource))
	}
	d.resumeOnItsOwnMove()

	d.deliver("replay", 14)
	if again, _ := d.held(); again != first {
		t.Fatalf("the replay moved the fence from %+v to %+v: it was claimed a second time", first, again)
	}
	if d.stopped(fenceSource) {
		t.Fatalf("the replayed stop of %s stopped %s again after its own resume", fenceSource, fenceChild)
	}
	// The acceptance beside it: a NEWER stop of the same source is a new stop, and it applies.
	d.deliver("newer", 15)
	if newer, _ := d.held(); newer.BySeq != 15 || !d.stopped(fenceSource) {
		t.Fatalf("a newer stop left the fence %+v and the child stopped %t; want it claimed at 15 and the child stopped",
			newer, d.stopped(fenceSource))
	}
}

// TestAStaleStopCannotStopAChildThatRanAgainOnItsOwnMove is STALE-WAKE on the delivery path: an
// OLDER stop of the same source, arriving after the child resumed, is refused.
func TestAStaleStopCannotStopAChildThatRanAgainOnItsOwnMove(t *testing.T) {
	t.Parallel()
	d := newDeliveryFence(t)
	d.deliver("first", 14)
	first, _ := d.held()
	d.resumeOnItsOwnMove()
	for _, older := range []int64{1, 9, 13} {
		d.deliver(fmt.Sprintf("stale-%d", older), older)
		if got, _ := d.held(); got != first {
			t.Fatalf("a stale stop at %d moved the fence from %+v to %+v", older, first, got)
		}
		if d.stopped(fenceSource) {
			t.Fatalf("a stale stop at %d stopped %s after its own resume", older, fenceChild)
		}
	}
}

// TestAStopDeliveredWhileTheChildIsStoppedIsRecordedAndChangesNothing was a finding: stopReached
// returned before the fence for an issue a stop already held, so a further stop of the same source,
// delivered while the child stood stopped, was never recorded — and replayed after the child's own
// todo it beat the older recorded sequence and stopped the child again, though nobody had stopped
// it after the resume. E6's repair takes the claim for a held issue and applies nothing.
//
// So: the newer stop delivered while held IS recorded by the fence and changes nothing; and the
// same stop, replayed after the child runs again on its own move, is refused.
//
// It passes only with E6's repair (c92c9922992a, `stopReached` taking the claim for a held issue)
// and #13713's clear of the stop mark on an authorized own todo. The integrator brings both when it
// folds E6's whole head; this base, 275c9ba9, carries neither.
func TestAStopDeliveredWhileTheChildIsStoppedIsRecordedAndChangesNothing(t *testing.T) {
	t.Parallel()
	d := newDeliveryFence(t)
	d.deliver("first", 14)
	stopped := d.child()
	d.deliver("newer-while-stopped", 15)
	if got, _ := d.held(); got.BySeq != 15 {
		t.Fatalf("a newer stop delivered while %s was stopped left the fence at %+v, want it recorded at 15", fenceChild, got)
	}
	if got := d.child(); got.Phase != stopped.Phase || got.Status != stopped.Status || got.Generation != stopped.Generation ||
		got.StoppedBy != stopped.StoppedBy {
		t.Fatalf("the stop recorded while %s was held changed it from %s/%s generation %d stopped by %q to %s/%s generation %d stopped by %q",
			fenceChild, stopped.Phase, stopped.Status, stopped.Generation, stopped.StoppedBy, got.Phase, got.Status, got.Generation, got.StoppedBy)
	}
	recorded, _ := d.held()
	d.resumeOnItsOwnMove()
	d.deliver("replay-of-the-stop-recorded-while-held", 15)
	if got, _ := d.held(); got != recorded {
		t.Fatalf("the replay moved the fence from %+v to %+v", recorded, got)
	}
	if d.stopped(fenceSource) {
		t.Fatalf("the replay of a stop recorded while %s was held stopped it again after its own resume", fenceChild)
	}
}
