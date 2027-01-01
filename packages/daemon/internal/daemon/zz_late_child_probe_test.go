package daemon

import (
	"fmt"
	"testing"
)

func TestRV2LateNoticeOfALiveChild(t *testing.T) {
	t.Parallel()
	for _, readsNotice := range []string{"late", "in order"} {
		t.Run(readsNotice, func(t *testing.T) {
			t.Parallel()
			h := firstSeenUnder(t, liveParent)
			left := liveParentLeaves["is parked"](h)
			notice := h.storeStopNotice()
			back := h.storeLiveParent("issue.updated", "todo", true, map[string]any{"changed": []string{"status"}})
			todo := h.store(todoRoot)
			if readsNotice == "late" {
				h.deliver(left, back)
				h.admit()
				h.deliver(todo)
				h.rv2List(2)
				h.rv2Say("J before the late notice")
				h.deliver(notice)
			} else {
				h.deliver(left, notice, back)
				h.admit()
				h.deliver(todo)
			}
			h.rv2List(2)
			h.rv2Say(fmt.Sprintf("J child live, notice %s", readsNotice))
		})
	}
}
