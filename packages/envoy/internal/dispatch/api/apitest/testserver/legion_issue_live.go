//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func ListenerConnected(note core.DeliveryHubNoteForTest) bool {
	return core.DeliveryHubNoteWhatForTest(&note) == "connected"
}

func (r *HubRig) OwesView(key string) string {
	now := r.Clock.Now()
	core.DeliveryHubMuForTest(r.Hub).Lock()
	defer core.DeliveryHubMuForTest(r.Hub).Unlock()
	if core.DeliveryHubGenerationForTest(r.Hub) == nil {
		return "no generation running"
	}
	view, held := core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(r.Hub))[key]
	if !held {
		return "no view held under its key"
	}
	return viewOwes(view, now, false)
}
