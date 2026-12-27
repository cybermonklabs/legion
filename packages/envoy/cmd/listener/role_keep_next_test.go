package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func keepEndedOnOtherRoles(t *testing.T, client *bus.Client, name string, roles int) {
	t.Helper()
	for i := range roles {
		keepEnded(t, client, fmt.Sprintf("%s-%d", name, i), 0)
	}
}

func searchesOf(reads []nextRead, filter string) []uint64 {
	var starts []uint64
	for _, read := range reads {
		if read.filter == filter {
			starts = append(starts, read.seq)
		}
	}
	return starts
}

func TestAHandoverFindsARolesFarNextCopyWithNoSearchOfItsLane(t *testing.T) {
	t.Parallel()
	const between = 20
	for _, row := range []struct {
		name string
		hand func(t *testing.T, lane *keptLaneUnderClaim, role, holder string) []string
	}{
		{name: "a claim", hand: func(t *testing.T, lane *keptLaneUnderClaim, role, holder string) []string {
			t.Helper()
			keys := lane.keep(t, role, role, 2)
			lane.claim(t, holder, role)
			return keys
		}},
		{name: "a newly kept message", hand: func(t *testing.T, lane *keptLaneUnderClaim, role, holder string) []string {
			t.Helper()
			lane.claim(t, holder, role)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-new")
			if _, err := keepForNextHolder(*lane.deps.delivery, role, item, bus.Keep{}); err != nil {
				t.Fatalf("keep a message for role %s's holder: %v", role, err)
			}
			return []string{roleForwardDedupePrefix + item.DedupeKey}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			client := harness.client
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			role := "kept-far-" + strings.ReplaceAll(row.name, " ", "-")
			holder := "ses_" + strings.ReplaceAll(role, "-", "_")
			keepEndedOnOtherRoles(t, client, role+"-before", 1)
			keepEnded(t, client, role, 0)
			keepEndedOnOtherRoles(t, client, role+"-between", between)
			lane.register(t, holder)
			wire := watchTakeoverWire(t, testnats.URL(t))

			keys := row.hand(t, lane, role, holder)
			var handed []string
			for _, forwarded := range lane.await(t, len(keys)) {
				handed = append(handed, forwarded.key)
			}
			if !slices.Equal(handed, keys) {
				t.Fatalf("the handover forwarded %v, want %v", handed, keys)
			}

			for _, start := range searchesOf(wire.count(client).nexts, bus.KeptRoleSubject(role)) {
				t.Errorf("a search of role %s's lane started at %d, want none: the server holds every publish while a search crosses blocks", role, start)
			}
		})
	}
}

func TestADrainGoesOnFromTheSweepsLastWalk(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		alter      func(walked *keptCopiesWalked)
		fromCursor bool
	}{
		{name: "the stream the sweep walked"},
		{name: "a stream created again", fromCursor: true, alter: func(walked *keptCopiesWalked) { walked.stream = "another-stream" }},
		{name: "a stream restored to before the sweep", fromCursor: true, alter: func(walked *keptCopiesWalked) {
			walked.mark.stored = walked.mark.stored.Add(-time.Hour)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			client := harness.client
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			role := "kept-walked-" + id.New()
			holder := "ses_" + strings.ReplaceAll(role, "-", "_")
			keepEndedOnOtherRoles(t, client, role+"-first", 1)
			cursor := keepEnded(t, client, role, 0)
			keepEndedOnOtherRoles(t, client, role+"-swept", 5)
			sweepAgain(t, *lane.deps.delivery, newKeptRoleSweep())
			guards := lane.deps.delivery.roleKeepDrains
			if walked := guards.walked.Load(); walked == nil || walked.mark.seq <= cursor {
				t.Fatalf("the sweep left the drains the walk %+v, want one past the cursor at %d", walked, cursor)
			}
			if row.alter != nil {
				altered := *guards.walked.Load()
				row.alter(&altered)
				guards.walked.Store(&altered)
			}
			keepEndedOnOtherRoles(t, client, role+"-later", 2)
			keys := lane.keep(t, role, role, 2)
			lane.register(t, holder)
			wire := watchTakeoverWire(t, testnats.URL(t))

			lane.claim(t, holder, role)
			for i, forwarded := range lane.await(t, len(keys)) {
				if forwarded.key != keys[i] {
					t.Fatalf("forward %d of the drain is %s, want %s", i+1, forwarded.key, keys[i])
				}
			}

			walked := searchesOf(wire.count(client).nexts, bus.KeptTopicPrefix+">")
			if len(walked) == 0 {
				t.Fatal("the drain read no kept message, so it walked nowhere")
			}
			if fromCursor := slices.Contains(walked, cursor); fromCursor != row.fromCursor {
				t.Errorf("the drain read the kept messages from %v; it walked from role %s's cursor, %d: %t, want %t", walked, role, cursor, fromCursor, row.fromCursor)
			}
		})
	}
}

func TestAClaimReadsTheCopiesTheSweepSawWaitWithNoWalk(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-seen", "ses_kept_seen"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	client := harness.client
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	keepEndedOnOtherRoles(t, client, role+"-first", 1)
	cursor := keepEnded(t, client, role, 0)
	keepEndedOnOtherRoles(t, client, role+"-between", 5)
	keys := lane.keep(t, role, role, 1)
	keepEndedOnOtherRoles(t, client, role+"-after", 5)
	keys = append(keys, lane.keep(t, role, role+"-second", 1)...)
	sweepAgain(t, *lane.deps.delivery, newKeptRoleSweep())
	seen := []uint64{lane.deps.delivery.roleKeepDrains.walked.Load().mark.seq}
	copies, err := readStoredFrom(testwait.Context(t), client, bus.KeptRoleSubject(role), cursor)
	if err != nil || len(copies) != len(keys) {
		t.Fatalf("role %s's lane holds %d copies past its cursor (%v), want %d", role, len(copies), err, len(keys))
	}
	for _, kept := range copies {
		seen = append(seen, kept.Sequence)
	}
	lane.register(t, holder)
	wire := watchTakeoverWire(t, testnats.URL(t))

	lane.claim(t, holder, role)
	for i, forwarded := range lane.await(t, len(keys)) {
		if forwarded.key != keys[i] {
			t.Fatalf("forward %d of the claim is %s, want %s", i+1, forwarded.key, keys[i])
		}
	}
	for _, start := range searchesOf(wire.count(client).nexts, bus.KeptTopicPrefix+">") {
		if !slices.Contains(seen, start) {
			t.Errorf("the claim read the kept messages from %d, want only the walk's mark and the two copies, at %v: the sweep had seen each waiting copy", start, seen)
		}
	}
}

func TestADrainWhoseCursorWentBackReadsTheCopiesTheLastWalkLeftOut(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-went-back", "ses_kept_went_back"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	client := harness.client
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	keepEndedOnOtherRoles(t, client, role+"-first", 1)
	keys := lane.keep(t, role, role, 1)
	copies, err := readStoredFrom(testwait.Context(t), client, bus.KeptRoleSubject(role), 1)
	if err != nil || len(copies) != 1 {
		t.Fatalf("role %s's lane holds %d copies (%v), want one", role, len(copies), err)
	}
	cursor := writeCursor(t, client, role, bus.KeptRoleCursor{Kept: copies[0].Sequence}, 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, *lane.deps.delivery, sweep)
	keepEndedOnOtherRoles(t, client, role+"-later", 2)
	sweepAgain(t, *lane.deps.delivery, sweep)
	if walked := lane.deps.delivery.roleKeepDrains.walked.Load(); len(walked.lanes[role]) != 0 || walked.mark.seq <= cursor {
		t.Fatalf("the second walk left role %s's copies %v and ended at %d, want none and an end past the cursor at %d", role, walked.lanes[role], walked.mark.seq, cursor)
	}
	writeCursor(t, client, role, bus.KeptRoleCursor{}, cursor)
	lane.register(t, holder)

	lane.claim(t, holder, role)
	if forwarded := lane.await(t, 1); forwarded[0].key != keys[0] {
		t.Fatalf("the claim forwarded %s, want %s: the cursor went back before that copy", forwarded[0].key, keys[0])
	}
}

func TestADrainWhoseWalkFailedGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	const between, crossed = 6, 7
	for _, row := range []struct {
		name string
		lost bool
	}{
		{name: "kept-resumed"},
		{name: "kept-lost-tail", lost: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := bustest.StartUnreadableReads(t, testnats.URL(t))
			harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
			client := harness.client
			role, forwards := row.name+"-role", make(chan string, 8)
			cfg := harness.config
			cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
				forwards <- item.EventID
				return nil
			})
			clk := clocktest.New(time.Now())
			cfg = wireTestRoleForwarder(t, cfg)
			cfg.clock = clk
			claimRoleWith(t, harness, "ses_"+row.name, role, liveRoleActEntry)
			keep := func(item contracts.Envelope) uint64 {
				t.Helper()
				kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
				if err != nil {
					t.Fatalf("keep a copy on role %s's lane: %v", role, err)
				}
				return kept.sequence
			}
			keepEndedOnOtherRoles(t, client, row.name+"-before", 1)
			stopped := keepEnded(t, client, role, 0) + crossed
			snap, err := testnats.SnapshotStream(testwait.Context(t), client.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			keepEndedOnOtherRoles(t, client, row.name+"-between", between)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, row.name+"."+id.New())
			keep(item)
			want := []string{item.EventID}
			reads.Before(func(read bustest.StoredRead) {
				if read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" && read.Seq == stopped {
					reads.Fail(bustest.NextRead, read.Subject, -1)
				}
			})
			ctx, cancel := clk.WithTimeout(testwait.Context(t), 2*roleKeepDrainRetryPause)
			t.Cleanup(cancel)
			ended := startDrain(ctx, cfg, role, time.Now)
			if end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended); !end.paused {
				t.Fatalf("the drain ended (%v) though its walk stopped before the lane's next copy; want it to pause and go on:\n%s", end.err, harness.logs.String())
			}
			reads.Before(nil)
			reads.Heal()
			if row.lost {
				restoreNotificationStream(t, client, snap)
				earlier := listenerTestEnvelope(contracts.RoleTopicPrefix+role, row.name+"-earlier."+id.New())
				at := keep(earlier)
				keepEndedOnOtherRoles(t, client, row.name+"-again", between)
				if again := keep(item); at >= stopped || again < stopped {
					t.Fatalf("the restored stream took the earlier copy at %d and the later at %d, want the failed walk's place, %d, between them", at, again, stopped)
				}
				want = []string{earlier.EventID, item.EventID}
			}
			before := len(reads.Reads())
			clk.Advance(roleKeepDrainRetryPause)
			for i, eventID := range want {
				if forwarded := testwait.Receive(t, "a copy's forward to the role's holder", forwards); forwarded != eventID {
					t.Fatalf("forward %d of the drain is event %s, want %s", i+1, forwarded, eventID)
				}
			}
			if err := testwait.Receive(t, "the drain's end", ended); err != nil {
				t.Fatalf("the drain ended with %v once the leader read the kept messages again", err)
			}
			for _, read := range reads.Reads()[before:] {
				if !row.lost && read.Kind == bustest.NextRead && read.Seq < stopped-1 {
					t.Errorf("the pass after the failed one read %s from %d, want nothing before the message at %d, the last that the failed walk crossed", read.Subject, read.Seq, stopped-1)
				}
			}
		})
	}
}

func TestAnEndWriteWhoseAnswerIsLostIsFoundWithNoSearchFromTheOldCursor(t *testing.T) {
	t.Parallel()
	const role, between = "kept-end-lost", 5
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, hold.URL()))
	client := harness.client
	keepEndedOnOtherRoles(t, client, role+"-before", 1)
	cursor := keepEnded(t, client, role, 0)
	keepEndedOnOtherRoles(t, client, role+"-between", between)
	kept := keepUnended(t, client, role)
	keepEndedOnOtherRoles(t, client, role+"-after", between)
	lane := &roleKeepLaneCursor{cfg: harness.config, role: role, subject: bus.KeptRoleCursorSubject(role), seq: cursor}
	ctx := testwait.Context(t)
	held := hold.Hold(lane.subject)
	ended := make(chan error, 1)
	go func() { ended <- lane.end(bus.WithLockHeld(ctx), kept) }()
	testwait.Receive(t, "the end write's answer, which the hold keeps back", held.Withheld())
	cutMainConnection(t, hold, client)
	err := testwait.Receive(t, "the end write to return at the loss of its connection", ended)
	var unsettled *unsettledConfirm
	if !errors.As(err, &unsettled) {
		t.Fatalf("the end write whose answer was lost with its connection returned %v, want it unsettled", err)
	}
	hold.Restore()
	if !bus.Reconnected(ctx, err) {
		t.Fatal("the client did not reconnect once the hold let it")
	}
	landed, err := client.ReadKeptRoleCursor(ctx, role)
	if err != nil || landed.Cursor.Kept != kept {
		t.Fatalf("role %s's cursor is %+v (%v), want the end write at %d stored", role, landed, err, kept)
	}
	wire := watchTakeoverWire(t, testnats.URL(t))

	found, err := unsettled.stored(ctx, harness.config)
	if err != nil || !found {
		t.Fatalf("the end write stored at %d reads as stored %t (%v), want found", landed.Sequence, found, err)
	}
	for _, read := range wire.count(client).nexts {
		if read.seq <= kept {
			t.Errorf("the read of the lost end write started %s at %d, want nothing before the copy it ended, at %d", read.filter, read.seq, kept)
		}
	}
}
