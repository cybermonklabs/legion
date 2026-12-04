package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An earlier release's carried-gate-opened reason (workflow/gate.go:applyArtifact), which the outbox
// relayed as the parked-decision notice's reason (daemon/parked_decision.go:parkDecision): "a
// human approved %s's spec document at version %d, which opens the gate %s carried; any child
// waiting on it starts", the old root first and the carrying issue second. The branch sends
// issue: the carrying issue and ref: the old root's document (workflow.CarriedGateOpenedNotice,
// record.KeptDecisionNoticeOf), so the spec a person approved is the document `ref` names, not
// the spec of `issue`.
func TestAKeptCarriedGateSaysWhoseSpecWasApproved(t *testing.T) {
	t.Parallel()
	opened := workflow.CarriedGateOpenedNotice("LEGION-1", "LEGION-9", record.DesignStepSpec, 3, "user:alice",
		time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC))
	kept := record.KeptDecisionNoticeOf(opened.Issue, "LEGION-1",
		record.ParkedDecision{Ref: opened.Ref, Decision: record.DecisionCarriedGateOpened, Actor: opened.Actor, At: opened.At}, opened.Version)
	if opened.Issue != "LEGION-1" || kept.Issue != "LEGION-1" || kept.Ref != "dispatch://LEGION-9/spec" || kept.Version != 3 || kept.Actor != "user:alice" ||
		kept.Decision != string(record.DecisionCarriedGateOpened) {
		t.Fatalf("the kept carried-gate-opened notice is issue %q ref %q version %d by %q as %q; want issue LEGION-1 (the carrier) and ref the spec of LEGION-9 (the old root) at version 3 by user:alice as %s",
			kept.Issue, kept.Ref, kept.Version, kept.Actor, kept.Decision, record.DecisionCarriedGateOpened)
	}
}
