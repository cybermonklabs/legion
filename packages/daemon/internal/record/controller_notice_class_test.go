package record

import (
	"strings"
	"testing"
	"time"
)

func TestAControllerNoticeOfAKindNoRowClassesIsRefused(t *testing.T) {
	t.Parallel()
	for _, kind := range []NoticeKind{"phase-finished", "worker-silent", VolumeNearFullNotice, "pr-merged", RefreshHeldNotice} {
		_, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: kind, Role: "planner"}, time.Now())
		if err == nil || !strings.Contains(err.Error(), "unknown controller notice kind") || !strings.Contains(err.Error(), "class") {
			t.Errorf("NewOutboxRow(ControllerNotice{Kind: %s}) = %v, want a refusal naming the kind's missing class", kind, err)
		}
	}
}
