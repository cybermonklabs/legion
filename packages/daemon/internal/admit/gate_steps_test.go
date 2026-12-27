package admit

import (
	"context"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const criteriaDoc = "artifact-criteria"

func TestUnregisteredStepHoldsTheWorkAndRaisesNoWait(t *testing.T) {
	t.Parallel()
	steps := []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
	t.Run("the step nobody registered", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmissionWithSteps(t, 1, steps, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningRoot(t, pool)
		var reads []string
		admission.UseTaskReader(func(key string) { reads = append(reads, key) })

		applyFact(t, pool, admission, "register-spec", intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root",
			Version: 3, ApprovedVersion: 3, RequestAsk: "ask-approval", Since: record.EventMark{Seq: 5}})

		assertAdmittedInItsSlot(t, pool, "a registration of the spec step while the criteria step is unregistered")
		assertNoAwaitingEffects(t, pool, "LEGION-100")
		if len(reads) != 0 {
			t.Fatalf("the admission pass asked Dispatch to find ready work with the criteria step unregistered: %v", reads)
		}

		seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 1})
		applyFact(t, pool, admission, "register-criteria", intake.GateRegistered{Issue: "LEGION-100", Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, Version: 2})
		if got := issue(t, pool, "LEGION-100"); got.Phase != phase.Admitted || len(reads) != 0 {
			t.Fatalf("the root = %s with the criteria step closed and Dispatch reads %v, want it waiting at admitted", got.Phase, reads)
		}
		applyFact(t, pool, admission, "approve-criteria", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: criteriaDoc,
			Kind: intake.DispatchArtifactApproved, Version: 2, Actor: alice, Mark: seqMark(11)})
		if !slices.Contains(reads, "LEGION-100") {
			t.Fatalf("the approved criteria step did not ask Dispatch to refresh the root's selected work: %v", reads)
		}
		if !holdsSlot(t, pool, "LEGION-100") {
			t.Fatal("the criteria approval released the root's slot")
		}
	})

	t.Run("the step registered and unapproved", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmissionWithSteps(t, 1, steps, slog.New(slog.NewTextHandler(io.Discard, nil)))
		runningRoot(t, pool)
		seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 1})

		applyFact(t, pool, admission, "register-spec", intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root",
			Version: 3, ApprovedVersion: 3, RequestAsk: "ask-approval", Since: record.EventMark{Seq: 5}})
		applyFact(t, pool, admission, "register-criteria", intake.GateRegistered{Issue: "LEGION-100", Step: record.DesignStepCriteria, ArtifactID: criteriaDoc,
			Version: 2, RequestAsk: "ask-criteria", Since: record.EventMark{Seq: 6}})

		waiting := issue(t, pool, "LEGION-100")
		if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting == nil || waiting.Awaiting.Artifact != criteriaDoc ||
			waiting.Awaiting.GateVersion != 2 {
			t.Fatalf("the root = %#v, want it waiting on the Verification document at version 2", waiting.Awaiting)
		}
		assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
		if notices := controllerNotices(t, pool); len(notices) != 0 {
			t.Fatalf("controller notices = %#v, want none: the controller's skill does nothing for a root that waits on a person", notices)
		}
	})
}

func TestGatedStepsCarryEveryStepToAHandedOverChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root, child = "LEGION-208", "LEGION-209"
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, put := range []error{
			seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "B",
				LastDispatchSeq: 1}),
			records.PutGate(context.Background(), tx, record.DesignGate{Issue: root, Step: record.DesignStepCriteria,
				ArtifactID: criteriaDoc, LatestVersion: 2, ApprovedVersion: new(2)}),
			records.PutGate(context.Background(), tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec,
				ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, admission.engine)

	if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 || got.Phase != phase.Merging {
		t.Fatalf("the handed-over child = %#v, want its own tree at generation 2, still merging", got)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		gates, err := records.GatesOf(context.Background(), tx, child)
		if err != nil || len(gates) != 2 {
			t.Fatalf("the carried gates = %#v, %v; want one row for each step the old root held", gates, err)
		}
		for step, want := range map[record.DesignStep]record.DesignGate{
			record.DesignStepCriteria: {Issue: child, Step: record.DesignStepCriteria, ArtifactID: criteriaDoc, LatestVersion: 2, ApprovedVersion: new(2)},
			record.DesignStepSpec:     {Issue: child, Step: record.DesignStepSpec, ArtifactID: "artifact-root", LatestVersion: 4, ApprovedVersion: new(4)},
		} {
			got := gates[step]
			if got.Issue != want.Issue || got.Step != want.Step || got.ArtifactID != want.ArtifactID || got.LatestVersion != want.LatestVersion ||
				got.ApprovedVersion == nil || *got.ApprovedVersion != *want.ApprovedVersion {
				t.Fatalf("the carried %s gate = %#v, want %#v", step, got, want)
			}
		}
		if handedRoot, err := records.HandedOverRoot(context.Background(), tx, child); err != nil || handedRoot == nil ||
			handedRoot.Generation != 2 || !handedRoot.GateCarried {
			t.Fatalf("the handed-over root = %#v, %v; want generation 2 with its gate carried", handedRoot, err)
		}
	})
	if starts := phaseStarts(t, pool, child, claim.RoleMerger, phase.Merging); starts != 1 {
		t.Fatalf("the carried root's merger was started %d times, want once: every carried step is open, so its phase runs", starts)
	}
}

func TestUnregisteredStepDoesNotHideTheWaitARegisteredStepRaises(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	runningRoot(t, pool)

	applyFact(t, pool, admission, "register-spec", intake.GateRegistered{Issue: "LEGION-100", ArtifactID: "artifact-root",
		Version: 3, RequestAsk: "ask-approval", Since: record.EventMark{Seq: 5}})

	waiting := issue(t, pool, "LEGION-100")
	if waiting.Phase != phase.AwaitingPerson || waiting.Awaiting == nil || waiting.Awaiting.Artifact != "artifact-root" ||
		waiting.Awaiting.GateVersion != 3 {
		t.Fatalf("the root = %#v, want it waiting on its primary document at version 3", waiting.Awaiting)
	}
	assertSlots(t, pool, []record.Slot{{Issue: "LEGION-100", Index: 0, AdmittedAt: fixedNow}})
}

func TestGatedStepsKeepTheStaleApprovalOfItsOwnDocument(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, put := range []error{
			records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", Step: record.DesignStepCriteria,
				ArtifactID: criteriaDoc, LatestVersion: 3, ApprovedVersion: new(2)}),
			records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-ROOT", Step: record.DesignStepSpec,
				ArtifactID: "artifact-root", LatestVersion: 5, ApprovedVersion: new(5)}),
		} {
			if put != nil {
				t.Fatalf("seed the gates: %v", put)
			}
		}
	})

	readmitRoot(t, pool, admission)

	assertStartApproval(t, architectStartRows(t, pool), record.DesignStepCriteria, 2, 3)
}

func TestABootOnAShorterListHoldsARootItsCatchUpHasNotReached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		catchUp bool
	}{
		{name: "the boot's catch-up holds the root", catchUp: true},
		{name: "nothing holds the root"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria},
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-100", "A")
			var reads []string
			admission.UseTaskReader(func(key string) { reads = append(reads, key) })
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepSpec,
				ArtifactID: "artifact-root", LatestVersion: 1})
			seedGate(t, pool, record.DesignGate{Issue: "LEGION-100", Step: record.DesignStepCriteria,
				ArtifactID: criteriaDoc, LatestVersion: 4, ApprovedVersion: new(4)})
			if tc.catchUp {
				admission.HoldForCatchUp("LEGION-100")
			}

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Title: "LEGION-100", Status: "in_progress",
					Rank: "A", HandedOver: handed, LastSeq: 1},
			}, 1, 1, false)
			if got := slices.Contains(reads, "LEGION-100"); got == tc.catchUp || !holdsSlot(t, pool, "LEGION-100") {
				t.Fatalf("on boot with catch-up %t the root's slot and task reads %v did not match its work eligibility", tc.catchUp, reads)
			}
			if !tc.catchUp {
				return
			}

			applyFact(t, pool, admission, "criteria-v5", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: criteriaDoc,
				Kind: intake.DispatchArtifactVersion, Version: 5, Mark: seqMark(7)})
			admission.ReleaseCatchUp("LEGION-100")
			applyFact(t, pool, admission, "catch-up-applied", intake.CatchUpApplied{Issue: "LEGION-100", Through: 7})

			if got := issue(t, pool, "LEGION-100"); got.Phase != phase.Admitted || slices.Contains(reads, got.Key) {
				t.Fatalf("the root once catch-up applied version 5 = %s with task reads %v, want it awaiting a valid approval", got.Phase, reads)
			}
			var gate record.DesignGate
			inTx(t, pool, func(tx pgx.Tx) {
				gates, err := record.NewStore().GatesOf(context.Background(), tx, "LEGION-100")
				if err != nil {
					t.Fatalf("read the gates of LEGION-100: %v", err)
				}
				gate = gates[record.DesignStepCriteria]
			})
			if gate.LatestVersion != 5 || classify.DesignGateOpen(gate) {
				t.Fatalf("the criteria gate after the catch-up = %#v, want it at version 5 and closed", gate)
			}
		})
	}
}
