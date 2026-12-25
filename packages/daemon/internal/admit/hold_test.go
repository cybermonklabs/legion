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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	if got := issue(t, pool, "LEGION-750"); got.Status != "done" {
		t.Fatalf("reconciled status = %q, want done once the consumer has caught up", got.Status)
	}
	assertSlots(t, pool, nil)
}

func TestReconcileHoldsARootUntilTheDispatchConsumerReachesTheStreamPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{Key: "LEGION-99999014", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999014", Tree: "LEGION-99999014", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Title: "LEGION-99999014", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-short", intake.DispatchConsumerPosition{AckFloorStream: 4}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-short: %v", err)
	}
	if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact unrelated: %v", err)
	}
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 5}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999014", Index: 0, AdmittedAt: fixedNow}})
}

func TestPromotionHoldsADeferredRootAcrossUnrelatedFactsUntilTheStreamPositionCatchesUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		replay  func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
		waiting []string
	}{
		{
			name: "a non-Dispatch fact",
			replay: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated-linger", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact linger: %v", err)
				}
			},
			waiting: []string{"LEGION-99999014", "LEGION-99999038"},
		},
		{
			name: "another recorded tree's issue.updated",
			replay: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				apply(t, pool, admission, "other-rename", intake.DispatchIssue{Key: "LEGION-99999038", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "in_progress", Title: "renamed", Rank: "Z"}, engineStub{})
			},
			// The rename carries no hand-over, so LEGION-99999038 is handed over no longer and its
			// first phase starts no longer, which takes it out of the line its row would hold.
			waiting: []string{"LEGION-99999014"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-99999038", "Z")
			putIssue(t, pool, record.Issue{Key: "LEGION-99999014", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999014", Tree: "LEGION-99999014", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Title: "LEGION-99999014", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
			}, 3, 1, false)
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999038", Index: 0, AdmittedAt: fixedNow}})

			tc.replay(t, pool, admission)

			if got := issue(t, pool, "LEGION-99999014"); got.Status != "todo" {
				t.Fatalf("LEGION-99999014 promoted by an unrelated fact while the stream position was still owed = %#v", got)
			}
			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999038", Index: 0, AdmittedAt: fixedNow}})

			if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 3}, engineStub{}, admission); err != nil {
				t.Fatalf("ApplyFact position-reached: %v", err)
			}
			if _, err := applyRankedFact(t, context.Background(), pool, "timer", "another-unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED-2", Generation: 1}, engineStub{}, admission); err != nil {
				t.Fatalf("ApplyFact another-unrelated: %v", err)
			}
			assertWaiting(t, pool, tc.waiting)
			if got := issue(t, pool, "LEGION-99999014"); got.Status != "in_progress" {
				t.Fatalf("LEGION-99999014 = %#v, want in_progress once the stream position catches up", got)
			}
		})
	}
}

func TestReconcileReleasesImmediatelyWhenTheDispatchConsumerIsIdle(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	admission := newAdmission(t, 1, log)

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999001", ResolvedRepo: "acme/widgets", Title: "A", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 5},
		{Key: "LEGION-99999008", ResolvedRepo: "acme/widgets", Title: "B", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 7},
	}, 0, 0, true)
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999001", Index: 0, AdmittedAt: fixedNow}})
	assertWaiting(t, pool, []string{"LEGION-99999001", "LEGION-99999008"})

	admission = newAdmission(t, 1, log)
	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999001", ResolvedRepo: "acme/widgets", Title: "A", Status: "in_progress", Rank: "A", HandedOver: handed, LastSeq: 5},
		{Key: "LEGION-99999008", ResolvedRepo: "acme/widgets", Title: "B", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 8},
	}, 0, 0, true)
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999001", Index: 0, AdmittedAt: fixedNow}})

	apply(t, pool, admission, "a-done", intake.DispatchIssue{Key: "LEGION-99999001", ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "done", Title: "A", Rank: "A"}, engineStub{})
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999008", Index: 0, AdmittedAt: fixedNow}})
}

func TestReleaseAppliesTheHeldSummaryBeforePromotingSoAnUnlabeledRootIsNeverAdmitted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	putIssue(t, pool, record.Issue{Key: "LEGION-99999014", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999014", Tree: "LEGION-99999014", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Title: "LEGION-99999014", Status: "todo", Rank: "A", LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 5}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := issue(t, pool, "LEGION-99999014"); got.HandedOver {
		t.Fatalf("released LEGION-99999014 = %#v, want HandedOver false: the held summary showed the label gone", got)
	}
	assertSlots(t, pool, nil)
	assertWaiting(t, pool, nil)
}

func TestReconcileHoldsAnUnrecordedKeyBehindTheStreamWhateverItsListedStatus(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Title: "LEGION-99999014", Status: "backlog", Rank: "A", HandedOver: handed, LastSeq: 5},
	}, 10, 2, false)
	if got := maybeIssue(t, pool, "LEGION-99999014"); got != nil {
		t.Fatalf("unrecorded backlog key was recorded at boot = %#v, want none until release", got)
	}
	assertSlots(t, pool, nil)

	apply(t, pool, admission, "stale-todo-replay", intake.DispatchIssue{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: "LEGION-99999014", Rank: "A", HandedOver: handed}, engineStub{})
	if got := maybeIssue(t, pool, "LEGION-99999014"); got != nil {
		t.Fatalf("stale replay recorded LEGION-99999014 while held = %#v, want it to wait for release", got)
	}
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact position-reached: %v", err)
	}
	if got := maybeIssue(t, pool, "LEGION-99999014"); got != nil {
		t.Fatalf("released LEGION-99999014 = %#v, want it left unrecorded: the listing never showed it todo", got)
	}
	assertSlots(t, pool, nil)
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

	apply(t, pool, admission, "label-added", intake.DispatchIssue{Key: "LEGION-8", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-8", Rank: "A", HandedOver: true}, engineStub{})
	if got := issue(t, pool, "LEGION-8"); !got.HandedOver || got.Status != "todo" {
		t.Fatalf("LEGION-8 while held = %#v, want the newer label-adding event recorded (todo, handed over)", got)
	}
	assertSlots(t, pool, nil)

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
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
	engine := workflow.New(real, workflow.Config{Project: testProject, Repositories: testRepositories, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	admission := New(failing, engine, 1, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = func() time.Time { return fixedNow }
	putIssue(t, pool, record.Issue{Key: "LEGION-99999014", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999014", Tree: "LEGION-99999014", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})

	reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
		{Key: "LEGION-99999014", ResolvedRepo: "acme/widgets", Title: "LEGION-99999014", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: 2},
	}, 5, 2, false)
	assertSlots(t, pool, nil)

	failing.fail = true
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 5}, engineStub{}, admission); err == nil {
		t.Fatal("ApplyFact with a failing store succeeded, want the injected error")
	}
	if !admission.Held() {
		t.Fatal("Held() = false after a failed release, want the hold left intact")
	}
	assertSlots(t, pool, nil)

	failing.fail = false
	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-retried", intake.DispatchConsumerPosition{AckFloorStream: 5}, engineStub{}, admission); err != nil {
		t.Fatalf("ApplyFact retry: %v", err)
	}
	if admission.Held() {
		t.Fatal("Held() = true after a successful release, want the hold cleared")
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999014", Index: 0, AdmittedAt: fixedNow}})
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

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10}, engineStub{}, admission); err != nil {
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

	if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 10},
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

func TestAHeldRootKeepsItsPlaceAndNothingBehindItTakesTheSlot(t *testing.T) {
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
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			putIssue(t, pool, record.Issue{Key: "LEGION-99999022", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999022", Tree: "LEGION-99999022", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
			putIssue(t, pool, record.Issue{Key: "LEGION-99999033", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "LEGION-99999033", Tree: "LEGION-99999033", Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1})
			if tc.catchUp {
				admission.HoldForCatchUp("LEGION-99999022")
			}

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-99999022", ResolvedRepo: "acme/widgets", Title: "LEGION-99999022", Status: "todo", Rank: "A", HandedOver: handed, LastSeq: tc.heldLastSeq},
				{Key: "LEGION-99999033", ResolvedRepo: "acme/widgets", Title: "LEGION-99999033", Status: "todo", Rank: "B", HandedOver: handed, LastSeq: 1},
			}, 3, 1, false)
			assertSlots(t, pool, nil)
			assertWaiting(t, pool, []string{"LEGION-99999022", "LEGION-99999033"})

			if tc.heldLastSeq > 1 {
				if _, err := applyRankedFact(t, context.Background(), pool, "dispatch", "position-reached", intake.DispatchConsumerPosition{AckFloorStream: 3}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact position-reached: %v", err)
				}
			} else {
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated", intake.LingerExpired{Issue: "LEGION-UNRELATED", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact unrelated: %v", err)
				}
			}

			if tc.catchUp {
				assertSlots(t, pool, nil)
				assertWaiting(t, pool, []string{"LEGION-99999022", "LEGION-99999033"})

				admission.ReleaseCatchUp("LEGION-99999022")
				if _, err := applyRankedFact(t, context.Background(), pool, "timer", "unrelated-after-catch-up", intake.LingerExpired{Issue: "LEGION-UNRELATED-2", Generation: 1}, engineStub{}, admission); err != nil {
					t.Fatalf("ApplyFact unrelated-after-catch-up: %v", err)
				}
			}

			assertSlots(t, pool, []record.Slot{{Issue: "LEGION-99999022", Index: 0, AdmittedAt: fixedNow}})
			assertWaiting(t, pool, []string{"LEGION-99999022", "LEGION-99999033"})
		})
	}
}
