package admit

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestReconcileLeavesAnIssueTheStreamHoldsNewerEventsFor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	seedSlotted(t, pool, "LEGION-750", "A")
	inTx(t, pool, func(tx pgx.Tx) {
		stored, err := record.NewStore().Issue(context.Background(), tx, "LEGION-750")
		if err != nil || stored == nil {
			t.Fatalf("read the seeded issue: (%+v, %v)", stored, err)
		}
		stored.LastDispatchSeq = 10
		if err := seedPut(context.Background(), tx, record.NewStore(), *stored); err != nil {
			t.Fatalf("seed the issue's applied sequence: %v", err)
		}
	})

	reconcile(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Title: "active", Status: "done", Rank: "A", LastSeq: 11},
	})

	if got := issue(t, pool, "LEGION-750"); got.Status != "in_progress" {
		t.Fatalf("reconciled status = %q, want in_progress: the stream holds the event that changed it", got.Status)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-750", Index: 0, AdmittedAt: fixedNow}})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-750", ResolvedRepo: "acme/widgets", Title: "active", Status: "done", Rank: "A", LastSeq: 11},
	}, 11, 11, true)
	if got := issue(t, pool, "LEGION-750"); got.Status != "in_progress" || !admission.HoldsIssue("LEGION-750") {
		t.Fatalf("reconciled status = %q, held = %t, want the existing hold to keep its record at in_progress",
			got.Status, admission.HoldsIssue("LEGION-750"))
	}
	position := givenUpSnapshotPosition(t, pool, admission)
	pwApplied(t, pool, admission, "dispatch", "confirmed-done-at-the-floor", position)
	if got := issue(t, pool, "LEGION-750"); got.Status != "done" {
		t.Fatalf("reconciled status = %q, want done after the skipped update is accounted for", got.Status)
	}
	assertSlots(t, pool, nil)
}

func TestReconcileHoldsARootUntilTheDispatchConsumerReachesTheStreamPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{Key: "LEGION-EDGE", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-EDGE", Tree: "LEGION-EDGE", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Title: "LEGION-EDGE", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-short", intake.DispatchConsumerPosition{AckFloorStream: 4}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-short: %v", err)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact unrelated: %v", err)
	}
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-EDGE", Index: 0, AdmittedAt: fixedNow}})
}

func TestRestartWithHigherTargetAdmitsTheRootWhoseRecordAlreadyCaughtUp(t *testing.T) {
	t.Parallel()
	const (
		current = "LEGION-751"
		behind  = "LEGION-752"
	)
	pool := migratedPool(t)
	for _, root := range []struct{ key, rank string }{{current, "A"}, {behind, "B"}} {
		putIssue(t, pool, record.Issue{
			Key: root.key, Tree: root.key, Project: testProject, Title: root.key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
			Rank: root.rank, HandedOver: true, LastDispatchSeq: 1,
		})
		seedMirror(t, pool, root.key, "todo")
	}
	listing := []dispatch.IssueSummary{
		{Key: current, ResolvedRepo: "acme/widgets", Title: current, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
		{Key: behind, ResolvedRepo: "acme/widgets", Title: behind, Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 2},
	}

	before := quiet(t, 2)
	reconcileWithPosition(t, pool, before, listing, 5, 2, false)
	if before.Target() != 5 || !before.HoldsIssue(current) || !before.HoldsIssue(behind) {
		t.Fatal("the first boot must hold both roots whose records lag their listings")
	}
	pwApplied(t, pool, before, "dispatch", "current-root-2", intake.DispatchIssue{
		Key: current, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", Title: current, HandedOver: true,
	})
	if got, applied := issue(t, pool, current), appliedOf(t, pool, current); got.LastDispatchSeq != 2 || applied != 2 {
		t.Fatalf("%s before restart = workflow sequence %d, applied %d, want both at 2", current, got.LastDispatchSeq, applied)
	}
	assertSlots(t, pool, nil)

	after := quiet(t, 2)
	reconcileWithPosition(t, pool, after, listing, 100, 3, false)
	if target, currentHeld, behindHeld := after.Target(), after.HoldsIssue(current), after.HoldsIssue(behind); target != 100 || currentHeld || !behindHeld {
		t.Fatalf("restart target %d, %s held %t, %s held %t, want target 100 and only the lagging record held", target, current, currentHeld, behind, behindHeld)
	}
	assertSlots(t, pool, []record.Slot{{Issue: current, Index: 0, AdmittedAt: fixedNow}})

	pwApplied(t, pool, after, "dispatch", "behind-root-2", intake.DispatchIssue{
		Key: behind, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "B", Title: behind, HandedOver: true,
	})
	assertSlots(t, pool, []record.Slot{{Issue: current, Index: 0, AdmittedAt: fixedNow}})
	proof := caughtUpProof(t, pool, after)
	if proof.Target != 100 || len(proof.Keys) != 1 || proof.Keys[behind].AppliedSeq != 2 {
		t.Fatalf("restart proof = %+v, want only %s caught up to 2 at target 100", proof, behind)
	}
	pwApplied(t, pool, after, "dispatch", "restart-release-below-target", intake.DispatchConsumerPosition{
		AckFloorStream: 4, HoldProof: &proof,
	})
	if after.HoldsIssue(behind) {
		t.Fatalf("%s stayed held below the higher target after its own events applied", behind)
	}
	assertSlots(t, pool, []record.Slot{
		{Issue: current, Index: 0, AdmittedAt: fixedNow},
		{Issue: behind, Index: 1, AdmittedAt: fixedNow},
	})
}

func TestAProofFromBeforeANewerClaimCannotReleaseTheHold(t *testing.T) {
	t.Parallel()
	const key = "LEGION-753"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	putIssue(t, pool, record.Issue{
		Key: key, Tree: key, Project: testProject, Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1,
	})
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 100, 10, false)
	pwApplied(t, pool, admission, "dispatch", "issue-update-2", intake.DispatchIssue{
		Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", Title: key, HandedOver: true,
	})
	proof := caughtUpProof(t, pool, admission)
	if proof.Keys[key].AppliedSeq != 2 || !admission.HoldsIssue(key) {
		t.Fatalf("proof before claim = %+v, want the key at sequence 2 and still held", proof)
	}

	pwApplied(t, pool, admission, "dispatch", "claim-3", intake.DispatchClaim{Key: key, Seq: 3, ClaimedBy: "user:operator"})
	inTx(t, pool, func(tx pgx.Tx) {
		claim, err := record.NewStore().DispatchClaim(t.Context(), tx, key)
		if err != nil || claim != "user:operator" {
			t.Fatalf("the applied claim of %s = %q, error %v, want user:operator", key, claim, err)
		}
	})
	pwApplied(t, pool, admission, "dispatch", "release-with-proof-from-before-claim", intake.DispatchConsumerPosition{
		AckFloorStream: 20, HoldProof: &proof,
	})
	if !admission.HoldsIssue(key) {
		t.Fatalf("%s released using the proof from before its newer claim", key)
	}
	assertSlots(t, pool, nil)
}

func TestAReceiptOnlyProofCannotReleaseARowRecordedAfterTheCheck(t *testing.T) {
	t.Parallel()
	const key = "LEGION-757"
	pool := migratedPool(t)
	admission := quiet(t, 1)
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "backlog", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 100, 10, false)
	if !admission.HoldsIssue(key) || maybeIssue(t, pool, key) != nil {
		t.Fatalf("%s must begin held without a workflow record", key)
	}
	var proof intake.DispatchHoldProof
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if proof.Target, proof.Keys, err = admission.HoldCandidates(t.Context(), tx); err != nil {
			t.Fatalf("read the unrecorded candidate: %v", err)
		}
	})
	candidate, ok := proof.Keys[key]
	if !ok || candidate.AppliedSeq != 0 || candidate.WorkflowSeq != 0 {
		t.Fatalf("unrecorded candidate = %+v (present %t), want no applied or workflow sequence", candidate, ok)
	}
	candidate.CheckedSeq = 2
	proof.Keys[key] = candidate

	putIssue(t, pool, record.Issue{Key: key, Tree: key, Project: testProject, Title: key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	if got := issue(t, pool, key); got.LastDispatchSeq != 1 || got.Status != "todo" || !got.HandedOver {
		t.Fatalf("workflow record after the check = %+v, want the eligible root at sequence 1", got)
	}
	assertSlots(t, pool, nil)
	pwApplied(t, pool, admission, "dispatch", "receipt-only-proof-after-record", intake.DispatchConsumerPosition{
		AckFloorStream: 20, HoldProof: &proof,
	})
	if !admission.HoldsIssue(key) {
		t.Errorf("%s released with a proof that checked it before its workflow record existed", key)
	}
	assertSlots(t, pool, nil)
}
func TestReachedDispatchPositionStillRequiresEachIssuesProof(t *testing.T) {
	t.Parallel()
	const current, behind = "LEGION-754", "LEGION-755"
	pool := migratedPool(t)
	admission := quiet(t, 2)
	for _, root := range []struct{ key, rank string }{{current, "A"}, {behind, "B"}} {
		putIssue(t, pool, record.Issue{
			Key: root.key, Tree: root.key, Project: testProject, Title: root.key, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
			DefaultBranch: "main", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
			Rank: root.rank, HandedOver: true, LastDispatchSeq: 1,
		})
		seedMirror(t, pool, root.key, "todo")
	}
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: current, ResolvedRepo: "acme/widgets", Title: current, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
		{Key: behind, ResolvedRepo: "acme/widgets", Title: behind, Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 2},
	}, 50, 5, false)
	pwApplied(t, pool, admission, "dispatch", "current-root-2", intake.DispatchIssue{
		Key: current, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", Title: current, HandedOver: true,
	})
	if !admission.HoldsIssue(current) || !admission.HoldsIssue(behind) || appliedOf(t, pool, current) != 2 {
		t.Fatal("the reached-position control needs two holds and the current root's applied update")
	}
	for _, position := range []struct {
		name string
		fact intake.DispatchConsumerPosition
	}{
		{"at-target", intake.DispatchConsumerPosition{AckFloorStream: 50}},
		{"idle", intake.DispatchConsumerPosition{AckFloorStream: 5, Idle: true}},
	} {
		pwApplied(t, pool, admission, "dispatch", position.name, position.fact)
		if !admission.HoldsIssue(current) || !admission.HoldsIssue(behind) {
			t.Fatalf("%s released a hold without its issue proof", position.name)
		}
		assertSlots(t, pool, nil)
	}

	proof := caughtUpProof(t, pool, admission)
	delete(proof.Keys, behind)
	if proof.Keys[current].AppliedSeq != 2 {
		t.Fatalf("proof = %+v, want only %s caught up to 2", proof, current)
	}
	pwApplied(t, pool, admission, "dispatch", "at-target-with-one-proof", intake.DispatchConsumerPosition{
		AckFloorStream: 50, HoldProof: &proof,
	})
	if admission.HoldsIssue(current) || !admission.HoldsIssue(behind) {
		t.Fatal("reaching the target must release only the issue with a valid proof")
	}
	assertSlots(t, pool, []record.Slot{{Issue: current, Index: 0, AdmittedAt: fixedNow}})
}

func TestAHeldRootWhoseOwnEventsCaughtUpIsAdmittedBelowTheStreamPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{Key: "LEGION-BACK", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-BACK", Tree: "LEGION-BACK", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-BACK", ResolvedRepo: "acme/widgets", Title: "LEGION-BACK", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 3},
	}, 100, 10, false)
	if !admission.HoldsIssue("LEGION-BACK") {
		t.Fatal("HoldsIssue(LEGION-BACK) = false after a listing at 3 over a record at 1 with the consumer at 10 of 100, want it held")
	}
	assertSlots(t, pool, nil)

	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	for _, event := range []struct {
		id  string
		seq int64
	}{{id: "back-2", seq: 2}, {id: "back-3", seq: 3}} {
		fact := testRepositories.prepared(intake.DispatchIssue{Key: "LEGION-BACK", ResolvedRepo: "acme/widgets", Seq: event.seq, Type: "issue.updated", Status: "todo", Title: "LEGION-BACK", Rank: "A", HandedOver: true})
		if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", event.id, fact, handlers...); err != nil {
			t.Fatalf("ApplyFact %s: %v", event.id, err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		applied, err := record.NewStore().DispatchIssueApplied(context.Background(), tx, "LEGION-BACK")
		if err != nil || applied != 3 {
			t.Fatalf("the applied issue fact of LEGION-BACK = (%d, %v), want 3: both events of its pending history applied", applied, err)
		}
	})
	if got := issue(t, pool, "LEGION-BACK"); got.LastDispatchSeq != 3 || got.Status != "todo" || !got.HandedOver {
		t.Fatalf("LEGION-BACK after its events = %#v, want a labelled todo record at 3", got)
	}

	proof := caughtUpProof(t, pool, admission)
	if proof.Keys["LEGION-BACK"].AppliedSeq != 3 || proof.Target != 100 {
		t.Fatalf("the caught-up keys = %+v, want LEGION-BACK named against the target 100: its record and applied events reached 3", proof)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-below-target", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &proof}, handlers...); err != nil {
		t.Fatalf("ApplyFact position-below-target: %v", err)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-BACK", Index: 0, AdmittedAt: fixedNow}})
	if got := issue(t, pool, "LEGION-BACK"); got.Status != "in_progress" {
		t.Fatalf("LEGION-BACK = %#v, want in_progress: its own events reached the listing's sequence 3 with the consumer at 50 of 100", got)
	}
}

func TestPromotionHoldsADeferredRootAcrossUnrelatedFactsUntilTheStreamPositionCatchesUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		replay func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
	}{
		{
			name: "a non-Dispatch fact",
			replay: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated-linger", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact linger: %v", err)
				}
			},
		},
		{
			name: "another recorded tree's issue.updated",
			replay: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "other-rename", intake.DispatchIssue{Key: "LEGION-OTHER", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "renamed", Rank: "Z"}, engineStub{})
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-OTHER", "Z")
			putIssue(t, pool, record.Issue{Key: "LEGION-EDGE", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-EDGE", Tree: "LEGION-EDGE", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Title: "LEGION-EDGE", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
			}, 3, 1, false)
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-OTHER", Index: 0, AdmittedAt: fixedNow}})

			tc.replay(t, pool, admission)

			if got := issue(t, pool, "LEGION-EDGE"); got.Status != "todo" {
				t.Fatalf("LEGION-EDGE promoted by an unrelated fact while the stream position was still owed = %#v", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-OTHER", Index: 0, AdmittedAt: fixedNow}})

			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
				t.Fatalf("ApplyFact position-reached: %v", err)
			}
			if _, err := applyRankedFact(t, context.Background(), pool, "timer", "another-unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED-2", Generation: 1}, engineStub{}, admission); err != nil {
				t.Fatalf("ApplyFact another-unrelated: %v", err)
			}
			assertWaiting(t, pool, nil)
			if got := issue(t, pool, "LEGION-EDGE"); got.Status != "in_progress" {
				t.Fatalf("LEGION-EDGE = %#v, want in_progress once the stream position catches up", got)
			}
		})
	}
}

func TestReconcileRequiresPerIssueProofEvenWhenDispatchReachedOrIsIdle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		floor int64
		idle  bool
	}{
		{name: "reached", floor: 10},
		{name: "idle_below_target", idle: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			log := slog.New(slog.NewTextHandler(io.Discard, nil))
			admission := newAdmission(t, 1, log)
			putIssue(t, pool, record.Issue{
				Key: "LEGION-A", Tree: "LEGION-A", Project: testProject, Repo: "acme/widgets",
				GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "A", Phase: phase.Admitted,
				Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
			})
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-A", ResolvedRepo: "acme/widgets", Title: "A", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
				{Key: "LEGION-B", ResolvedRepo: "acme/widgets", Title: "B", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 1},
			}, 10, tc.floor, tc.idle)

			for _, key := range []string{"LEGION-A", "LEGION-B"} {
				if !admission.HoldsIssue(key) {
					t.Errorf("%s lost its boot hold without its own proof", key)
				}
			}
			if got := maybeIssue(t, pool, "LEGION-B"); got != nil {
				t.Errorf("the unrecorded root has a workflow record from its listing alone: %+v", got)
			}
			assertSlots(t, pool, nil)

			pwApplied(t, pool, admission, "dispatch", "boot-a-2", intake.DispatchIssue{
				Key: "LEGION-A", ResolvedRepo: "acme/widgets", Title: "A", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", HandedOver: true,
			})
			assertSlots(t, pool, nil)
			proof := caughtUpProof(t, pool, admission)
			pwApplied(t, pool, admission, "dispatch", "boot-a-proof", intake.DispatchConsumerPosition{
				AckFloorStream: tc.floor, Idle: tc.idle, HoldProof: &proof,
			})
			if admission.HoldsIssue("LEGION-A") || !admission.HoldsIssue("LEGION-B") {
				t.Errorf("after the proof, holds for A and B = %t/%t, want false/true",
					admission.HoldsIssue("LEGION-A"), admission.HoldsIssue("LEGION-B"))
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-A", Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestReleaseAppliesTheHeldSummaryBeforePromotingSoAnUnlabeledRootIsNeverAdmitted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{Key: "LEGION-EDGE", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-EDGE", Tree: "LEGION-EDGE", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Title: "LEGION-EDGE", Status: "todo", Rank: "A", LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := issue(t, pool, "LEGION-EDGE"); got.HandedOver {
		t.Fatalf("released LEGION-EDGE = %#v, want HandedOver false: the held summary showed the label gone", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, nil)
}

func TestReconcileHoldsAnUnrecordedKeyBehindTheStreamWhateverItsListedStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Title: "LEGION-EDGE", Status: "backlog", Rank: "A", HandedOver: handed, LastSeq: 5},
	}, 10, 2, false)
	if got := maybeIssue(t, pool, "LEGION-EDGE"); got != nil {
		t.Fatalf("unrecorded backlog key was recorded at boot = %#v, want none until release", got)
	}
	assertSlots(t, pool, nil)

	apply(t, pool, admission, "stale-todo-replay", intake.DispatchIssue{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-EDGE", Rank: "A", HandedOver: handed}, engineStub{})
	if got := maybeIssue(t, pool, "LEGION-EDGE"); got != nil {
		t.Fatalf("stale replay recorded LEGION-EDGE while held = %#v, want it to wait for release", got)
	}
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := maybeIssue(t, pool, "LEGION-EDGE"); got != nil {
		t.Fatalf("released LEGION-EDGE = %#v, want it left unrecorded: the listing never showed it todo", got)
	}
	assertSlots(t, pool, nil)
}

func TestAHeldUnrecordedRootCanReleaseAfterItsMatchingIssueEventApplies(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		listedSeq int64
	}{
		{"matching_revision", 2},
		{"later_passive_revision", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-756"
			pool := migratedPool(t)
			admission := quiet(t, 1)
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: key, ResolvedRepo: "acme/widgets", Title: key, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: tc.listedSeq},
			}, 100, 10, false)
			if !admission.HoldsIssue(key) || maybeIssue(t, pool, key) != nil {
				t.Fatalf("%s must begin held without a workflow record", key)
			}

			pwApplied(t, pool, admission, "dispatch", "matching-todo-2", intake.DispatchIssue{
				Key: key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", Title: key, HandedOver: true,
			})
			if got := appliedOf(t, pool, key); got != 2 {
				t.Fatalf("%s mirror applied sequence = %d, want 2", key, got)
			}
			assertSlots(t, pool, nil)
			proof := caughtUpProof(t, pool, admission)
			if candidate := proof.Keys[key]; candidate.AppliedSeq != 2 || maybeIssue(t, pool, key) == nil || !admission.HoldsIssue(key) {
				t.Fatalf("%s is held at applied sequence %d after its mirror reached 2, want its workflow record to prove 2 before promotion",
					key, candidate.AppliedSeq)
			}

			pwApplied(t, pool, admission, "dispatch", "checked-new-root-below-floor", intake.DispatchConsumerPosition{
				AckFloorStream: 20, HoldProof: &proof,
			})
			if admission.HoldsIssue(key) {
				t.Fatalf("%s stayed held after its own event applied and a proof was supplied", key)
			}
			assertSlots(t, pool, []record.Slot{{Issue: key, Index: 0, AdmittedAt: fixedNow}})
		})
	}
}

func TestALabelAddedWhileAKeyIsHeldReachesTheRecordAndIsAdmittedAfterRelease(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-8", ResolvedRepo: "acme/widgets", Title: "LEGION-8", Status: "todo", Rank: "A", HandedOver: false, LastSeq: 1},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after seeding an unlabeled behind record, want it held")
	}

	pwApplied(t, pool, admission, "dispatch", "label-added", intake.DispatchIssue{Key: "LEGION-8", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Rank: "A", HandedOver: true})
	if got := issue(t, pool, "LEGION-8"); !got.HandedOver || got.Status != "todo" {
		t.Fatalf("LEGION-8 while held = %#v, want the newer label-adding event recorded (todo, handed over)", got)
	}
	assertSlots(t, pool, nil)

	proof := caughtUpProof(t, pool, admission)
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10, HoldProof: &proof}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := issue(t, pool, "LEGION-8"); !got.HandedOver || got.Status != "in_progress" {
		t.Fatalf("released LEGION-8 = %#v, want admitted (the newer label-adding event, not the stale unlabeled listing)", got)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-8", Index: 0, AdmittedAt: fixedNow}})
}

func TestReleaseLeavesTheHoldIntactWhenItsOwnTransactionFails(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	real := record.NewStore()
	failing := &failingSlotsStore{Store: real}
	engine := workflow.New(real, workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	admission := New(failing, engine, 1, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = func() time.Time { return fixedNow }
	putIssue(t, pool, record.Issue{Key: "LEGION-EDGE", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-EDGE", Tree: "LEGION-EDGE", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDGE", ResolvedRepo: "acme/widgets", Title: "LEGION-EDGE", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	position := givenUpSnapshotPosition(t, pool, admission)
	failing.fail = true
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", position, engineStub{}, admission); err == nil {
		t.Fatal("ApplyFact with a failing store succeeded, want the injected error")
	}
	if !admission.Held() {
		t.Fatal("Held() = false after a failed release, want the hold left intact")
	}
	assertSlots(t, pool, nil)

	failing.fail = false
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-retried", position, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact retry: %v", err)
	}
	if admission.Held() {
		t.Fatal("Held() = true after a successful release, want the hold cleared")
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-EDGE", Index: 0, AdmittedAt: fixedNow}})
}

type failingSlotsStore struct {
	record.Store
	fail bool
}

func (f *failingSlotsStore) Slots(ctx context.Context, tx pgx.Tx) ([]record.Slot, error) {
	if f.fail {
		return nil, errors.New("injected Slots failure")
	}
	return f.Store.Slots(ctx, tx)
}

func TestATriageRootIsWokenEvenWhileItsKeyIsHeld(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-TRIAGE", ResolvedRepo: "acme/widgets", Title: "triage root", Status: "triage", Rank: "A", HandedOver: true, LastSeq: 5},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind triage record, want it held")
	}

	apply(t, pool, admission, "triage-created", intake.DispatchIssue{Key: "LEGION-TRIAGE", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.created", Status: "triage", Title: "triage root", Rank: "A", HandedOver: true}, engineStub{})
	assertEffects(t, pool, []effect{
		{kind: record.OutboxKindControllerNotice, issue: "LEGION-TRIAGE", payload: record.ControllerNotice{Kind: record.TriageNotice}},
	})
	if got := maybeIssue(t, pool, "LEGION-TRIAGE"); got != nil {
		t.Fatalf("triage root recorded while held = %#v, want none: a triage root is never a todo candidate", got)
	}
}

func TestANewerEventThatCreatesNoRecordRefreshesTheHeldSummary(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-G", ResolvedRepo: "acme/widgets", Title: "g", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after seeding a behind labeled todo record, want it held")
	}

	apply(t, pool, admission, "label-removed", intake.DispatchIssue{Key: "LEGION-G", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "g", Rank: "A", HandedOver: false}, engineStub{})
	if got := maybeIssue(t, pool, "LEGION-G"); got != nil {
		t.Fatalf("LEGION-G recorded while held after an unlabeling event = %#v, want none", got)
	}

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := maybeIssue(t, pool, "LEGION-G"); got != nil {
		t.Fatalf("released LEGION-G = %#v, want it left unrecorded: the newer unlabeling event, not the stale labeled listing, is what release must apply", got)
	}
	assertSlots(t, pool, nil)
}

// If this test fails because it is brittle, delete it.
func TestAHeldSummaryOlderThanAnAppliedEventRecordsNothingAtItsRelease(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logs bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	mirror := blockers.NewMirror(record.NewStore(), testProject)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-EDIT", ResolvedRepo: "acme/widgets", Title: "edit", Status: "todo", Rank: "A", HandedOver: true, LastSeq: 2},
	}, 10, 0, false)
	if !admission.Held() {
		t.Fatal("Held() = false after a labelled todo summary behind the stream, want it held")
	}
	edit := intake.DispatchIssue{Key: "LEGION-EDIT", ResolvedRepo: "acme/unread", Seq: 3, Type: "issue.updated", Status: "todo", Title: "edit", Rank: "A", HandedOver: true}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "repository-edited", edit, mirror, admission.engine, admission); err != nil {
		t.Fatalf("ApplyFact repository-edited: %v", err)
	}
	if got := maybeIssue(t, pool, "LEGION-EDIT"); got != nil {
		t.Fatalf("LEGION-EDIT recorded by an event on a repository GitHub has not been read for = %#v, want none", got)
	}

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission),
		mirror, admission.engine, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := maybeIssue(t, pool, "LEGION-EDIT"); got != nil {
		t.Fatalf("released LEGION-EDIT = %#v, want it unrecorded: the held summary at sequence 2 is older than the edit at sequence 3 the daemon applied", got)
	}
	assertSlots(t, pool, nil)
	const said = "level=INFO msg=\"admission: a held summary is older than an issue fact of the issue the daemon applied after it was held"
	if line := logs.String(); !strings.Contains(line, said) || !strings.Contains(line, "issue=LEGION-EDIT") {
		t.Fatalf("the release logged\n%s\nwant an Info line naming LEGION-EDIT whose held summary it found older than an applied fact", line)
	}
}

func TestAHeldRootKeepsItsPlaceWhileTheRootsBehindItTakeTheFreeSlots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		heldLastSeq int64
		catchUp     bool
	}{
		{name: "the Dispatch consumer hold", heldLastSeq: 2},
		{name: "the boot catch-up hold alone", heldLastSeq: 1, catchUp: true},
		{name: "both holds", heldLastSeq: 2, catchUp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
			for _, seed := range []struct{ key, rank string }{{"LEGION-HELD", "A"}, {"LEGION-NEXT", "B"}, {"LEGION-THIRD", "C"}} {
				putIssue(t, pool, record.Issue{Key: seed.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: seed.key, Tree: seed.key, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: seed.rank, HandedOver: true, LastDispatchSeq: 1})
			}
			if tc.catchUp {
				admission.HoldForCatchUp("LEGION-HELD")
			}

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-HELD", ResolvedRepo: "acme/widgets", Title: "LEGION-HELD", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: tc.heldLastSeq},
				{Key: "LEGION-NEXT", ResolvedRepo: "acme/widgets", Title: "LEGION-NEXT", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 1},
				{Key: "LEGION-THIRD", ResolvedRepo: "acme/widgets", Title: "LEGION-THIRD", Status: "todo", Rank: "C", HandedOver: handed, LastSeq: 1},
			}, 3, 1, false)
			behind := []record.Slot{{Issue: "LEGION-NEXT", Index: 0, AdmittedAt: fixedNow}, {Issue: "LEGION-THIRD", Index: 1, AdmittedAt: fixedNow}}
			assertSlots(t, pool, behind)
			assertWaiting(t, pool, []string{"LEGION-HELD"})

			if tc.heldLastSeq > 1 {
				if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", givenUpSnapshotPosition(t, pool, admission), engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact position-reached: %v", err)
				}
			} else {
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact unrelated: %v", err)
				}
			}

			if tc.catchUp {
				assertSlots(t, pool, behind)
				assertWaiting(t, pool, []string{"LEGION-HELD"})

				admission.ReleaseCatchUp("LEGION-HELD")
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated-after-catch-up", intake.LingerExpired{Issue: "LEGION-UNRELATED-2", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact unrelated-after-catch-up: %v", err)
				}
			}

			assertSlots(t, pool, append(behind, record.Slot{Issue: "LEGION-HELD", Index: 2, AdmittedAt: fixedNow}))
			assertWaiting(t, pool, nil)
		})
	}
}

func applyHeld(t *testing.T, pool *pgxpool.Pool, handlers []intake.Handler, id string, fact intake.Fact) {
	t.Helper()
	if event, ok := fact.(intake.DispatchIssue); ok {
		fact = testRepositories.prepared(event)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", id, fact, handlers...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

func appliedOf(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var applied int64
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if applied, err = record.NewStore().DispatchIssueApplied(context.Background(), tx, key); err != nil {
			t.Fatalf("read the applied issue fact of %s: %v", key, err)
		}
	})
	return applied
}

func caughtUpProof(t *testing.T, pool *pgxpool.Pool, admission *Admission) intake.DispatchHoldProof {
	t.Helper()
	var proof intake.DispatchHoldProof
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if proof.Target, proof.Keys, err = admission.HoldCandidates(t.Context(), tx); err != nil {
			t.Fatalf("read the held keys whose events applied: %v", err)
		}
	})
	for key, candidate := range proof.Keys {
		if candidate.AppliedSeq == 0 {
			delete(proof.Keys, key)
			continue
		}
		candidate.CheckedSeq = max(candidate.AppliedSeq, candidate.ListedSeq)
		proof.Keys[key] = candidate
	}
	return proof
}

func givenUpSnapshotPosition(t *testing.T, pool *pgxpool.Pool, admission *Admission) intake.DispatchConsumerPosition {
	t.Helper()
	var proof intake.DispatchHoldProof
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if proof.Target, proof.Keys, err = admission.HoldCandidates(t.Context(), tx); err != nil {
			t.Fatalf("read the held snapshots at the floor: %v", err)
		}
		keys := make([]string, 0, len(proof.Keys))
		for key := range proof.Keys {
			keys = append(keys, key)
		}
		progress, err := record.NewStore().DispatchHoldProgress(t.Context(), tx, keys)
		if err != nil {
			t.Fatalf("read applied Dispatch progress: %v", err)
		}
		for key, candidate := range proof.Keys {
			candidate.CheckedSeq = max(candidate.AppliedSeq, candidate.ListedSeq, progress[key].KnownSeq)
			candidate.SnapshotSeq = candidate.ListedSeq
			proof.Keys[key] = candidate
		}
	})
	return intake.DispatchConsumerPosition{AckFloorStream: proof.Target, HoldProof: &proof}
}

func applyProvedBootListing(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	position := givenUpSnapshotPosition(t, pool, admission)
	if len(position.HoldProof.Keys) == 0 {
		return
	}
	pwApplied(t, pool, admission, "dispatch", "given-up-boot:"+uuid.NewString(), position)
	for key := range position.HoldProof.Keys {
		if admission.HoldsIssue(key) {
			t.Errorf("%s remained held after the given-up boot snapshot was proved", key)
		}
	}
}

func reconcileListed(t *testing.T, pool *pgxpool.Pool, admission *Admission, listed []intake.DispatchIssue, target, ackFloorStream int64) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, listed, target, intake.DispatchConsumerPosition{AckFloorStream: ackFloorStream}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	drainRank(t, pool, admission)
}

func TestAStaleRedeliveryAfterAHeldRootsReleaseMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	putIssue(t, pool, record.Issue{Key: "LEGION-BACK", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-BACK", Tree: "LEGION-BACK", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 2})
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-BACK", ResolvedRepo: "acme/widgets", Title: "LEGION-BACK", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 4},
	}, 100, 10, false)
	third := intake.DispatchIssue{Key: "LEGION-BACK", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-BACK", Rank: "A", HandedOver: true}
	fourth := third
	fourth.Seq = 4
	applyHeld(t, pool, handlers, "back-3", third)
	applyHeld(t, pool, handlers, "back-4", fourth)
	proof := caughtUpProof(t, pool, admission)
	if proof.Keys["LEGION-BACK"].AppliedSeq != 4 {
		t.Fatalf("the caught-up keys = %+v, want LEGION-BACK named: its record and applied events reached 4", proof)
	}
	applyHeld(t, pool, handlers, "position-below-target", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &proof})

	stands := func(after string) {
		t.Helper()
		assertSlots(t, pool, []record.Slot{{Issue: "LEGION-BACK", Index: 0, AdmittedAt: fixedNow}})
		got := issue(t, pool, "LEGION-BACK")
		if held := admission.HoldsIssue("LEGION-BACK"); got.Status != "in_progress" || !got.HandedOver || got.Generation != 1 || held {
			t.Fatalf("LEGION-BACK after %s = %#v (held %t), want it admitted once, in generation 1, with its label and no hold", after, got, held)
		}
	}
	stands("the release")

	applyHeld(t, pool, handlers, "back-3", third)
	stands("the redelivery of its event at 3")

	applyHeld(t, pool, handlers, "back-1", intake.DispatchIssue{Key: "LEGION-BACK", ResolvedRepo: "acme/widgets", Seq: 1, Type: "issue.updated", Status: "backlog", Title: "LEGION-BACK", Rank: "A"})
	stands("an older event at 1 that shows it in backlog without the label")
}

func TestALevelListingReleasesNothingBeforeTheRootsOwnEventsApply(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	putIssue(t, pool, record.Issue{Key: "LEGION-LEVEL", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-LEVEL", Tree: "LEGION-LEVEL", Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	summary := dispatch.IssueSummary{Key: "LEGION-LEVEL", ResolvedRepo: "acme/widgets", Title: "LEGION-LEVEL", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 3}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := blockers.Reconcile(context.Background(), tx, record.NewStore(), testProject, []dispatch.IssueSummary{summary}); err != nil {
			t.Fatalf("mirror the boot listing: %v", err)
		}
	})
	listed := intake.ListedIssue(summary)
	listed.LinksKnown = true
	reconcileListed(t, pool, admission, []intake.DispatchIssue{listed}, 100, 10)
	if got, applied := issue(t, pool, "LEGION-LEVEL"), appliedOf(t, pool, "LEGION-LEVEL"); got.LastDispatchSeq != 3 || applied != 0 || !admission.HoldsIssue("LEGION-LEVEL") {
		t.Fatalf("LEGION-LEVEL after a level listing at 3 = %#v (applied %d, held %t), want the listing's 3 recorded, no issue fact applied and the key held", got, applied, admission.HoldsIssue("LEGION-LEVEL"))
	}

	var early intake.DispatchHoldProof
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if early.Target, early.Keys, err = admission.HoldCandidates(t.Context(), tx); err != nil {
			t.Fatalf("read the held candidate after the listing: %v", err)
		}
	})
	candidate, ok := early.Keys["LEGION-LEVEL"]
	if !ok || candidate.WorkflowSeq != 3 || candidate.AppliedSeq != 0 {
		t.Fatalf("the listing-only candidate = %+v, present %t, want workflow sequence 3 and applied sequence 0", candidate, ok)
	}
	candidate.AppliedSeq, candidate.CheckedSeq = 3, 3
	early.Keys["LEGION-LEVEL"] = candidate
	applyHeld(t, pool, handlers, "position-before-events", intake.DispatchConsumerPosition{AckFloorStream: 20, HoldProof: &early})
	assertSlots(t, pool, nil)
	if !admission.HoldsIssue("LEGION-LEVEL") {
		t.Fatal("HoldsIssue(LEGION-LEVEL) = false with the record at 3 from the listing alone and no issue fact applied, want it held")
	}

	event := intake.DispatchIssue{Key: "LEGION-LEVEL", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-LEVEL", Rank: "A", HandedOver: true}
	applyHeld(t, pool, handlers, "level-2", event)
	event.Seq = 3
	applyHeld(t, pool, handlers, "level-3", event)
	if applied := appliedOf(t, pool, "LEGION-LEVEL"); applied != 3 {
		t.Fatalf("the applied issue fact of LEGION-LEVEL = %d, want 3: both of its events applied", applied)
	}

	proof := caughtUpProof(t, pool, admission)
	if proof.Keys["LEGION-LEVEL"].AppliedSeq != 3 {
		t.Fatalf("the caught-up keys = %+v, want LEGION-LEVEL named: its record and applied events reached 3", proof)
	}
	applyHeld(t, pool, handlers, "position-after-events", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &proof})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-LEVEL", Index: 0, AdmittedAt: fixedNow}})
}

func TestACaughtUpChildStaysHeldWhileItsHeldParentHasAnUnappliedEvent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	home := "LEGION-HOME"
	putIssue(t, pool, record.Issue{Key: home, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: home, Tree: home, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	putIssue(t, pool, record.Issue{Key: "LEGION-KID", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-KID", Tree: home, Parent: &home, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", LastDispatchSeq: 1})
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: home, ResolvedRepo: "acme/widgets", Title: home, Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 3},
		{Key: "LEGION-KID", ResolvedRepo: "acme/widgets", Title: "LEGION-KID", Status: "todo", Rank: "B", Parent: &home, LastSeq: 3},
	}, 100, 10, false)
	if !admission.HoldsIssue(home) || !admission.HoldsIssue("LEGION-KID") {
		t.Fatal("the reconcile left LEGION-HOME or LEGION-KID unheld, want both held behind their listings at 3")
	}

	parent := intake.DispatchIssue{Key: home, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: home, Rank: "A", HandedOver: true}
	child := intake.DispatchIssue{Key: "LEGION-KID", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-KID", Rank: "B", Parent: home}
	applyHeld(t, pool, handlers, "home-2", parent)
	applyHeld(t, pool, handlers, "kid-2", child)
	child.Seq = 3
	applyHeld(t, pool, handlers, "kid-3", child)
	if kid, kidApplied, homeApplied := issue(t, pool, "LEGION-KID"), appliedOf(t, pool, "LEGION-KID"), appliedOf(t, pool, home); kid.LastDispatchSeq != 3 || kidApplied != 3 || homeApplied != 2 {
		t.Fatalf("LEGION-KID = %#v (applied %d) and LEGION-HOME applied %d, want the child caught up to 3 and its parent at 2", kid, kidApplied, homeApplied)
	}

	behind := caughtUpProof(t, pool, admission)
	if behind.Keys[home].AppliedSeq != 2 || behind.Keys["LEGION-KID"].AppliedSeq != 3 {
		t.Fatalf("the hold candidates = %+v, want the parent at 2 and child at 3", behind)
	}
	parentHold := behind.Keys[home]
	parentHold.AppliedSeq = 3
	behind.Keys[home] = parentHold
	applyHeld(t, pool, handlers, "position-parent-behind", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &behind})
	if !admission.HoldsIssue(home) || !admission.HoldsIssue("LEGION-KID") {
		t.Fatalf("held after the parent's event at 3 stayed unapplied: LEGION-HOME %t, LEGION-KID %t, want both held", admission.HoldsIssue(home), admission.HoldsIssue("LEGION-KID"))
	}
	assertSlots(t, pool, nil)

	parent.Seq = 3
	applyHeld(t, pool, handlers, "home-3", parent)
	proof := caughtUpProof(t, pool, admission)
	kidHold := proof.Keys["LEGION-KID"]
	if proof.Keys[home].AppliedSeq != 3 || kidHold.AppliedSeq != 3 {
		t.Fatalf("the caught-up keys = %+v, want LEGION-HOME and LEGION-KID named: both records and their applied events reached 3", proof)
	}
	childOnly := intake.DispatchHoldProof{Target: proof.Target, Keys: map[string]intake.DispatchHold{"LEGION-KID": kidHold}}
	applyHeld(t, pool, handlers, "position-child-confirmed", intake.DispatchConsumerPosition{AckFloorStream: 55, HoldProof: &childOnly})
	if !admission.HoldsIssue(home) || !admission.HoldsIssue("LEGION-KID") {
		t.Fatalf("held after a proof that confirmed LEGION-KID alone: LEGION-HOME %t, LEGION-KID %t, want both held: the transport left its parent unconfirmed", admission.HoldsIssue(home), admission.HoldsIssue("LEGION-KID"))
	}
	assertSlots(t, pool, nil)

	applyHeld(t, pool, handlers, "position-parent-caught-up", intake.DispatchConsumerPosition{AckFloorStream: 60, HoldProof: &proof})
	if admission.HoldsIssue(home) || admission.HoldsIssue("LEGION-KID") {
		t.Fatalf("held after both caught up to 3 with the consumer at 60 of 100: LEGION-HOME %t, LEGION-KID %t, want both released", admission.HoldsIssue(home), admission.HoldsIssue("LEGION-KID"))
	}
}

func TestAHeldRootTakesAnEarlierParentChangeBeforeItsListedParent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	putIssue(t, pool, record.Issue{Key: "LEGION-MOVED", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-MOVED", Tree: "LEGION-MOVED", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-MOVED", ResolvedRepo: "acme/widgets", Title: "LEGION-MOVED", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 3},
	}, 100, 10, false)
	cut := func(after, parent string, seq int64) {
		t.Helper()
		got := issue(t, pool, "LEGION-MOVED")
		if held := admission.HoldsIssue("LEGION-MOVED"); intake.ParentKey(got.Parent) != parent || got.LastDispatchSeq != seq || got.Tree != "LEGION-MOVED" || !held {
			t.Fatalf("LEGION-MOVED after %s = %#v (held %t), want it held as its own tree at %d under parent %q", after, got, held, seq, parent)
		}
		assertSlots(t, pool, nil)
	}
	cut("the reconcile of its listing at 3", "", 1)

	moved := intake.DispatchIssue{Key: "LEGION-MOVED", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-MOVED", Rank: "A", HandedOver: true, Parent: "LEGION-AWAY"}
	applyHeld(t, pool, handlers, "moved-2", moved)
	cut("its move under LEGION-AWAY at 2", "LEGION-AWAY", 2)

	moved.Seq, moved.Parent = 3, ""
	applyHeld(t, pool, handlers, "moved-3", moved)
	cut("its move back to the top at 3", "", 3)

	proof := caughtUpProof(t, pool, admission)
	if proof.Keys["LEGION-MOVED"].AppliedSeq != 3 {
		t.Fatalf("the caught-up keys = %+v, want LEGION-MOVED named: its record and applied events reached 3", proof)
	}
	applyHeld(t, pool, handlers, "position-below-target", intake.DispatchConsumerPosition{AckFloorStream: 50, HoldProof: &proof})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-MOVED", Index: 0, AdmittedAt: fixedNow}})
	if got := issue(t, pool, "LEGION-MOVED"); intake.ParentKey(got.Parent) != "" || got.Status != "in_progress" {
		t.Fatalf("LEGION-MOVED after its release = %#v, want it in_progress at the top of its own tree", got)
	}
}
