package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A stale start must spend its delivery key through the daemon's real core runner, or the core
// will treat the next start of the same task as already owed. Advance the generation after the
// planner's completion queues the implementer's start, so the generation fence drops it.
func TestAStaleStartOfATaskTheWorkflowCoreOwedTellsTheCoreItIsDone(t *testing.T) {
	t.Parallel()
	rig := newOneStartRig(t)
	start := theOneStartRow(t, rig.pool, rig.issue.Key)
	decoded, err := record.DecodeOutboxPayload(start.row)
	request, ok := decoded.(record.SuperviseRequest)
	if err != nil || !ok || request.OwedEffect == 0 {
		t.Fatalf("the implementer's start names owed effect %d (%v); want one: the case's own premise", request.OwedEffect, err)
	}
	owed := core.EffectID(request.OwedEffect)
	moved := rig.issue
	moved.Generation = 2
	putOutboxIssue(t, rig.pool, rig.runner.records, moved)
	out := coreRuntime(t, rig.pool, rig.engine).newOutbox(nil, rig.sup, nil, nil, false)
	if err := out.execute(context.Background(), start.row); err != nil {
		t.Fatalf("run the stale start row: %v", err)
	}
	if _, found := rig.sup.Machine(rig.token); found {
		t.Fatal("the stale start created the implementer's claim, want it dropped by its validator")
	}
	if !coreKeySpent(t, rig.pool, rig.issue.Key, workflowcore.DeliveredKey(owed)) {
		t.Fatalf("the core was not told it is done with effect %d of the stale start", owed)
	}
}
