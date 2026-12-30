//go:build testhooks

package testserver

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (c *FakeLiveConn) DeltasQueued(t *testing.T) map[string][]core.DeliveryLiveDelta {
	t.Helper()
	deltas := map[string][]core.DeliveryLiveDelta{}
	for {
		select {
		case sent := <-c.Frames:
			switch frame := sent.Frame.(type) {
			case core.DeliveryLiveDelta:
				deltas[frame.Sub] = append(deltas[frame.Sub], frame)
			case core.DeliveryLiveFreshness:
			default:
				t.Fatalf("frame %+v, want a delta or a freshness verdict", sent.Frame)
			}
		default:
			return deltas
		}
	}
}

func (r *HubRig) HeardEvent(t *testing.T, event model.Event) {
	t.Helper()
	since := r.Mark()
	appended := AppendHubEvent(t, r, event)
	r.WaitForEvent(t, since, fmt.Sprintf("the hub applying %s on %s (event %d)", event.Type, core.DerefForTest(event.IssueKey), appended.ID), func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "event" && core.DeliveryHubNoteEventIDForTest(&note) == appended.ID
	})
}
