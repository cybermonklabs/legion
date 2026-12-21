package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestStatusRepairDoesNotWaitForALegacyApprovalRead(t *testing.T) {
	t.Parallel()
	pool, engine, _ := registeredPending(t)
	ancestor := issueRecord(t, pool, basisAncestor)
	ancestor.Status, ancestor.DispatchStatus, ancestor.LastDispatchSeq = "needs_review", "retro", 12
	seedAt(t, pool, *ancestor, phase.Accepting)
	if _, err := pool.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('pending_basis_seed', $1, jsonb_build_object('step', 'spec', 'artifactId', $2::text,
			'basisArtifactId', $3::text, 'basisVersion', 4, 'ask', 'ask-100', 'generation', 1,
			'registeredAt', $4::timestamptz), 0, $4, '')`, gatedRoot, gateDoc, basisDoc, basisEngineNow); err != nil {
		t.Fatal(err)
	}

	applyRefusingNothing(t, pool, engine, intake.ControllerTick{})
	got := statusWrites(t, pool, basisAncestor)
	if len(got) != 1 || got[0].Status != "needs_review" || got[0].ObservedStatus != "retro" {
		t.Fatalf("status writes of %s = %+v, want one repair of the recorded retro", basisAncestor, got)
	}
}
