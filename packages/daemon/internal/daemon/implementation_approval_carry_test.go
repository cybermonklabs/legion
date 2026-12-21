package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestImplementationKeepsVerificationPairedWithTheOriginalApproval(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, []record.DesignStep{record.DesignStepSpec, record.DesignStepCriteria}, nil)
	r.runner.dispatch = carriedImplementationApprovalDispatch{&implementationApprovalDispatch{approvedSpec: 3, latestSpec: 3}}
	start := implementationStart(startsRoot, "ready", "coder", phase.Step)
	seedImplementationStarts(t, r, startsRoot, start)
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, startsRoot, start, r.clock))
	if err := r.runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if r.spawns() != 1 || outboxRowsOfKind(t, r.pool, startsRoot, record.OutboxKindSupervise) != 0 {
		t.Fatalf("implementation with a carried spec approval and its original paired Verification: spawns=%d, want one", r.spawns())
	}
}

type carriedImplementationApprovalDispatch struct {
	*implementationApprovalDispatch
}

func (d carriedImplementationApprovalDispatch) Reviews(ctx context.Context, artifact string) ([]dispatch.Review, error) {
	const ask = "original-joint-approval"
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	switch artifact {
	case startsRoot + "-spec":
		return []dispatch.Review{
			{Version: 3, State: "approved", Actor: person, CarriesVersion: new(2), CarryKnown: true},
			{Version: 2, State: "approved", Actor: person, AskID: ask, CarryKnown: true},
		}, nil
	case startsRoot + "-verification":
		return []dispatch.Review{{Version: 7, State: "approved", Actor: person, AskID: ask, CarryKnown: true}}, nil
	default:
		return d.implementationApprovalDispatch.Reviews(ctx, artifact)
	}
}
