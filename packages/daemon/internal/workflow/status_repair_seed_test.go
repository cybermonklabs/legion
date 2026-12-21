package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestStatusRepairDoesNotWaitForALegacyPendingBasisSeed(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.Status, ancestor.DispatchStatus, ancestor.LastDispatchSeq = "needs_review", "retro", 12
	seedAt(t, pool, *ancestor, phase.Accepting)
	seedOutboxRow(t, pool, gatedRoot, record.PendingBasisSeed{
		Step: record.DesignStepSpec, ArtifactID: gateDoc, BasisArtifactID: basisDoc,
		BasisVersion: 4, Ask: "ask-100", Generation: 1, RegisteredAt: basisEngineNow,
	})

	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	got := statusWrites(t, pool, basisAncestor)
	if len(got) != 1 || got[0].Status != "needs_review" || got[0].ObservedStatus != "retro" {
		t.Fatalf("status writes of %s = %+v, want one repair of the recorded retro", basisAncestor, got)
	}
}
