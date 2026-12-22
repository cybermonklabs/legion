package workflowcore_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// The ready events route through the adapter unspent and their start_ready operations are carried:
// a ready or ready_first_start event spends no key, whatever the step answered, so its replay
// reaches the core, which judges the record as it stands; a start_ready effect is carried, kept by
// nothing (no obligation, no runner-kept send); and the keys name the trigger, the issue, its
// generation and the task, for tracing alone.
//
// The faults it catches: a ready key spent (a replay answered from the kept result, and a later
// trigger under the same key never reaching the core), and a start_ready dropped or kept.
func TestReadyEventsRouteUnspentAndTheirStartsAreCarried(t *testing.T) {
	t.Parallel()
	c := workflowcore.Core{}
	for _, e := range []workflow.Event{
		workflow.NewReady(10, workflow.Ready{Generation: 2, Source: workflow.ReadyVersion}),
		workflow.NewReadyFirstStart(10, workflow.ReadyFirstStart{Generation: 2, Task: "a", Place: 1}),
	} {
		if c.Spent(e, workflow.State{}, workflow.State{}) {
			t.Errorf("the %s event spends its key, want none spent", e.Kind)
		}
	}
	view := c.Effect(workflow.Effect{ID: 7, Kind: workflow.EffectStartReady, Ready: workflow.ReadyOp{Act: workflow.ReadyPrepare, Task: "a", Place: 1}})
	if !view.Carry || view.Keep || view.Ends != 0 {
		t.Errorf("the start_ready effect's view = %+v, want carried, kept by nothing and ending nothing", view)
	}
	if got, want := workflowcore.ReadyKey("LEG-7", workflow.Ready{Generation: 2, Source: workflow.ReadyPass, CompletedTask: "a"}), "ready:pass:LEG-7:2:a"; got != want {
		t.Errorf("the ready key = %q, want %q", got, want)
	}
	if got, want := workflowcore.ReadyFirstStartKey("LEG-7", workflow.ReadyFirstStart{Generation: 2, Task: "b", Place: 1}), "ready-first-start:LEG-7:2:b:1"; got != want {
		t.Errorf("the ready_first_start key = %q, want %q", got, want)
	}
}
