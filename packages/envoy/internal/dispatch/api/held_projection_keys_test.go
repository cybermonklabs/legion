package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldRankKey is the allocation lock of the priorities' order (prioritystore.RankAllocationKey),
// which the priority rows of held_projection_waits_test.go hold in another session.
func heldRankKey() store.AdvisoryKey {
	return prioritystore.RankAllocationKey()
}
