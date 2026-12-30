//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func NoteIs(what string) func(api.DeliveryHubNoteForTest) bool {
	return func(note api.DeliveryHubNoteForTest) bool { return api.DeliveryHubNoteWhatForTest(&note) == what }
}

func (r *HubRig) RecomputesSince(mark int) int {
	return r.Count(mark, RecomputeBegin(api.DeliveryCauseChangeForTest))
}
