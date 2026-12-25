package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"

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
	if got := issue(t, pool, "LEGION-756"); got.Phase != phase.Implementing || got.LingerUntil != nil {
		t.Fatalf("LEGION-756 while held = %#v, want it untouched until release", got)
	}

	position := givenUpSnapshotPosition(t, pool, admission)
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", position, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}

	got := issue(t, pool, "LEGION-756")
	if got.Phase != phase.Done || got.LingerUntil == nil {
		t.Fatalf("released LEGION-756 = %#v, want phase done with a linger armed (the engine's own beginLinger), not just the record's status moved", got)
	}
	if got.Status != "backlog" {
		t.Fatalf("released LEGION-756 status = %q, want backlog (the snapshot's own status, still recorded)", got.Status)
	}
	assertSlots(t, pool, nil)
	var sawLingerClose bool
	for _, e := range effects(t, pool) {
		if e.kind == record.OutboxKindLingerClose {
			sawLingerClose = true
		}
	}
	if !sawLingerClose {
		t.Fatal("no linger_close queued for released LEGION-756, want the tree's own linger deadline armed")
	}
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
	if !admission.held("LEGION-757") {
		t.Fatal("LEGION-757 is not held after an idle, caught-up reconcile without proof for the issue")
	}
	if got := issue(t, pool, "LEGION-757"); got.Phase != phase.Implementing || got.Status != "in_progress" || got.LingerUntil != nil {
		t.Fatalf("LEGION-757 before proof = %#v, want it implementing at in_progress without a linger", got)
	}
	applyProvedBootListing(t, pool, admission)
	if admission.Held() {
		t.Fatal("Held() = true after the proved release, want nothing held")
	}

	got := issue(t, pool, "LEGION-757")
	if got.Phase != phase.Done || got.LingerUntil == nil {
		t.Fatalf("reconciled LEGION-757 = %#v, want phase done with a linger armed", got)
	}
	assertSlots(t, pool, nil)
	var sawLingerClose bool
	for _, e := range effects(t, pool) {
		if e.kind == record.OutboxKindLingerClose {
			sawLingerClose = true
		}
	}
	if !sawLingerClose {
		t.Fatal("no linger_close queued for the reconciled LEGION-757, want the tree's own linger deadline armed")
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
	applyProvedBootListing(t, pool, admission)

	got := issue(t, pool, "LEGION-CHILD")
	if got.Generation != 2 || got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("reconciled parked child = %#v, want re-entered at generation 2, phase admitted, status todo — not stranded todo at phase done", got)
	}
}

func TestReconcileLeavesSlotStateUnchangedWhenALevelSnapshotEchoesAnAgentsOutOfWorkflowWrite(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{
		Key: "LEGION-AGENT", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "agent", Tree: "LEGION-AGENT", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
	})
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-AGENT", Index: 0, AdmittedAt: fixedNow}); err != nil {
			t.Fatalf("seed slot: %v", err)
		}
		seedLifecycleTx(t, tx, "LEGION-AGENT")
	})
	seedWaiting(t, pool, "LEGION-NEXT", "B")

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-AGENT", ResolvedRepo: "acme/widgets", Title: "agent", Status: "done", Rank: "A", HandedOver: true, LastSeq: 5},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-AGENT")
	if got.Status != "in_progress" || got.Phase != phase.Implementing || got.LingerUntil != nil {
		t.Fatalf("reconciled LEGION-AGENT = %#v, want its slot state unchanged: the engine never applied this level-sequence status", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-AGENT", Index: 0, AdmittedAt: fixedNow}})
}

func TestABootListingOfASetBackBacklogLeavesTheTreeRunning(t *testing.T) {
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
				Generation: 1, Status: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 5,
			})
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutSlot(context.Background(), tx, record.Slot{Issue: "LEGION-RUN", Index: 0, AdmittedAt: fixedNow}); err != nil {
					t.Fatalf("seed slot: %v", err)
				}
				seedLifecycleTx(t, tx, "LEGION-RUN")
			})
			seedWaiting(t, pool, "LEGION-NEXT", "B")

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-RUN", ResolvedRepo: "acme/widgets", Title: "run", Status: "backlog", Rank: "A", HandedOver: true, LastSeq: 7},
			}, 10, 2, false)
			apply(t, pool, admission, "outside-backlog", intake.DispatchIssue{Key: "LEGION-RUN", ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "backlog", Title: "run", Rank: "A",
				HandedOver: true, ActorSession: "ses-outsider"}, admission.engine)
			if tc.finished {
				if _, err := pool.Exec(context.Background(), "delete from outbox where kind = 'dispatch_status'"); err != nil {
					t.Fatalf("finish the set-back: %v", err)
				}
			}
			position := givenUpSnapshotPosition(t, pool, admission)
			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", position, admission.engine, admission); err != nil {
				t.Fatalf("ApplyFact position-reached: %v", err)
			}

			got := issue(t, pool, "LEGION-RUN")
			if got.Status != "in_progress" || got.Phase != phase.Implementing || got.LingerUntil != nil || got.LastDispatchSeq != 7 {
				t.Fatalf("LEGION-RUN after the held listing = %#v, want status in_progress kept, still implementing, not lingering, at the listing's sequence", got)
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

	position := givenUpSnapshotPosition(t, pool, admission)
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", position, engineStub{}, admission); err != nil {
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
	applyProvedBootListing(t, pool, admission)

	got := issue(t, pool, "LEGION-CLOSED")
	if got.Title != "renamed" || got.Rank != "B" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 {
		t.Fatalf("newer todo observation = %#v, want the listed title and rank at sequence 2", got)
	}
	if got.Phase != phase.Admitted || got.Status != "in_progress" || got.Generation != 4 {
		t.Fatalf("newer todo listing = %#v, want phase admitted, status in_progress and generation 4", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-CLOSED", Index: 0, AdmittedAt: fixedNow}})
}
