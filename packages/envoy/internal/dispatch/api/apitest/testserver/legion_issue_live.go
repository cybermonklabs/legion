//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func ListenerConnected(note api.DeliveryHubNoteForTest) bool {
	return api.DeliveryHubNoteWhatForTest(&note) == "connected"
}

func (r *HubRig) OwesView(key string) string {
	now := r.Clock.Now()
	api.DeliveryHubMuForTest(r.Hub).Lock()
	defer api.DeliveryHubMuForTest(r.Hub).Unlock()
	if api.DeliveryHubGenerationForTest(r.Hub) == nil {
		return "no generation running"
	}
	view, held := api.HubGenerationViewsForTest(api.DeliveryHubGenerationForTest(r.Hub))[key]
	if !held {
		return "no view held under its key"
	}
	return viewOwes(view, now, false)
}
