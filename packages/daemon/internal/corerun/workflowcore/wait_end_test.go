package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A pass the merge's gate holds at its step, waiting for the attestation, ends the step's run in
// the same apply with the end the core named, as the engine's waitAttestation did: the issue is
// written where the step began to wait, so the fact's settle ends the run passed, and no later fact
// finds it open and ends it as stopped.
func TestAPassTheGateHoldsEndsItsRunPassedAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing, nil)
	r.seedEntry(claim.RoleTester, record.RunEntry{Entry: 1, Task: "test", Given: "test"})
	r.carry("gate", func(s *workflow.State) { s.Tasks[0].Wait = workflow.WaitAttestation },
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 3, Role: "tester", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-test", Commit: "c3"}})
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'tester' and run = 'ended' and end_commit = 'c3'`, issueKey); n != 1 {
		t.Fatalf("the tester's runs ended at c3 = %d, want its run ended in the apply that held its pass", n)
	}
	var passed int
	for _, write := range payloads[record.StepRecord](r, record.StepRecord{}.OutboxKind()) {
		if write.Role == "tester" && write.Result != nil && *write.Result == "passed" {
			passed++
		}
	}
	if passed != 1 {
		t.Fatalf("the tester's passed step records = %d, want 1", passed)
	}
}
