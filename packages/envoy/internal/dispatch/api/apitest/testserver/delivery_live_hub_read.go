//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func NoteIs(what string) func(core.DeliveryHubNoteForTest) bool {
	return func(note core.DeliveryHubNoteForTest) bool { return core.DeliveryHubNoteWhatForTest(&note) == what }
}

func (r *HubRig) RecomputesSince(mark int) int {
	return r.Count(mark, RecomputeBegin(core.DeliveryCauseChangeForTest))
}
