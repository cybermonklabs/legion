package workflowcore_test

import (
	"testing"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// Filtering the composed result to workflow effects would hide the three
// table points the runner must durably schedule for an owed task.
func TestApplyReturnsTheActualComposedEffects(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	result, err := workflowcore.Runner(r.facts, r.adapter()).WithClock(r.clock).Apply(t.Context(), issueKey, report.Key,
		workflowcore.Event(issueKey, workflow.NewReport(0, report)))
	if err != nil {
		t.Fatal(err)
	}
	var owed, points int
	for _, effect := range result.Effects {
		switch effect.Part {
		case composed.PartWorkflow:
			if effect.Workflow.Kind == workflow.EffectOweTask {
				owed++
			}
		case composed.PartTable:
			if effect.Table.Kind == composed.AskPoint {
				points++
			}
		}
	}
	if owed != 1 || points != 3 {
		t.Fatalf("composed output has %d owed tasks and %d table points, want 1 and 3", owed, points)
	}
	if n := r.count(`select count(*) from outbox where kind = 'core_point' and project = 'LEGION' and payload->>'core' = 'workflow'`); n != 3 {
		t.Fatalf("the committed project has %d scheduled points, want 3", n)
	}
	if n := r.count(`select count(*) from core_live_obligations where core = 'workflow' and project = 'LEGION'
		and issue = $1 and generation = 7 and kind = 'step' and subject = 'LEGION-208/default/2/implementer/1' and episode = 1`, issueKey); n != 1 {
		t.Fatalf("the exact live obligation projection has %d rows, want 1", n)
	}
}
