package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A child can start before its root merges, but its work still holds the root's close.

// lineOffersASlot says whether the waiting line offers key one of the project's slots, read as
// an admission pass reads it (record.ReadLineFacts, record.Waiting).
func lineOffersASlot(t *testing.T, rig *waitRig, key string) bool {
	t.Helper()
	offered := false
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		issues, err := records.LiveIssues(t.Context(), tx, "LEGION")
		if err != nil {
			return err
		}
		facts, err := record.ReadLineFacts(t.Context(), tx, records, "LEGION", issues, nil)
		if err != nil {
			return err
		}
		line, _ := record.Waiting(issues, nil, facts)
		offered = slices.ContainsFunc(line, func(entry record.LineEntry) bool { return entry.Issue.Key == key })
		return nil
	})
	return offered
}

// beneath is the keys the stored wait of key names as the issues beneath it.
func (r *waitRig) beneath(key string) []string {
	r.t.Helper()
	var keys []string
	for _, item := range r.stored(key).Beneath {
		keys = append(keys, item.Key)
	}
	return keys
}

func TestAMergedRootWaitsForAChildThatWasReadyBeforeItsMerge(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.seedChild(waitChild, phase.Admitted, "todo")
	seedGate(t, rig.pool, record.DesignGate{Issue: waitRoot, ArtifactID: "spec-208", LatestVersion: 1, ApprovedVersion: new(1)})

	if !lineOffersASlot(t, rig, waitChild) {
		t.Fatalf("the line offers %s no slot before %s merges", waitChild, waitRoot)
	}

	rig.mergeRoot()

	rig.stands(waitRoot, phase.Verifying, "testing")
	if record.Accepted(rig.issue(waitRoot)) {
		t.Fatalf("%s in verifying reads as accepted, want not: its head merged already", waitRoot)
	}
	if !lineOffersASlot(t, rig, waitChild) {
		t.Fatalf("the line offers %s no slot after its root's merge, want it started", waitChild)
	}
	if got := rig.beneath(waitRoot); !slices.Equal(got, []string{waitChild}) {
		t.Fatalf("the stored wait's issues beneath %s = %v, want %s", waitRoot, got, waitChild)
	}
}

// A child whose own close waits in verifying holds its parent's close and not its sign-off: the
// parent's head should carry the child's merged work, which it does, so the sign-off is taken,
// while the parent's own close waits for the child until it closes. The control is the same child
// at work in implementing, whose sign-off is refused.
func TestAChildInVerifyingHoldsTheCloseAndNotTheSignOff(t *testing.T) {
	t.Parallel()
	t.Run("the sign-off is taken", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Accepting, "needs_review")
		rig.seedChild(waitChild, phase.Verifying, "testing")
		result := rig.fact(rootsSignOff(t, rig.pool, rig.engine, waitRoot))
		if result.Refusal != nil {
			t.Fatalf("the sign-off over a child in verifying = %+v, want it taken", result.Refusal)
		}
		rig.stands(waitRoot, phase.Retro, "retro")
	})

	t.Run("control: a child at work holds the sign-off", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Accepting, "needs_review")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		result := rig.fact(rootsSignOff(t, rig.pool, rig.engine, waitRoot))
		if result.Refusal == nil || result.Refusal.Code != signOffChildInWorkflow {
			t.Fatalf("the sign-off over a child at work = %+v, want %s", result.Refusal, signOffChildInWorkflow)
		}
	})

	t.Run("the close waits for it", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Verifying, "testing")
		rig.mergeRoot()
		if got := rig.beneath(waitRoot); !slices.Equal(got, []string{waitChild}) {
			t.Fatalf("the stored wait's issues beneath %s = %v, want %s: a child in verifying holds the close", waitRoot, got, waitChild)
		}
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
}

// A child the architect filed in Dispatch and never released, standing in backlog with no record
// of its own, holds its root's close: the read answers it under the issue, and the children-first
// rule reads it as open. Its move to icebox frees the close at the next read.
func TestTheCloseWaitsForAFiledChildInBacklog(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	filed := []dispatch.IssueChild{{Key: "LEGION-290", Status: "backlog"}}

	rig.read(waitRoot, answerOf(waitRoot, filed, passing("c-after", waitRootMerge)))

	rig.stands(waitRoot, phase.Verifying, "testing")
	stored := rig.stored(waitRoot)
	if len(stored.OpenChildren) != 1 || stored.OpenChildren[0].Key != "LEGION-290" {
		t.Fatalf("the stored wait's open children = %+v, want the filed child in backlog", stored.OpenChildren)
	}

	rig.read(waitRoot, answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-290", Status: "icebox"}}, passing("c-after", waitRootMerge)))

	closedOnChecks(t, rig, waitRoot)
}

func TestOnlyAQueuedRootWithoutANextChangeCanBeAdopted(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		tree       string
		nextChange uint64
		eligible   bool
	}{
		{name: "queued root that never ran", tree: waitChild, eligible: true},
		{name: "queued root with an open next change", tree: waitChild, nextChange: changeGeneration},
		{name: "member of another tree", tree: waitRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedChild(waitChild, phase.Admitted, "todo")
			issue := rig.issue(waitChild)
			issue.Tree, issue.Generation, issue.NextChange, issue.HandedOver = tc.tree, changeGeneration, tc.nextChange, true
			seedIssue(t, rig.pool, issue)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				got, err := rig.engine.CanAdoptQueuedRoot(t.Context(), tx, issue)
				if err == nil && got != tc.eligible {
					t.Errorf("adoption eligibility for %s = %t, want %t", tc.name, got, tc.eligible)
				}
				return err
			})
		})
	}
}
