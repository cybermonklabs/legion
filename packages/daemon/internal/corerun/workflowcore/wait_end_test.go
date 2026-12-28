package workflowcore_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAPassTheGateHoldsEndsItsRunPassedAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Testing)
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
