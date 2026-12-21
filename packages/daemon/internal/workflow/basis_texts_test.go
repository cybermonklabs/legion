package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheKeptDecisionsTaskNamesThePersonsOlderApproval(t *testing.T) {
	t.Parallel()
	task, kept := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208",
		record.KeptDecisions{KeptApproval: record.KeptApproval{Step: record.DesignStepSpec, Approved: 2, Latest: 5}})
	if kept.Step != record.DesignStepSpec || kept.Approved != 2 || kept.Latest != 5 {
		t.Fatalf("kept approval = %+v, want spec versions 2 and 5", kept.KeptApproval)
	}
	for _, detail := range []string{"version 2", "version 5", "LEGION-208"} {
		if !strings.Contains(task, detail) {
			t.Errorf("start task %q omits %q", task, detail)
		}
	}
	decided, _ := KeptDecisionsTask(KeptGates{}, specGated, "LEGION-208", record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: "dispatch://LEGION-208/spec",
		Decision: record.DecisionDesignApproved, Actor: "user:alice"}}})
	if strings.Contains(decided, "view on an approved ancestor") || strings.Contains(decided, "Request approval") {
		t.Fatalf("start task %q without a kept version asks for approval", decided)
	}
}
