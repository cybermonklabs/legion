package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestARestartedListenersSweepStartsWhereTheLastPassHeldItsWalk(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	keepEnded(t, harness.client, "sweep-record-ended-1", 0)
	const heldRole = "sweep-record-held"
	item := listenerCopy(heldRole, "", "a copy whose lane's cursor no read can decode")
	ack, err := harness.client.PublishStoredAck(ctx, bus.KeptRoleSubject(heldRole), item, bus.KeptMsgID(item.DedupeKey, heldRole))
	if err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", heldRole, err)
	}
	unreadableLaneHead(t, harness.client, heldRole)
	keepEnded(t, harness.client, "sweep-record-ended-2", 0)
	walked := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
	}

	sweepAgain(t, harness.config, newKeptRoleSweep())
	if got := walked(); got != 3 {
		t.Fatalf("%s is %d after the first listener's pass, want the three copies", sweepWalkedSeries, got)
	}
	restarted := newKeptRoleSweep()
	sweepAgain(t, harness.config, restarted)
	if got := walked(); got != 5 {
		t.Fatalf("%s is %d after a restarted listener's first pass, want 5: that pass walks from the held copy at %d, the two copies at and past it, not the ended copy before it", sweepWalkedSeries, got, ack.Sequence)
	}
	if restarted.from != ack.Sequence {
		t.Fatalf("the restarted listener's next walk starts at %d, want %d, the copy that still holds it", restarted.from, ack.Sequence)
	}
}

func TestACopyLeftUnendedForLongerThanAFirstWalkWindowStillGetsItsExpiryNotice(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	const role = "sweep-stuck-copy"
	stuck := rig.keep(role, outboxCopy(role, "", "a copy no pass ended before the listener started"))
	time.Sleep(1500 * time.Millisecond)
	later := rig.keep(role, outboxCopy(role, "", "a copy kept after it"))
	rig.moveClock(roleKeepWindow + time.Minute)

	sweepAgain(t, rig.listeners[0].cfg, newKeptRoleSweep())
	rig.waitPassed(role, later.sequence)
	notices := rig.expiryNotices(role)
	if !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuck.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v once its cursor passed %d, want one for the copy at %d that its keep left unended: a new listener's walk passed it", role, notices, later.sequence, stuck.sequence)
	}
	if !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == later.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for the copy at %d", role, notices, later.sequence)
	}
}
