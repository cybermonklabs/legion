package admit

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	pastCloseRoot  = "LEGION-770"
	pastCloseChild = "LEGION-771"
)

// seedChildAwaitingItsClose seeds a member of a live tree that finished its work and asked
// Dispatch to close it: it stands at phase done, keeps the status it ended in, since the daemon no
// longer commits done itself, and its stored wait carries the sequence it closed at. With queued
// true its close request of this generation still waits in the outbox, which is the whole interval
// in which a person's move takes the child back into its work.
func seedChildAwaitingItsClose(t *testing.T, pool *pgxpool.Pool, queued bool) {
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
	if queued {
		queueCloseRequest(t, pool, pastCloseChild, 1)
	}
	if got := closeRequestQueued(t, pool, pastCloseChild, 1); got != queued {
		t.Fatalf("the close request of %s waits in the outbox = %t, want %t: this case decides nothing otherwise", pastCloseChild, got, queued)
	}
}

// seedOpenChild seeds a member that is still at work: no close of its own, no close request.
func seedOpenChild(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedSlotted(t, pool, pastCloseRoot, "A")
	seedMirror(t, pool, pastCloseRoot, "in_progress")
	putIssue(t, pool, record.Issue{Key: pastCloseChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: pastCloseChild, Tree: pastCloseRoot, Parent: record.ParentOf(pastCloseRoot),
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B",
		HandedOver: true, LastDispatchSeq: 1})
	seedMirror(t, pool, pastCloseChild, "in_progress")
}

func queueCloseRequest(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	payload, err := json.Marshal(record.CloseRequest("testing", "its checks closed it", generation))
	if err != nil {
		t.Fatalf("encode the close request of %s: %v", key, err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, now(), '')`, string(record.OutboxKindDispatchStatus), key, payload); err != nil {
			t.Fatalf("queue the close request of %s: %v", key, err)
		}
	})
}

func closeRequestQueued(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) bool {
	t.Helper()
	var queued bool
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		queued, err = record.NewStore().CloseRequestQueued(context.Background(), tx, key, generation)
		if err != nil {
			t.Fatalf("read the queued close request of %s: %v", key, err)
		}
	})
	return queued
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
		return stored
	}
	if err := json.Unmarshal(recorded.CloseWait, &stored); err != nil {
		t.Fatalf("read the stored wait of %s: %v", recorded.Key, err)
	}
	return stored
}

// A child that asked Dispatch for its close is back in its work when a move that is not the
// daemon's reaches it while that request still waits. The listing route is the one that carries
// such a move when the event never reached the daemon live, and the admission is what writes the
// listing: the record it writes must carry the move's sequence in its stored wait, which
// record.ChildOpen reads, and must carry none for the daemon's own echo of the status the child
// ended in, none for a listing that names no actor at all, and none where no close request waits.
//
// That no-actor case is reached every time such a child's listing runs ahead of its events: the
// route reads the event log and takes the newest status change of the window, and a window holding
// only a comment or a title edit holds no status change, so the fact carries no actor at a
// sequence past the close. An actor is the whole proof of the writer, and a fact with none proves
// nothing: the daemon's own echo reaches here with no actor as well.
func TestTheAdmissionRecordsAPersonsMovePastAChecksCloseFromTheListing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		listed        string
		daemon        bool
		person        string
		stamps, queue bool
	}{
		{name: "a person's round trip listed at the status the child ended in", listed: "testing",
			person: "smoke", queue: true, stamps: true},
		{name: "a person's move listed away from the status the child ended in", listed: "in_progress",
			person: "smoke", queue: true, stamps: true},
		{name: "the daemon's own echo of the status the child ended in", listed: "testing", daemon: true, queue: true},
		{name: "a listing past the close whose event window holds no status change, so it names no actor",
			listed: "testing", queue: true},
		{name: "control: a person's move of a child whose close request no longer waits", listed: "in_progress",
			person: "smoke"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := quiet(t, 1)
			seedChildAwaitingItsClose(t, pool, tc.queue)

			reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove(tc.listed, 2, tc.daemon, tc.person)}, 1, 1)

			after := issue(t, pool, pastCloseChild)
			stored := storedWaitOfRecord(t, after)
			open := record.ChildOpen(record.DispatchIssueRow{Key: pastCloseChild, Status: tc.listed, Seq: 2}, &after)
			t.Logf("MEASURED %s: applied sequence %d, status %q, DispatchStatus %q, close request queued %t, closed at sequence %d, person moved at sequence %d, ChildOpen %t",
				tc.name, after.LastDispatchSeq, after.Status, after.DispatchStatus, tc.queue, stored.ClosedAtSeq, stored.PersonMovedAtSeq, open)
			if stamped := stored.PersonMovedAtSeq > stored.ClosedAtSeq; stamped != tc.stamps {
				t.Errorf("the admission recorded a move of %s past its queued close = %t, want %t: closedAtSeq %d, personMovedAtSeq %d, applied sequence %d",
					pastCloseChild, stamped, tc.stamps, stored.ClosedAtSeq, stored.PersonMovedAtSeq, after.LastDispatchSeq)
			}
			if open != tc.stamps {
				t.Errorf("record.ChildOpen of %s = %t, want %t: its parent waits for it again only on a move that is not the daemon's, past a close request that still waits",
					pastCloseChild, open, tc.stamps)
			}
		})
	}
}

// A pass of admission records a listing that leaves the status of the child as it is. It locks the row that it read before
// it writes the row, and the stamp has to reach that write.
func TestAPassOfAdmissionRecordsAPersonsMovePastAChecksClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedChildAwaitingItsClose(t, pool, true)

	runPass(t, pool, quiet(t, 1), func(ctx context.Context, tx pgx.Tx, admission *Admission) error {
		_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{listedMove("testing", 2, false, "smoke")}, intake.NoBarrier(), intake.DispatchConsumerPosition{Idle: true})
		return err
	})

	after := issue(t, pool, pastCloseChild)
	if stored := storedWaitOfRecord(t, after); after.LastDispatchSeq != 2 || stored.PersonMovedAtSeq != 2 || stored.ClosedAtSeq != 1 {
		t.Errorf("the pass left %s at sequence %d, closed at %d and moved by a person at %d, want 2, 1 and 2", pastCloseChild,
			after.LastDispatchSeq, stored.ClosedAtSeq, stored.PersonMovedAtSeq)
	}
}

// R41 (dispatch://INFRA-3570/spec#b-w-close-tree): a child that is still at work holds its parent,
// and nothing about the move past a close changes that. Such a child has no close of its own and
// no close request, so no stamp is written and none is needed: ChildOpen reads it open from its
// status alone.
func TestAnOpenChildHoldsItsParentWithoutAnyMoveStamp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedOpenChild(t, pool)

	reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove("in_progress", 2, false, "smoke")}, 1, 1)

	after := issue(t, pool, pastCloseChild)
	stored := storedWaitOfRecord(t, after)
	open := record.ChildOpen(record.DispatchIssueRow{Key: pastCloseChild, Status: "in_progress", Seq: 2}, &after)
	t.Logf("MEASURED an open child: phase %s, applied sequence %d, status %q, close request queued %t, person moved at sequence %d, ChildOpen %t",
		after.Phase, after.LastDispatchSeq, after.Status, closeRequestQueued(t, pool, pastCloseChild, 1), stored.PersonMovedAtSeq, open)
	if !open {
		t.Errorf("record.ChildOpen of the open child %s = false, want true: a child at work holds its parent", pastCloseChild)
	}
	if stored.PersonMovedAtSeq != 0 {
		t.Errorf("the admission stamped a move of the open child %s at sequence %d, want none: it asked for no close",
			pastCloseChild, stored.PersonMovedAtSeq)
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
	seedChildAwaitingItsClose(t, pool, true)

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

// A response that arrives after the person's move but reads the issue at a lower sequence is the
// daemon's own close echo, delivered late. It must not overwrite the move: the record keeps the
// status of the move it applied, the stamp stands where it is, and the parent still waits.
func TestAStaleResponseAfterThePersonsMoveOverwritesNeitherTheMoveNorTheWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	seedChildAwaitingItsClose(t, pool, true)

	reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove("in_progress", 2, false, "smoke")}, 1, 1)
	moved := issue(t, pool, pastCloseChild)
	stamped := storedWaitOfRecord(t, moved)
	if stamped.PersonMovedAtSeq != 2 {
		t.Fatalf("the person's move left %s with personMovedAtSeq %d, want 2: the stale response decides nothing otherwise",
			pastCloseChild, stamped.PersonMovedAtSeq)
	}

	reconcileFacts(t, pool, admission, []intake.DispatchIssue{listedMove(record.DoneStatus, 1, true, "")}, 2, 1)

	after := issue(t, pool, pastCloseChild)
	stored := storedWaitOfRecord(t, after)
	open := record.ChildOpen(record.DispatchIssueRow{Key: pastCloseChild, Status: "in_progress", Seq: 2}, &after)
	t.Logf("MEASURED the stale response at sequence 1 after the move at sequence 2: applied sequence %d, status %q, DispatchStatus %q, person moved at sequence %d, ChildOpen %t",
		after.LastDispatchSeq, after.Status, after.DispatchStatus, stored.PersonMovedAtSeq, open)
	if after.LastDispatchSeq != 2 || after.Status != "in_progress" || after.DispatchStatus != "in_progress" {
		t.Errorf("after the stale response %s stands at sequence %d with status %q and Dispatch status %q, want sequence 2 and in_progress: a lower sequence writes nothing",
			pastCloseChild, after.LastDispatchSeq, after.Status, after.DispatchStatus)
	}
	if stored.PersonMovedAtSeq != 2 || !open {
		t.Errorf("after the stale response %s carries personMovedAtSeq %d and reads open = %t, want 2 and true: the stale response releases no wait",
			pastCloseChild, stored.PersonMovedAtSeq, open)
	}
}

// reconcileFacts drives the admission's reconcile with the facts the listing route builds, actor
// and all, which the summary-shaped helpers cannot carry.
func reconcileFacts(t *testing.T, pool *pgxpool.Pool, admission *Admission, facts []intake.DispatchIssue, target, ackFloorStream int64) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, facts, intake.BarrierAt(heldSource, target), consumerAt(admission, ackFloorStream, false)); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	drainRank(t, pool, admission)
}
