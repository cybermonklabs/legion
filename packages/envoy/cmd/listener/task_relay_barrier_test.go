package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/legiontasks"
)

// The task relay drops a read barrier (bus.BarrierKey), the delete marker a kvwatch read that may
// write stores in the bucket it reads (bus.KeyValue.WriteBarrier): the relay's own reads write none
// (taskRelay.newWatcher), but a barrier is no claim's record, whichever process stored it. One
// stored as the bucket is made, before any task, and one stored while the relay follows the bucket
// are each followed by a task; once the relay holds both tasks it has applied both barriers, and it
// holds no record of the barrier's key (taskCache.Apply), which it would relay to a session
// holding a role of that name. Every wait ends on its fact, bounded by the test binary's deadline
// alone (testwait).
func TestTheTaskRelayDropsTheReadBarrier(t *testing.T) {
	t.Parallel()
	first, second := "legion-infra-infra-8444-6-implementer", "legion-infra-infra-8444-7-implementer"
	rig := newTaskRig(t)
	js, kv := createTaskBucket(t, rig.url)
	relay := rig.tasks
	publishReadBarrierMarker(t, js, legiontasks.Bucket)
	before := putTask(t, kv, first, 1)
	testwait.Until(t, "the relay to follow the bucket holding the task stored after the first barrier", func() (bool, bool) {
		record, _, held := heldTask(relay, first)
		watcher := relayWatcher(relay)
		ok := watcher != nil && watcher.Following() && held && record.revision == before
		return ok, ok
	})

	publishReadBarrierMarker(t, js, legiontasks.Bucket)
	after := putTask(t, kv, second, 1)
	testwait.Until(t, "the relay to hold the task stored after the second barrier", func() (bool, bool) {
		record, _, held := heldTask(relay, second)
		ok := held && record.revision == after
		return ok, ok
	})
	if record, _, held := heldTask(relay, bus.BarrierKey); held {
		t.Fatalf("the relay holds a record of the read barrier's key %s: op %q at revision %d", bus.BarrierKey, record.op, record.revision)
	}
}
