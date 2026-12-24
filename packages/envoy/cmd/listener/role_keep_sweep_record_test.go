package main

import (
	"os"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARestartedListenersSweepStartsFromTheStateTheLastPassRecorded(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	keepEnded(t, harness.client, "sweep-record-ended-1", 0)
	const heldRole = "sweep-record-held"
	held := keepUnended(t, harness.client, heldRole)
	keepEnded(t, harness.client, "sweep-record-ended-2", 0)
	walked := func() int64 {
		t.Helper()
		return counterValue(t, metricsBody(t, harness), sweepWalkedSeries)
	}

	first := newKeptRoleSweep()
	sweepAgain(t, harness.config, first)
	if got := walked(); got != 1 {
		t.Fatalf("%s is %d after the first listener's pass, want 1: with no recorded state the pass reads each lane from its cursor, and only role %s's lane holds a copy past it", sweepWalkedSeries, got, heldRole)
	}
	if first.from != held {
		t.Fatalf("the first listener's sweep holds from %d, want %d, role %s's copy", first.from, held, heldRole)
	}
	restarted := newKeptRoleSweep()
	sweepAgain(t, harness.config, restarted)
	if got := walked(); got != 1 {
		t.Fatalf("%s is %d after a restarted listener's first pass, want still 1: that pass takes role %s's copy from the recorded state and reads only what the stream stored since the first pass read through", sweepWalkedSeries, got, heldRole)
	}
	if restarted.from != held || restarted.through < first.through {
		t.Fatalf("the restarted listener's sweep holds from %d and read through %d, want %d, role %s's copy, and at least %d, where the first listener's pass read through", restarted.from, restarted.through, held, heldRole, first.through)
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

// TestAFirstPassWithNoRecordEndsAStuckCopyAndReadsNoBlockBetweenItAndTheStreamsEnd stores two
// stuck copies, one Dispatch's and one a session's, in the stream's first block, other kept lanes
// before and after 27 MB of filler, closes the filler's blocks, and runs the first pass of a
// listener with no recorded state. A read that walks the kept prefix past the first block fails on
// the first closed block (the control), so the pass ends the stuck copies only when no read it
// makes walks from the stream's start to its end.
func TestAFirstPassWithNoRecordEndsAStuckCopyAndReadsNoBlockBetweenItAndTheStreamsEnd(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads a 0000 file")
	}
	server, url := testnats.Start(t)
	rig := newHourRigOn(t, url)
	client := rig.client()
	const (
		role   = "sweep-no-record-stuck"
		sender = "ses_sweep_no_record_sender"
	)
	stuckNotice := rig.keep(role, outboxCopy(role, "", "Dispatch's copy no drain ended before any pass recorded its state"))
	stuckLetter := rig.keep(role, listenerCopy(role, sender, "a session's copy no drain ended before any pass recorded its state"))
	before := keepEnded(t, client, "sweep-no-record-ended-before", 0)
	filler := make([]byte, 900_000)
	for range 30 {
		if _, err := client.JS().Publish(sweepBlockFiller, filler, natsgo.Context(rig.ctx)); err != nil {
			t.Fatalf("store a filler message: %v", err)
		}
	}
	keepEnded(t, client, "sweep-no-record-ended-after", 0)

	blocks := streamBlocks(t, server)
	if len(blocks) < 4 {
		t.Fatalf("the stream holds %d blocks, want at least 4: the stuck copy's block, two filler blocks and the block a write goes to", len(blocks))
	}
	server.Stop(t)
	closeBlocks(t, blocks[1:len(blocks)-1])
	server.Start(t)
	testwait.Until(t, "the listener's client to reconnect", func() (string, bool) {
		return client.Connection().Status().String(), client.Connected()
	})

	t.Run("control: a read of the kept prefix from past the first block's kept messages walks the closed blocks", func(t *testing.T) {
		if _, err := client.NextStoredMessage(testwait.Context(t), bus.KeptTopicPrefix+">", before+1); err == nil {
			t.Fatalf("the read of %s> from %d answered, want it to fail on a closed block", bus.KeptTopicPrefix, before+1)
		}
	})

	rig.moveClock(roleKeepWindow + time.Minute)
	sweepAgain(t, rig.listeners[0].cfg, rig.listeners[0].sweep)
	rig.waitDeadLetter(stuckLetter)
	rig.waitPassed(role, stuckLetter.sequence)
	if notices := rig.expiryNotices(role); !slices.ContainsFunc(notices, func(n storedNotice) bool { return n.notice.Sequence == stuckNotice.sequence }) {
		t.Fatalf("role %s's expiry notices are %+v, want one for Dispatch's stuck copy at %d", role, notices, stuckNotice.sequence)
	}
	if lines := linesIn(rig.listeners[0].harness.logs.String(), "listener kept role sweep could not read the kept copies", nil); len(lines) != 0 {
		t.Fatalf("the first pass logged %v, want every read it made to answer", lines)
	}
}
