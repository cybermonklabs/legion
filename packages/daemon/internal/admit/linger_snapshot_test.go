package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestReleaseAppliesASnapshotThatLeavesTheWorkflowThroughTheEngineNotOnlyTheRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-756", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "park", Tree: "LEGION-756", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-756", Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
	})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-756", ResolvedRepo: "acme/widgets", Title: "park", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind parked record, want it held")
	}
	if got := issue(t, pool, "LEGION-756"); got.Phase != phase.Implementing {
		t.Fatalf("LEGION-756 while held = %#v, want it untouched until release", got)
	}

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}

	got := issue(t, pool, "LEGION-756")
	if !got.TreeStopped() {
		t.Fatalf("released LEGION-756 = %#v, want its tree stopped at phase done (the engine's own stopTree), not just the record's status moved", got)
	}
	if got.Status != "backlog" {
		t.Fatalf("released LEGION-756 status = %q, want backlog (the snapshot's own status, still recorded)", got.Status)
	}
	assertSlots(t, pool, nil)
	if due := treeCloseDueAt(t, pool, "LEGION-756"); len(due) != 0 {
		t.Fatalf("tree_close_due rows of released LEGION-756 at backlog = %v, want none: a stopped tree has no close due", due)
	}
}

func treeCloseDueAt(t *testing.T, pool *pgxpool.Pool, key string) []time.Time {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select next_at from outbox where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindTreeCloseDue))
	if err != nil {
		t.Fatalf("read the tree_close_due rows of %s: %v", key, err)
	}
	due, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		t.Fatalf("scan the tree_close_due rows of %s: %v", key, err)
	}
	return due
}

func TestReconcileAppliesASnapshotThatLeavesTheWorkflowThroughTheEngineWhenTheConsumerIsAlreadyCaughtUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-757", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "park2", Tree: "LEGION-757", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-757", Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
	})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-757", ResolvedRepo: "acme/widgets", Title: "park2", Status: "done", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 10, 10, true)
	if admission.Held() {
		t.Fatal("Held() = true after an idle, caught-up reconcile; want nothing held")
	}

	got := issue(t, pool, "LEGION-757")
	if !got.TreeLeft() || got.TreeStopped() {
		t.Fatalf("reconciled LEGION-757 = %#v, want its tree left at phase done with the status done", got)
	}
	assertSlots(t, pool, nil)
	if due := treeCloseDueAt(t, pool, "LEGION-757"); len(due) != 1 || !due[0].Equal(fixedNow) {
		t.Fatalf("tree_close_due rows of the reconciled LEGION-757 = %v, want one due now at %s", due, fixedNow)
	}
}

func TestReconcileReentersAParkedChildSetBackToTodoInABootSummary(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-ROOT", "A")
	parent := "LEGION-ROOT"
	putIssue(t, pool, record.Issue{
		Key: "LEGION-CHILD", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-ROOT", Project: testProject, Title: "child", Parent: &parent,
		Phase: phase.Done, Generation: 1, Status: "done", Rank: "B", LastDispatchSeq: 1,
	})
	confirmNeverMerged(t, pool, "LEGION-CHILD")

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-CHILD", ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &parent, Rank: "B", LastSeq: 5},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-CHILD")
	if got.Generation != 2 || got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("reconciled parked child = %#v, want re-entered at generation 2, phase admitted, status todo — not stranded todo at phase done", got)
	}
}

func TestAnEqualSequenceListingOfACorrectedStatusKeepsTheRunningSlot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-AGENT", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "agent", Tree: "LEGION-AGENT", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "done", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-AGENT", Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
		seedLifecycleTx(t, tx, "LEGION-AGENT")
		seedQueuedStatusWrite(t, tx, "LEGION-AGENT", record.ReassertStatusWrite("in_progress", "done", 5))
	})
	seedWaiting(t, pool, "LEGION-NEXT", "B")

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-AGENT", ResolvedRepo: "acme/widgets", Title: "agent", Status: "done", Rank: "A", HandedOver: true, LastSeq: 5},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-AGENT")
	if got.Status != "in_progress" || got.DispatchStatus != "done" || got.LastDispatchSeq != 5 || got.Phase != phase.Implementing {
		t.Fatalf("reconciled LEGION-AGENT = %#v; want its running status and sequence kept", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-AGENT", Index: 0, AdmittedAt: fixedNow}})
}

func TestAHeldBootListingOfACorrectedStatusKeepsTheRunningSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		finished bool
	}{
		{name: "the set-back still queued"},
		{name: "the set-back finished", finished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			putIssue(t, pool, record.Issue{
				Key: "LEGION-RUN", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "run", Tree: "LEGION-RUN", Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", DispatchStatus: "backlog", Rank: "A", HandedOver: true, LastDispatchSeq: 6,
			})
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-RUN", Index: 0, AdmittedAt: fixedNow}); err != nil {
					t.Fatalf("seed slot: %v", err)
				}
				seedLifecycleTx(t, tx, "LEGION-RUN")
				if !tc.finished {
					seedQueuedStatusWrite(t, tx, "LEGION-RUN", record.ReassertStatusWrite("in_progress", "backlog", 6))
				}
			})
			seedWaiting(t, pool, "LEGION-NEXT", "B")

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-RUN", ResolvedRepo: "acme/widgets", Title: "run", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 7},
			}, 10, 2, false)
			if !admission.Held() {
				t.Fatal("boot listing applied before the consumer caught up")
			}
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, admission.engine, admission); err != nil {
				t.Fatalf("ApplyFact position-reached: %v", err)
			}

			got := issue(t, pool, "LEGION-RUN")
			if got.Status != "in_progress" || got.Phase != phase.Implementing || got.LastDispatchSeq != 7 {
				t.Fatalf("LEGION-RUN after the held listing = %#v, want status in_progress kept, still implementing, at the listing's sequence", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-RUN", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestAReleasedRootIgnoresAnOlderLateEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-LATE", ResolvedRepo: "acme/widgets", Title: "late", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 5},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind labeled record, want it held")
	}

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := issue(t, pool, "LEGION-LATE"); !got.HandedOver || got.LastDispatchSeq != 5 {
		t.Fatalf("released LEGION-LATE = %#v, want handed over with LastDispatchSeq 5 (the summary's own)", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-LATE", Index: 0, AdmittedAt: fixedNow}})

	apply(t, pool, admission, "older-late-event", intake.DispatchIssue{Key: "LEGION-LATE", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "late", Rank: "A", HandedOver: false}, engineStub{})
	if got := issue(t, pool, "LEGION-LATE"); !got.HandedOver {
		t.Fatalf("LEGION-LATE after an older late event = %#v, want HandedOver still true: the event is older than what created the record", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-LATE", Index: 0, AdmittedAt: fixedNow}})
}

func TestAnEqualSequenceTodoListingRefreshesAClosedRootWithoutReadmittingIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-CLOSED", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "closed", Tree: "LEGION-CLOSED", Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "todo",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1,
	})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-CLOSED", ResolvedRepo: "acme/widgets", Title: "renamed", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-CLOSED")
	if got.Title != "renamed" || got.Rank != "B" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 1 {
		t.Fatalf("equal-sequence todo observation = %#v, want the listed title and rank at sequence 1", got)
	}
	if got.Phase != phase.Done || got.Status != "done" || got.Generation != 3 {
		t.Fatalf("equal-sequence todo listing re-admitted the closed root: %#v, want phase done, status done and generation 3", got)
	}
	assertSlots(t, pool, nil)
}

func TestANewerTodoListingReadmitsAClosedRoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-CLOSED", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "closed", Tree: "LEGION-CLOSED", Phase: phase.Done, Generation: 3, Status: "done", DispatchStatus: "done",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1,
	})
	confirmNeverMerged(t, pool, "LEGION-CLOSED")

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-CLOSED", ResolvedRepo: "acme/widgets", Title: "renamed", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 2},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-CLOSED")
	if got.Title != "renamed" || got.Rank != "B" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 {
		t.Fatalf("newer todo observation = %#v, want the listed title and rank at sequence 2", got)
	}
	if got.Phase != phase.Admitted || got.Status != "in_progress" || got.Generation != 4 {
		t.Fatalf("newer todo listing = %#v, want phase admitted, status in_progress and generation 4", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-CLOSED", Index: 0, AdmittedAt: fixedNow}})
}
