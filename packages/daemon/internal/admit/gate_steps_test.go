package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// criteriaDoc identifies the verification document separately from the requirements.
const criteriaDoc = "artifact-criteria"

// The carried merger resumes without copying either of the old root's legacy approval rows.
func TestHandedOverMergerDoesNotCopyLegacyGateRows(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	const root, child = "LEGION-208", "LEGION-209"
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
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
		if err != nil || len(gates) != 0 {
			t.Fatalf("the replacement root's legacy gates = %#v, %v; want none", gates, err)
		}
		if handedRoot, err := records.HandedOverRoot(context.Background(), tx, child); err != nil || handedRoot == nil ||
			handedRoot.Generation != 2 {
			t.Fatalf("the handed-over root = %#v, %v; want generation 2", handedRoot, err)
		}
	})
	if starts := phaseStarts(t, pool, child, claim.RoleMerger, phase.Merging); starts != 1 {
		t.Fatalf("the carried root's merger was started %d times, want once without a copied gate", starts)
	}
}

func TestReadmissionRetainsSeparateRequirementsAndVerificationApprovals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	parkedRoot(t, pool)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if added, err := records.RecordDesignApproval(ctx, tx, "LEGION-ROOT", criteriaDoc, record.DesignStepCriteria, 2, record.EventMark{}); err != nil || !added {
			t.Fatalf("record verification approval: %t, %v", added, err)
		}
		if added, err := records.RecordDesignApproval(ctx, tx, "LEGION-ROOT", "artifact-root", record.DesignStepSpec, 5, record.EventMark{}); err != nil || !added {
			t.Fatalf("record requirements approval: %t, %v", added, err)
		}
	})

	readmitRoot(t, pool, admission)

	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		spec, criteria, err := records.DesignApproved(ctx, tx, "LEGION-ROOT", "artifact-root", criteriaDoc)
		if err != nil || !spec || !criteria {
			t.Fatalf("distinct approvals = %t, %t, %v; want both retained", spec, criteria, err)
		}
		spec, criteria, err = records.DesignApproved(ctx, tx, "LEGION-ROOT", criteriaDoc, "artifact-root")
		if err != nil || spec || criteria {
			t.Fatalf("swapped approvals = %t, %t, %v; want neither", spec, criteria, err)
		}
	})
}

// The boot catch-up's hold fences ready work until the consumer finishes the window.
func TestABootHoldsWorkStartUntilItsCatchUpReleasesTheRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// catchUp is whether the boot holds the root for the catch-up of its event window.
		catchUp bool
		// boots is where the boot's own pass leaves the root.
		boots phase.Phase
	}{
		{name: "the boot's catch-up holds the root", catchUp: true, boots: phase.Admitted},
		{name: "nothing holds the root", boots: phase.Planning},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmissionWithSteps(t, 1, []record.DesignStep{record.DesignStepCriteria},
				slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, "LEGION-100", "A")
			seedWorkStart(t, pool, "LEGION-100", 1, fixedNow)
			if tc.catchUp {
				admission.HoldForCatchUp("LEGION-100")
			}

			// The boot's own pass, with the Dispatch consumer already at the position it
			// measured, so the catch-up hold is the only hold in it.
			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{
				{Key: "LEGION-100", ResolvedRepo: "acme/widgets", Title: "LEGION-100", Status: "in_progress",
					Rank: "A", HandedOver: handed, LastSeq: 1},
			}, 1, 1, false)
			if got := issue(t, pool, "LEGION-100").Phase; got != tc.boots {
				t.Fatalf("the root after boot = %s, want %s", got, tc.boots)
			}
			if !tc.catchUp {
				return
			}

			// A later draft does not remove the recorded start.
			applyFact(t, pool, admission, "criteria-v5", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: criteriaDoc,
				Kind: intake.DispatchArtifactVersion, Version: 5, Mark: seqMark(7)})
			admission.ReleaseCatchUp("LEGION-100")
			applyFact(t, pool, admission, "catch-up-applied", intake.CatchUpApplied{Issue: "LEGION-100", Through: 7})

			if got := issue(t, pool, "LEGION-100").Phase; got != phase.Planning {
				t.Fatalf("the root after catch-up = %s; want planning even with a newer draft", got)
			}
		})
	}
}
