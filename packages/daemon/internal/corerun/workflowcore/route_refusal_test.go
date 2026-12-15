package workflowcore_test

import (
	"testing"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The stop-only wrapper explicitly refuses unrelated delivery notices. The
// runner must return that actual refusal, not drop it, fabricate success, or
// turn the defined result into a transport error.
func TestUnrelatedDeliveryNoticeReturnsTheComposedRefusal(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Planning, nil)
	runner := workflowcore.Runner(r.pool, r.adapter()).WithClock(r.clock)
	event := delivery.NewNoticeReady(0, delivery.NoticeReady{To: "legion-legion-legion-208-implementer", Notice: "unbound"})
	result, err := workflowcore.ApplyDelivery(t.Context(), runner, "LEGION", "unbound", event)
	if err != nil {
		t.Fatalf("unrelated notice returned transport error %v, want the owner's refusal", err)
	}
	if len(result.Effects) != 1 || result.Effects[0].Part != composed.PartRoute ||
		result.Effects[0].Route.Kind != composed.RefuseDeliveryEvent || result.Effects[0].Route.Event != delivery.EventNoticeReady {
		t.Fatalf("composed effects = %+v, want the unrelated-notice refusal", result.Effects)
	}
	if n := r.count(`select count(*) from core_obligation_points where core = 'workflow' and project = 'LEGION'`); n != 0 {
		t.Errorf("unrelated notice scheduled %d points, want none", n)
	}
}
