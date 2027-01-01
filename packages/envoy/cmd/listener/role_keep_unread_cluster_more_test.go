package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// damageOne keeps three messages for role and changes one byte of the second one on the disk of one server, which
// then leads. before runs while every server still has them whole.
func (h *spoiledHub) damageOne(t *testing.T, role string, before func()) {
	t.Helper()
	h.keep(t, role, "before")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-spoiled")
	item.PayloadSummary = "the one with a changed byte 5c81e7"
	h.keepItem(t, role, "spoiled", item)
	h.keep(t, role, "behind")
	before()
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, streamLastSeq(t, h.direct))
	h.cluster.Servers[hubSpoiled].FlipStored(t, bus.Stream, []byte(item.PayloadSummary))
	h.cluster.AwaitReady(t)
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, role, "spoiled", false)
	h.requireLeaderReads(t, role, "behind", true)
}

func TestOnThreeServersEachListenerTellsOfADamagedMessageOnceAndOnceMoreAfterItsRestart(t *testing.T) {
	t.Parallel()
	const damaged = "hub-damaged"
	h := startHub(t)
	h.damageOne(t, damaged, func() {})
	h.listenTwice(t)
	h.hold(t, damaged)

	h.sweepAll(t)
	h.requireLines(t, "after one pass of both", keptMissingLine, damaged, 0)
	for range 3 {
		h.sweepAll(t)
	}
	h.requireHanded(t, "past the damaged message", damaged, "before", "behind")
	h.requireLines(t, "after four passes of both", keptMissingLine, damaged, 2)
	for i, l := range h.listeners {
		if told := linesIn(l.lane.harness.logs.String(), keptMissingLine, map[string]any{"role": damaged, "level": "ERROR"}); len(told) != 1 {
			t.Errorf("listener %d told of it %d times, want once", i, len(told))
		}
	}
	h.requireCount(t, "after four passes of both", 2)

	h.listeners[0].lane.harness.client.Close()
	h.stopped, h.listeners = h.listeners[:1:1], h.listeners[1:]
	h.listen(t, h.cluster.URLs()[hubWhole])
	for range 4 {
		h.sweepAll(t)
	}
	h.requireLines(t, "after a restart of one of them", keptMissingLine, damaged, 3)
	h.requireCount(t, "after a restart of one of them", 3)
	h.requireHanded(t, "after a restart of one of them", damaged, "before", "behind")
}

func TestOnThreeServersAMessageThatThisListenerHandedOverBeforeItsDamageIsNotMissed(t *testing.T) {
	t.Parallel()
	const damaged = "hub-damaged"
	h := startHub(t)
	h.damageOne(t, damaged, func() {
		h.listen(t, h.cluster.URLs()[hubWhole])
		h.hold(t, damaged)
		h.sweepAll(t)
		h.requireHanded(t, "before the damage", damaged, "before", "spoiled", "behind")
	})

	h.keep(t, damaged, "late")
	for range 4 {
		h.sweepAll(t)
	}
	h.requireHanded(t, "after the damage", damaged, "before", "spoiled", "behind", "late")
	h.requireLines(t, "after the damage", keptMissingLine, damaged, 0)
	h.requireCount(t, "after the damage", 0)
}

func TestOnThreeServersASecondBlockHoldsUpNoRoleWithNothingInIt(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.listenTwice(t)
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside")
	h.rollTo(t, "3.blk")
	h.keep(t, hubNone, "between")
	h.rollTo(t, "4.blk")
	h.keep(t, hubSecond, "inside")
	h.rollTo(t, "5.blk")
	h.keep(t, hubNone, "behind")
	h.hold(t, hubNone)
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, streamLastSeq(t, h.direct))
	h.cluster.Servers[hubSpoiled].Stop(t)
	for _, block := range []string{"2.blk", "4.blk"} {
		path := filepath.Join(h.msgs, block)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	h.cluster.Servers[hubSpoiled].Start(t)
	h.cluster.AwaitReady(t)
	for _, stream := range []string{bus.Stream, "KV_" + bus.InterestBucket, "KV_" + bus.RoleClaimBucket, "KV_" + bus.SessionBucket} {
		h.cluster.AwaitAgreedStreamLeader(t, stream)
	}
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubFirst, "inside", false)
	h.requireLeaderReads(t, hubSecond, "inside", false)
	h.requireLeaderReads(t, hubNone, "between", true)

	for range 3 {
		h.sweepAll(t)
	}
	h.requireHanded(t, "with two blocks that cannot be read", hubNone, "between", "behind")
	h.requireNoGap(t, "with two blocks that cannot be read", hubNone)
	h.requireLines(t, "with two blocks that cannot be read", keptGapLine, hubNone, 0)
	for _, role := range []string{hubFirst, hubSecond} {
		h.requireGapOver(t, "with two blocks that cannot be read", role, "inside")
		h.requireLines(t, "with two blocks that cannot be read", keptGapLine, role, 1)
	}
	h.requireCount(t, "with two blocks that cannot be read", 2)

	h.lead(t, hubWhole)
	h.hold(t, hubFirst, hubSecond)
	h.sweepAll(t)
	h.sweepAll(t)
	for _, role := range []string{hubFirst, hubSecond} {
		h.requireHanded(t, "once the leader can read both", role, "inside")
		h.requireNoGap(t, "once the leader can read both", role)
	}
}
