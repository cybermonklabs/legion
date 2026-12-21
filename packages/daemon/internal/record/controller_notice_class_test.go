package record

import (
	"strings"
	"testing"
	"time"
)

// A controller notice of a kind the table classes nowhere is refused when its row is built, and
// so when a row is decoded: an architect's kind that reaches no controller, such as a phase
// worker's end, a filling volume or the telling of a held refresh, is no controller notice. The
// control is the validation before the table, which took every architect kind as a controller
// notice.
func TestAControllerNoticeOfAKindNoRowClassesIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []NoticeKind{"phase-finished", "worker-silent", VolumeNearFullNotice, "pr-merged", RefreshHeldNotice} {
		_, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: kind, Role: "planner"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "unknown controller notice kind") || !strings.Contains(err.Error(), "class") {
			t.Errorf("NewOutboxRow(ControllerNotice{Kind: %s}) = %v, want a refusal naming the kind's missing class", kind, err)
		}
	}
}
