//go:build testhooks

package testserver

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (c *FakeLiveConn) DeltasQueued(t *testing.T) map[string][]api.DeliveryLiveDelta {
	t.Helper()
	deltas := map[string][]api.DeliveryLiveDelta{}
	for {
		select {
		case sent := <-c.Frames:
			switch frame := sent.Frame.(type) {
			case api.DeliveryLiveDelta:
				deltas[frame.Sub] = append(deltas[frame.Sub], frame)
			case api.DeliveryLiveFreshness:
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
	r.WaitForEvent(t, since, fmt.Sprintf("the hub applying %s on %s (event %d)", event.Type, api.DerefForTest(event.IssueKey), appended.ID), func(note api.DeliveryHubNoteForTest) bool {
		return api.DeliveryHubNoteWhatForTest(&note) == "event" && api.DeliveryHubNoteEventIDForTest(&note) == appended.ID
	})
}
