package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A snapshot that moves a recorded issue's status wrote it straight through recordObservation,
// with no suspend and no close of the tree — the engine's own leave never ran, so a root parked
// while the daemon was down kept its workers with no slot and its tree open, and the record's
// LastDispatchSeq moved to the snapshot's own sequence, so the real Dispatch event, once it
// finally arrived, was dropped by Engine.dispatchIssue's sequence check. applySummary now routes a
// status-changing snapshot through the engine first, exactly as the live event it stands in for
// would, before recording it.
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
	if got.Phase != phase.Done || !got.TreeClosedAt(1) {
		t.Fatalf("released LEGION-756 = %#v, want phase done with its tree closed at generation 1 (the engine's own leave), not just the record's status moved", got)
	}
	if got.Status != "backlog" {
		t.Fatalf("released LEGION-756 status = %q, want backlog (the snapshot's own status, still recorded)", got.Status)
	}
	assertSlots(t, pool, nil)
	if suspends, closes := treeStopRows(t, pool, "LEGION-756"); suspends == 0 || closes == 0 {
		t.Fatalf("released LEGION-756 queued %d suspends and %d tree closes of generation 1, want both: the engine's leave stops the tree and closes it", suspends, closes)
	}
}

// treeStopRows counts the supervise rows of key that a root's leave queues: its suspends
// (workflow's stopTree) and its tree closes of root generation 1 (workflow's closeTree).
func treeStopRows(t *testing.T, pool *pgxpool.Pool, key string) (suspends, closes int) {
	t.Helper()
	for _, e := range effects(t, pool) {
		request, ok := e.payload.(record.SuperviseRequest)
		if !ok || e.issue != key {
			continue
		}
		switch {
		case request.Op == "suspend":
			suspends++
		case request.Op == "tree_close" && request.RootGeneration == 1:
			closes++
		}
	}
	return suspends, closes
}

// The same regression, reached through Reconcile's own immediate-apply path (the consumer already
// caught up at boot, so nothing is deferred): a recreated consumer idle from its first read
// applies every summary at once, and a status-changing one must reach the engine exactly the same
// way release's own reapplication does.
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

	// idle true: caughtUp regardless of target, so Reconcile applies this summary immediately
	// rather than deferring it.
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-757", ResolvedRepo: "acme/widgets", Title: "park2", Status: "done", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 10, 10, true)
	if admission.Held() {
		t.Fatal("Held() = true after an idle, caught-up reconcile; want nothing held")
	}

	got := issue(t, pool, "LEGION-757")
	if got.Phase != phase.Done || !got.TreeClosedAt(1) {
		t.Fatalf("reconciled LEGION-757 = %#v, want phase done with its tree closed at generation 1", got)
	}
	assertSlots(t, pool, nil)
	if suspends, _ := treeStopRows(t, pool, "LEGION-757"); suspends == 0 {
		t.Fatal("no suspend queued for the reconciled LEGION-757, want the engine's leave to stop its tree")
	}
}

// Routing a snapshot's status change through the engine only for
// record.OutOfWorkflow statuses pre-filtered a decision Engine.dispatchIssue already makes on its
// own sequence fence, which also re-enters a child set back to todo (ReenterChild). A parked
// child — recorded todo at phase done under a live tree because its own live todo event never
// arrived (the recreated-consumer case) — was left stranded: recordObservation wrote its status to
// todo with no generation bump and no re-entry. The condition is now sequence-based
// (summary.LastSeq > stored.LastDispatchSeq), not status-based, so this reaches the engine too.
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
	// The child closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so the listing's todo re-enters it as today.
	confirmNeverMerged(t, pool, "LEGION-CHILD")

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-CHILD", ResolvedRepo: "acme/widgets", Title: "child", Status: "todo", Parent: &parent, Rank: "B", LastSeq: 5},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-CHILD")
	if got.Generation != 2 || got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("reconciled parked child = %#v, want re-entered at generation 2, phase admitted, status todo — not stranded todo at phase done", got)
	}
}

// A session writes an issue's Dispatch status directly
// (sessionStatusWrite records a session's own status write, LastDispatchSeq included, but never
// changes issue.Status — the daemon reasserts its own through the outbox instead). A boot listing
// taken before that reassert lands still shows the session's own out-of-workflow write, level with
// what the daemon already recorded (same sequence): not a change to apply, since the daemon's
// reassert — not the snapshot — is the record's own truth. Before this fix, recordObservation
// wrote it anyway, releaseInactiveSlots freed the slot, and the next waiting root was admitted
// alongside the first tree, which kept running unslotted: two trees at cap 1.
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
		// The tree's lifecycle is what says it runs (record.TreeLive); a root at a running
		// status in no live tree is one the INFRA-129 net takes out of the workflow.
		seedLifecycleTx(t, tx, "LEGION-AGENT")
	})
	seedWaiting(t, pool, "LEGION-NEXT", "B")

	// The boot listing shows the agent's own out-of-workflow write, no newer than what the daemon
	// already recorded (its own reassert already landed at this same sequence).
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-AGENT", ResolvedRepo: "acme/widgets", Title: "agent", Status: "done", Rank: "A", HandedOver: true, LastSeq: 5},
	}, 10, 10, true)

	got := issue(t, pool, "LEGION-AGENT")
	if got.Status != "in_progress" || got.Phase != phase.Implementing {
		t.Fatalf("reconciled LEGION-AGENT = %#v, want its slot state unchanged: the engine never applied this level-sequence status", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-AGENT", Index: 0, AdmittedAt: fixedNow}})
}

// The daemon boots after an outside session's backlog on a running root and a comment after it. The
// comment advances Dispatch's sequence and reaches no record, so the boot listing, still showing the
// backlog, is newer than the record and is held for the stream. The stream then delivers the backlog,
// which is set back; the consumer catches up and the held listing is applied. It shows the status
// Dispatch already showed at the backlog, so it changes nothing: whether or not the set-back has
// finished by then, the tree keeps its slot and its status and runs on. Recorded as the listing's
// backlog, it would free the running tree's slot for the next root (two trees at cap 1); taken as a
// person's move once the set-back's row is gone, it would end the tree.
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

// putNewRoot, called from applySummary's stored==nil branch at release, never carried the
// summary's own sequence, so a freshly created root's LastDispatchSeq was always 0 regardless of
// what the summary actually showed. An older, already-superseded event reaching Apply later then
// passed applyObservation's own sequence fence (record.Issue.Outdates, which a record at sequence
// 0 says of no event) and overwrote what the newer summary had already established.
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

	// An older event, already superseded by the summary that created this record, arrives late —
	// a nak's redelivery, or the outbox's own publish backoff finally catching up.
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
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so the listing's todo re-admits it as today rather than waiting for its merge read.
	confirmNeverMerged(t, pool, "LEGION-CLOSED")

	// Dispatch showed the close before this newer todo, so the workflow leaves its re-admission to admission.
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
