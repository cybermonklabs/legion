package admit

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	pastCloseRoot  = "LEGION-770"
	pastCloseChild = "LEGION-771"
)

// seedChildClosedOnItsChecks seeds a member of a live tree that the daemon closed on its checks:
// it stands at phase done with the mark of that close, keeps the status it ended in, since the
// daemon no longer commits done itself, and its stored wait carries the sequence it closed at.
func seedChildClosedOnItsChecks(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, pastCloseRoot, "A")
	seedMirror(t, pool, pastCloseRoot, "in_progress")
	closed := fixedNow.Add(-time.Hour)
	child := record.Issue{Key: pastCloseChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: pastCloseChild, Tree: pastCloseRoot, Parent: record.ParentOf(pastCloseRoot),
		Phase: phase.Done, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "B", HandedOver: true,
		LastDispatchSeq: 1, ClosedOnChecksAt: &closed}
	wait, err := json.Marshal(record.StoredWait{Entered: closed.Add(-time.Hour), Closed: &closed, ClosedAtSeq: 1})
	if err != nil {
		t.Fatalf("encode the stored wait of %s: %v", pastCloseChild, err)
	}
	child.CloseWait = wait
	putIssue(t, pool, child)
	seedMirror(t, pool, pastCloseChild, "testing")
}

// listedMove is the fact the listing route hands the admission: the listing's own reading of the
// issue, carrying the actor of the newest status change its event log holds, which
// workflowRuntime.listedWrite reads and reconcileListing writes onto the fact.
func listedMove(status string, seq int64, daemonActor bool, person string) intake.DispatchIssue {
	parent := pastCloseRoot
	fact := intake.ListedIssue(dispatch.IssueSummary{Key: pastCloseChild, ResolvedRepo: "acme/widgets",
		Title: pastCloseChild, Status: status, Rank: "B", HandedOver: true, Parent: &parent, LastSeq: seq})
	fact.DaemonActor = daemonActor
	if person != "" {
		fact.StatusMoveSeq, fact.PersonActor = seq, person
	}
	return fact
}

func storedWaitOfRecord(t *testing.T, recorded record.Issue) record.StoredWait {
	t.Helper()
	var stored record.StoredWait
	if len(recorded.CloseWait) == 0 {
		t.Fatalf("the record of %s carries no stored wait", recorded.Key)
	}
	if err := json.Unmarshal(recorded.CloseWait, &stored); err != nil {
		t.Fatalf("read the stored wait of %s: %v", recorded.Key, err)
	}
	return stored
}

// A child the daemon closed on its checks is back in its work when a move that is not the
// daemon's reaches it past that close with a status inside the workflow. The listing route is the
// one that carries such a move when the event never reached the daemon live, and the admission is
// what writes the listing: the record it writes must carry the move's sequence in its stored wait,
// which record.ChildOpen reads, and must carry none for the daemon's own echo of the status the
// child ended in, and none for a listing that names no actor at all. That last one is reached
// every time such a child's listing runs ahead of its events: the route reads the event log and
// takes the newest status change of the window, and a window holding only a comment or a title
// edit holds no status change, so the fact carries no actor at a sequence past the close. An
// actor is the whole proof of the writer, and a fact with none proves nothing: the daemon's own
// echo reaches here with no actor as well.
func TestTheAdmissionRecordsAPersonsMovePastAChecksCloseFromTheListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		listed string
		daemon bool
		person string
		stamps bool
	}{
		{name: "a person's round trip listed at the status the child ended in", listed: "testing",
			person: "smoke", stamps: true},
		{name: "a person's move listed away from the status the child ended in", listed: "in_progress",
			person: "smoke", stamps: true},
		{name: "the daemon's own echo of the status the child ended in", listed: "testing", daemon: true},
		{name: "a listing past the close whose event window holds no status change, so it names no actor",
			listed: "testing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedChildClosedOnItsChecks(t, pool)

			reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove(tc.listed, 2, tc.daemon, tc.person)}, 1, 1)

			after := issue(t, pool, pastCloseChild)
			stored := storedWaitOfRecord(t, after)
			open := record.ChildOpen(record.DispatchIssueRow{Key: pastCloseChild, Status: tc.listed, Seq: 2}, &after)
			t.Logf("MEASURED %s: applied sequence %d, status %q, DispatchStatus %q, closed at sequence %d, person moved at sequence %d, ChildOpen %t",
				tc.name, after.LastDispatchSeq, after.Status, after.DispatchStatus, stored.ClosedAtSeq, stored.PersonMovedAtSeq, open)
			if stamped := stored.PersonMovedAtSeq > stored.ClosedAtSeq; stamped != tc.stamps {
				t.Errorf("the admission recorded a move of %s past its close = %t, want %t: closedAtSeq %d, personMovedAtSeq %d, applied sequence %d",
					pastCloseChild, stamped, tc.stamps, stored.ClosedAtSeq, stored.PersonMovedAtSeq, after.LastDispatchSeq)
			}
			if open != tc.stamps {
				t.Errorf("record.ChildOpen of %s = %t, want %t: its parent waits for it again only on a move that is not the daemon's",
					pastCloseChild, open, tc.stamps)
			}
		})
	}
}

// The admission's write of the listing advances the sequence the record has applied, so the event
// of the person's move reaches the workflow's Dispatch-event path as one the record has already
// applied, and that path returns before it stamps. The stamp must therefore already stand when
// that event arrives, and the event must leave it as it is.
func TestThePersonsEventAfterTheListingOfItsOwnMoveFindsTheStampStanding(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedChildClosedOnItsChecks(t, pool)

	reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove("testing", 2, false, "smoke")}, 1, 1)
	listedAt := issue(t, pool, pastCloseChild)

	event := intake.DispatchIssue{Key: pastCloseChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "testing", Title: pastCloseChild, Parent: pastCloseRoot, Rank: "B", HandedOver: true, PersonActor: "smoke"}
	apply(t, pool, admission, "person-move-redelivered", event, admission.engine)

	after := issue(t, pool, pastCloseChild)
	stored := storedWaitOfRecord(t, after)
	open := record.ChildOpen(record.DispatchIssueRow{Key: pastCloseChild, Status: "testing", Seq: 2}, &after)
	t.Logf("MEASURED the person's event after the listing of its own move: applied sequence %d before the event and %d after, closed at sequence %d, person moved at sequence %d, ChildOpen %t",
		listedAt.LastDispatchSeq, after.LastDispatchSeq, stored.ClosedAtSeq, stored.PersonMovedAtSeq, open)
	if listedAt.LastDispatchSeq != 2 {
		t.Fatalf("the listing left %s at sequence %d, want 2: the event must be one the Dispatch-event path reads as applied, or this case proves nothing",
			pastCloseChild, listedAt.LastDispatchSeq)
	}
	if stored.PersonMovedAtSeq <= stored.ClosedAtSeq || !open {
		t.Errorf("after the person's event %s carries a move past its close = %t and reads open = %t, want both: closedAtSeq %d, personMovedAtSeq %d",
			pastCloseChild, stored.PersonMovedAtSeq > stored.ClosedAtSeq, open, stored.ClosedAtSeq, stored.PersonMovedAtSeq)
	}
}

// reconcileFacts drives the admission's reconcile with the facts the listing route builds, actor
// and all, which the summary-shaped helpers cannot carry.
func reconcileFacts(t *testing.T, pool *pgxpool.Pool, admission *Admission, facts []intake.DispatchIssue, target, ackFloorStream int64) {
	t.Helper()
	position := intake.DispatchConsumerPosition{AckFloorStream: ackFloorStream}
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, facts, target, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	drainRank(t, pool, admission)
}
