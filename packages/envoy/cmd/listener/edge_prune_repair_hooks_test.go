//go:build testhooks

package main

import (
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The removal lands, and the server answers the write of the consumer's filter after it with a
// refusal. The row no longer lists the topic, so no later pass would find it to remove: the pass keeps
// the repair pending until a filter write lands, and the next pass writes it.
func TestAnEdgePruneKeepsItsRepairPendingUntilAFilterWriteLands(t *testing.T) {
	t.Parallel()
	const target, kept, removed = "ses_prune_filter_refused", "notifications.github.acme.pub.>", "notifications.github.acme.two.>"
	var rig *edgeRig
	var refused atomic.Bool
	rig = startEdgePruneOfRemoved(t, target, kept, removed, func(*rowReads) error {
		rig.deps.consumers.consumers.SetUpdateFault(func(string) error {
			if refused.CompareAndSwap(false, true) {
				return bus.ErrConsumerNotGranted
			}
			return nil
		})
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetUpdateFault(nil) })
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	if filter := filterOf(t, rig.relayRig, target); !refused.Load() || !filtersTopic(filter, removed) {
		t.Fatalf("UNKNOWN: the first pass refused a filter write %t and left %s's consumer filtering %v, so no refused filter write is under test", refused.Load(), target, filter)
	}
	pruneEdgeInterests(testwait.Context(t), rig.deps, "test-machine")
	requireEdgeRemovalRepaired(t, rig, target, kept, removed)
}
