package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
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
		restored   bool
		fromCursor bool
	}{
		{name: "the stream the sweep walked"},
		{name: "a stream restored to before the sweep", restored: true, fromCursor: true},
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
			walked := guards.walked.Load()
			if walked == nil || walked.end.Sequence <= cursor {
				t.Fatalf("the sweep left the drains the walk %+v, want one past the cursor at %d", walked, cursor)
			}
			if row.restored {
				altered := *walked
				altered.end.Stored = altered.end.Stored.Add(-time.Hour)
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

			starts := searchesOf(wire.count(client).nexts, bus.KeptTopicPrefix+">")
			if len(starts) == 0 {
				t.Fatal("the drain read no kept message, so it walked nowhere")
			}
			if fromCursor := slices.Contains(starts, cursor); fromCursor != row.fromCursor {
				t.Errorf("the drain read the kept messages from %v; it walked from role %s's cursor, %d: %t, want %t", starts, role, cursor, fromCursor, row.fromCursor)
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
	seen := []uint64{lane.deps.delivery.roleKeepDrains.walked.Load().end.Sequence}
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
	release, ended := lane.deps.delivery.roleKeepDrains.hold(testwait.Context(t), role)
	if !ended {
		t.Fatal("the claim's drain did not let go of the role")
	}
	release()
	reads := wire.count(client)
	for _, read := range reads.nexts {
		if bus.SubjectContains(bus.KeptTopicPrefix+">", read.filter) {
			t.Errorf("the claim searched %s from %d, want no search: the sweep had seen each waiting copy", read.filter, read.seq)
		}
	}
	slices.Sort(seen)
	slices.Sort(reads.sequences)
	if read, want := slices.Compact(reads.sequences), slices.Compact(seen); !slices.Equal(read, want) {
		t.Errorf("the claim read the messages at %v, want the walk's end and the two copies, at %v", read, want)
	}
	if reads.leaders != len(keys) {
		t.Errorf("the claim asked %d times who leads the stream for %d copies, want once for each and never at the lane's end", reads.leaders, len(keys))
	}
}

func TestACopyTheSweepsLeaderCouldNotReadIsHandedOverUnderTheNext(t *testing.T) {
	t.Parallel()
	const (
		whole, damaged = 0, 2
		during         = "kept-damaged-during-a-claim"
		beforePass     = "kept-damaged-before-a-pass"
		afterPass      = "kept-damaged-after-a-pass"
	)
	cluster := testnats.StartCluster(t, 3)
	reads := bustest.StartUnreadableReads(t, cluster.URLs()[whole])
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, heldClient(t, bus.WithReplicas(3))...)
	if err != nil {
		t.Fatalf("connect the listener to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarnessAt(t, client, clocktest.New(time.Now()).Now, []store.OpenOption{store.WithReplicas(3)}, session.WithSessionReplicas(3))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })

	ctx := testwait.Context(t)
	var last uint64
	keep := func(role string) bus.StoredMessage {
		t.Helper()
		last = keepUnended(t, client, role)
		stored, err := client.NextStoredMessage(ctx, bus.KeptRoleSubject(role), last)
		if err != nil {
			t.Fatalf("read back role %s's copy at %d: %v", role, last, err)
		}
		return stored
	}
	copies := map[string][]bus.StoredMessage{}
	copies[afterPass] = append(copies[afterPass], keep(afterPass))
	copies[beforePass] = append(copies[beforePass], keep(beforePass))
	copies[during] = append(copies[during], keep(during), keep(during), keep(during))
	copies[beforePass] = append(copies[beforePass], keep(beforePass))
	copies[afterPass] = append(copies[afterPass], keep(afterPass))
	skipped := [][]byte{copies[afterPass][0].Data, copies[beforePass][0].Data, copies[during][1].Data}
	cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
	leadAfterFlip := func() {
		t.Helper()
		cluster.Servers[damaged].FlipStored(t, bus.Stream, skipped...)
		cluster.AwaitReady(t)
		cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
		cluster.MoveStreamLeader(t, bus.Stream, damaged)
	}
	requireHandedOver := func(role string) {
		t.Helper()
		holder := "ses_" + strings.ReplaceAll(role, "-", "_")
		lane.register(t, holder)
		lane.claim(t, holder, role)
		for i, kept := range copies[role] {
			var item contracts.Envelope
			if err := json.Unmarshal(kept.Data, &item); err != nil {
				t.Fatalf("decode the copy at %d: %v", kept.Sequence, err)
			}
			if got, want := lane.await(t, 1)[0].key, roleForwardDedupePrefix+item.DedupeKey; got != want {
				t.Fatalf("forward %d of the claim of role %s is %s, want %s, the copy at %d", i+1, role, got, want, kept.Sequence)
			}
		}
	}

	leadAfterFlip()
	sweep := newKeptRoleSweep()
	for range 2 {
		sweepAgain(t, *lane.deps.delivery, sweep)
	}
	walk := lane.deps.delivery.roleKeepDrains.walked.Load()
	if walk == nil || len(walk.lanes[during][0]) != 2 || len(walk.lanes[beforePass][0]) != 1 || len(walk.lanes[afterPass][0]) != 1 || sweep.from != copies[during][0].Sequence {
		t.Fatalf("under the leader with the damaged copies two passes left the walk %+v and the start at %d, want one copy fewer on each lane and the start past two of them, at %d", walk, sweep.from, copies[during][0].Sequence)
	}

	var moved sync.Once
	reads.Before(func(read bustest.StoredRead) {
		if read.Seq == copies[during][2].Sequence {
			moved.Do(func() { cluster.MoveStreamLeader(t, bus.Stream, whole) })
		}
	})
	requireHandedOver(during)
	reads.Before(nil)
	leadAfterFlip()
	requireHandedOver(beforePass)
	sweepAgain(t, *lane.deps.delivery, sweep)
	requireHandedOver(afterPass)
}

func startFormerLeader(t *testing.T, newest *atomic.Uint64) string {
	t.Helper()
	return testnats.StartPublishRewriteRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream, func(request []byte) ([]byte, error) {
		var read struct {
			Last string `json:"last_by_subj"`
		}
		if err := json.Unmarshal(request, &read); err != nil {
			return nil, err
		}
		if seq := newest.Load(); seq != 0 && read.Last == bus.KeptTopicPrefix+">" {
			return fmt.Appendf(nil, `{"seq":%d}`, seq), nil
		}
		return request, nil
	}).URL()
}

func TestASweepAnsweredByAFormerLeaderHidesNoCopy(t *testing.T) {
	t.Parallel()
	t.Run("below the walk's start", func(t *testing.T) {
		t.Parallel()
		const role, holder = "kept-former-leader", "ses_kept_former_leader"
		var newest atomic.Uint64
		harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, startFormerLeader(t, &newest)))
		lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
		keepEndedOnOtherRoles(t, harness.client, role+"-before", 1)
		keys := lane.keep(t, role, role, 1)
		sweep := newKeptRoleSweep()
		sweepAgain(t, *lane.deps.delivery, sweep)
		waiting := sweep.from
		if waiting <= 1 {
			t.Fatalf("the sweep's next walk starts at %d, want it held at the waiting copy, behind another role's", waiting)
		}
		keys = append(keys, lane.keep(t, role, role+"-later", 1)...)
		newest.Store(waiting - 1)
		sweepAgain(t, *lane.deps.delivery, sweep)
		newest.Store(0)
		lane.register(t, holder)

		lane.claim(t, holder, role)
		for i, forwarded := range lane.await(t, len(keys)) {
			if forwarded.key != keys[i] {
				t.Fatalf("forward %d of the claim is %s, want %s: the sweep hid the copy at %d", i+1, forwarded.key, keys[i], waiting)
			}
		}
	})
	t.Run("between the start and its mark", func(t *testing.T) {
		t.Parallel()
		const role, holder = "kept-former-leader-mark", "ses_kept_former_leader_mark"
		marked := sweepToALaterMark(t, role)
		marked.newest.Store(marked.waiting)
		sweepAgain(t, *marked.lane.deps.delivery, marked.sweep)
		marked.newest.Store(0)
		restoreNotificationStream(t, marked.direct, marked.before)

		requireBothKeptCopiesForwarded(t, marked.lane, marked.direct, role, holder, marked.waiting-1)
	})
	t.Run("between the start and its mark, under a live holder", func(t *testing.T) {
		t.Parallel()
		const role, holder = "kept-former-leader-holder", "ses_kept_former_leader_holder"
		marked := sweepToALaterMark(t, role)
		marked.lane.register(t, holder)
		if _, _, err := marked.lane.harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
		marked.newest.Store(marked.waiting)

		sweepAgain(t, *marked.lane.deps.delivery, marked.sweep)

		if handed := marked.lane.keys(); !slices.Equal(handed, marked.keys[1:]) {
			t.Fatalf("the pass handed the holder %v, want the waiting copy, %v", handed, marked.keys[1:])
		}
	})
}

type markedSweep struct {
	lane    *keptLaneUnderClaim
	direct  *bus.Client
	newest  *atomic.Uint64
	sweep   *keptRoleSweep
	keys    []string
	waiting uint64
	before  testnats.StreamSnapshot
}

func sweepToALaterMark(t *testing.T, role string) markedSweep {
	t.Helper()
	marked := markedSweep{newest: new(atomic.Uint64), sweep: newKeptRoleSweep(), direct: setupPublishTestClient(t)}
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, startFormerLeader(t, marked.newest)))
	marked.lane = newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	marked.keys = marked.lane.keep(t, role, role, 2)
	marked.waiting = streamLastSeq(t, marked.direct)
	var err error
	if marked.before, err = testnats.SnapshotStream(testwait.Context(t), marked.direct.Conn, bus.Stream); err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	cursor := writeCursor(t, marked.direct, role, bus.KeptRoleCursor{Kept: marked.waiting - 1}, 0)
	sweepAgain(t, *marked.lane.deps.delivery, marked.sweep)
	if marked.sweep.from != marked.waiting || marked.sweep.mark.Sequence != cursor {
		t.Fatalf("the first sweep left its next walk's start at %d, resting on %d; want the waiting copy, %d, resting on the cursor at %d", marked.sweep.from, marked.sweep.mark.Sequence, marked.waiting, cursor)
	}
	return marked
}

func requireBothKeptCopiesForwarded(t *testing.T, lane *keptLaneUnderClaim, client *bus.Client, role, holder string, first uint64) {
	t.Helper()
	copies, err := readStored(testwait.Context(t), client, bus.KeptRoleSubject(role))
	if err != nil || len(copies) != 2 || copies[0].Sequence != first {
		t.Fatalf("role %s's lane holds %d copies (%v), want two, the first at %d", role, len(copies), err, first)
	}
	lane.register(t, holder)
	lane.claim(t, holder, role)
	for i, forwarded := range lane.await(t, len(copies)) {
		var item contracts.Envelope
		if err := json.Unmarshal(copies[i].Data, &item); err != nil {
			t.Fatalf("decode the copy at %d: %v", copies[i].Sequence, err)
		}
		if want := roleForwardDedupePrefix + item.DedupeKey; forwarded.key != want {
			t.Fatalf("forward %d of the claim is %s, want %s, the copy at %d", i+1, forwarded.key, want, copies[i].Sequence)
		}
	}
}

func TestASweepWhoseStreamLosesItsTailUnderItHidesNoCopy(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-swept-tail", "ses_kept_swept_tail"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	direct := setupPublishTestClient(t)
	keepEndedOnOtherRoles(t, direct, role+"-before", 1)
	before := streamLastSeq(t, direct)
	snap, err := testnats.SnapshotStream(testwait.Context(t), direct.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	for _, other := range []string{"-lost-0", "-lost-1"} {
		writeCursor(t, direct, role+other, bus.KeptRoleCursor{}, 0)
	}
	keepUnended(t, direct, role)
	var lost sync.Once
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.NextRead || read.Seq != before+2 {
			return
		}
		lost.Do(func() {
			restoreNotificationStream(t, direct, snap)
			keepUnended(t, direct, role)
			writeCursor(t, direct, role+"-again", bus.KeptRoleCursor{}, 0)
			keepUnended(t, direct, role)
		})
	})
	sweep := newKeptRoleSweep()

	sweepAgain(t, *lane.deps.delivery, sweep)

	if sweep.from > before+1 {
		t.Errorf("the sweep's next walk starts at %d, past the waiting copy at %d, which it did not read", sweep.from, before+1)
	}
	requireBothKeptCopiesForwarded(t, lane, direct, role, holder, before+1)
}

func TestASweepWhoseStreamLosesItsTailAtItsStartHidesNoCopy(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-marked-tail", "ses_kept_marked_tail"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	direct := setupPublishTestClient(t)
	keepEndedOnOtherRoles(t, direct, role+"-before", 1)
	before := streamLastSeq(t, direct)
	snap, err := testnats.SnapshotStream(testwait.Context(t), direct.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	writeCursor(t, direct, role+"-lost", bus.KeptRoleCursor{}, 0)
	waiting := keepUnended(t, direct, role)
	sweep := newKeptRoleSweep()
	sweepAgain(t, *lane.deps.delivery, sweep)
	if sweep.from != waiting || sweep.mark.Sequence != waiting {
		t.Fatalf("the first sweep left its next walk's start at %d, resting on %d; want both at the waiting copy, %d", sweep.from, sweep.mark.Sequence, waiting)
	}
	var begun atomic.Int32
	reads.Before(func(read bustest.StoredRead) {
		newest := read.Kind == bustest.LastRead && read.Subject == bus.KeptTopicPrefix+">"
		mark := read.Kind == bustest.SequenceRead && read.Seq == waiting
		if (newest || mark) && begun.Add(1) == 2 {
			restoreNotificationStream(t, direct, snap)
			keepUnended(t, direct, role)
			keepUnended(t, direct, role)
		}
	})

	sweepAgain(t, *lane.deps.delivery, sweep)

	if begun.Load() < 2 {
		t.Fatal("the second sweep did not read both the newest message and its mark, so the stream lost nothing between them")
	}
	if sweep.from > before+1 {
		t.Errorf("the sweep's next walk starts at %d, past the waiting copy at %d, which it did not read", sweep.from, before+1)
	}
	requireBothKeptCopiesForwarded(t, lane, direct, role, holder, before+1)
}

func TestASweepWhoseStreamLosesItsTailAfterItsWalkHidesNoCopy(t *testing.T) {
	t.Parallel()
	const role, other, holder = "kept-walked-tail", "kept-walked-tail-other", "ses_kept_walked_tail"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	direct := setupPublishTestClient(t)
	keepEndedOnOtherRoles(t, direct, role+"-before", 1)
	before := streamLastSeq(t, direct)
	snap, err := testnats.SnapshotStream(testwait.Context(t), direct.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	fill := func(name string) {
		for i := range 2 {
			writeCursor(t, direct, fmt.Sprintf("%s-%s-%d", role, name, i), bus.KeptRoleCursor{}, 0)
		}
	}
	fill("lost")
	walked := keepUnended(t, direct, other)
	var once sync.Once
	var lost atomic.Bool
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.LastRead || read.Subject != bus.KeptRoleSubject(other) {
			return
		}
		once.Do(func() {
			restoreNotificationStream(t, direct, snap)
			keepUnended(t, direct, role)
			fill("again")
			finished := keepUnended(t, direct, other)
			keepUnended(t, direct, role)
			writeCursor(t, direct, other, bus.KeptRoleCursor{Kept: finished}, 0)
			lost.Store(finished > walked)
		})
	})
	sweep := newKeptRoleSweep()

	sweepAgain(t, *lane.deps.delivery, sweep)

	if !lost.Load() {
		t.Fatalf("the stream did not lose the copy at %d and hold a finished one of role %s past it before the sweep read that role's lane", walked, other)
	}
	if sweep.from > before+1 {
		t.Errorf("the sweep's next walk starts at %d, past the waiting copy at %d, which it did not read", sweep.from, before+1)
	}
	sweepAgain(t, *lane.deps.delivery, sweep)
	requireBothKeptCopiesForwarded(t, lane, direct, role, holder, before+1)
}

func TestASweepWhoseStreamLosesACursorItReadHidesNoCopy(t *testing.T) {
	t.Parallel()
	const role, other, holder = "kept-read-cursor", "kept-read-cursor-other", "ses_kept_read_cursor"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	direct := setupPublishTestClient(t)
	waiting := keepUnended(t, direct, role)
	end := keepUnended(t, direct, other)
	snap, err := testnats.SnapshotStream(testwait.Context(t), direct.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	var finish, lose sync.Once
	var finished, later atomic.Uint64
	reads.Before(func(read bustest.StoredRead) {
		switch {
		case read.Kind != bustest.LastRead:
		case read.Subject == bus.KeptRoleSubject(role):
			finish.Do(func() { finished.Store(writeCursor(t, direct, role, bus.KeptRoleCursor{Kept: waiting}, 0)) })
		case read.Subject == bus.KeptRoleSubject(other):
			lose.Do(func() {
				restoreNotificationStream(t, direct, snap)
				writeCursor(t, direct, role+"-again", bus.KeptRoleCursor{}, 0)
				later.Store(writeCursor(t, direct, other, bus.KeptRoleCursor{Kept: end}, 0))
			})
		}
	})
	sweep := newKeptRoleSweep()

	sweepAgain(t, *lane.deps.delivery, sweep)

	if finished.Load() != end+1 || later.Load() != end+2 {
		t.Fatalf("role %s's cursor was stored at %d and role %s's at %d, want them at %d and %d, past the walk's end: the stream loses the first between the two lane-head reads", role, finished.Load(), other, later.Load(), end+1, end+2)
	}
	if sweep.from > waiting {
		t.Errorf("the sweep's next walk starts at %d, past the copy at %d, whose cursor the stream lost", sweep.from, waiting)
	}
	keepUnended(t, direct, role)
	sweepAgain(t, *lane.deps.delivery, sweep)
	requireBothKeptCopiesForwarded(t, lane, direct, role, holder, waiting)
}

func TestAClaimWhoseCursorTheStreamLostTakesEachCopyTheLaneHolds(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-cursor-lost", "ses_kept_cursor_lost"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	client := harness.client
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	ended := keepUnended(t, client, role)
	keepUnended(t, client, role)
	snap, err := testnats.SnapshotStream(testwait.Context(t), client.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	writeCursor(t, client, role, bus.KeptRoleCursor{Kept: ended}, 0)
	sweep := newKeptRoleSweep()
	sweepAgain(t, *lane.deps.delivery, sweep)
	sweepAgain(t, *lane.deps.delivery, sweep)
	if walked := lane.deps.delivery.roleKeepDrains.walked.Load().lanes[role][0]; len(walked) != 1 {
		t.Fatalf("the second sweep read %d copies of role %s, want the one its cursor has not ended", len(walked), role)
	}

	restoreNotificationStream(t, client, snap)

	requireBothKeptCopiesForwarded(t, lane, client, role, holder, ended)
}

func TestASearchOfARestoredStreamGoesOnPastItsFirstSlice(t *testing.T) {
	t.Parallel()
	reads, harness := unreadableHarness(t)
	direct := setupPublishTestClient(t)
	ctx := testwait.Context(t)
	lane := keptLane{role: "kept-restored-slices"}
	keepEndedOnOtherRoles(t, direct, lane.role+"-before", 1)
	snap, err := testnats.SnapshotStream(ctx, direct.Conn, bus.Stream)
	if err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	keepEndedOnOtherRoles(t, direct, lane.role+"-lost", 5)
	end, leader, err := harness.client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	walk, err := walkKeptCopies(ctx, harness.client, 0, end)
	if err != nil {
		t.Fatalf("walk the kept messages up to %d: %v", end.Sequence, err)
	}
	walk.leader = leader
	harness.config.roleKeepDrains.walked.Store(&walk)
	restoreNotificationStream(t, direct, snap)
	keepEndedOnOtherRoles(t, direct, lane.role+"-again", 2)
	waiting := keepUnendedOn(t, direct, lane)
	keepUnendedOn(t, direct, lane)
	slice, cut := context.WithCancel(ctx)
	defer cut()
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Seq == waiting {
			cut()
		}
	})

	_, searched, err := nextKeptCopyOn(slice, harness.config, lane, 0, bus.KeptSearch{})
	if !errors.Is(err, context.Canceled) || searched.Through != waiting-1 {
		t.Fatalf("the search cut at %d got through %d (%v), want context.Canceled past %d", waiting, searched.Through, err, waiting-1)
	}
	reads.Before(nil)
	before := len(reads.Reads())
	stored, _, err := nextKeptCopyOn(ctx, harness.config, lane, 0, searched)

	if err != nil || stored.Sequence != waiting {
		t.Fatalf("the next slice found the copy at %d (%v), want the one at %d", stored.Sequence, err, waiting)
	}
	for _, read := range reads.Reads()[before:] {
		if read.Kind == bustest.NextRead && read.Seq < waiting {
			t.Errorf("the next slice read %s from %d, want nothing before %d: the walk's end at %d left with the restore, so it proves less than the first slice did", read.Subject, read.Seq, waiting, end.Sequence)
		}
	}
}

func TestAClaimWhoseLeaderDoesNotSayThatItLeadsHandsOverItsCopyInItsKeep(t *testing.T) {
	t.Parallel()
	const role, holder, keepFor = "kept-silent-leader", "ses_kept_silent_leader", time.Minute
	infos := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	reads := bustest.StartUnreadableReads(t, infos.URL())
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL(), bus.WithClock(clock.Real()), bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld)))
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	waiting := keepUnendedOn(t, harness.client, keptLane{role: role, keepFor: keepFor})
	sweepAgain(t, *lane.deps.delivery, newKeptRoleSweep())
	lane.register(t, holder)
	var silent sync.Once
	reads.Before(func(read bustest.StoredRead) {
		if read.Seq == waiting {
			silent.Do(func() { infos.Arm(1 << 10) })
		}
	})

	lane.claim(t, holder, role)
	_, handed := testwait.Within(lane.forwards, keepFor)

	asked := infos.Sent()
	infos.Arm(0)
	if !handed {
		t.Errorf("no copy was handed over within its keep time of %s while no server said who leads the stream", keepFor)
	}
	if asked == 0 {
		t.Error("the claim asked nothing of the silent leader, so this test shows nothing")
	}
}

func TestADrainWhoseWalkFailedGoesOnFromWhereItStopped(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-resumed", "ses_kept_resumed"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL()))
	client := harness.client
	forwards := make(chan string, 8)
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, item contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- item.EventID
		return nil
	})
	clk := clocktest.New(time.Now())
	cfg = wireTestRoleForwarder(t, cfg)
	cfg.clock = clk
	claimRoleWith(t, harness, holder, role, liveRoleActEntry)
	keepEndedOnOtherRoles(t, client, role+"-before", 1)
	stopped := keepEnded(t, client, role, 0) + 7
	keepEndedOnOtherRoles(t, client, role+"-between", 6)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"."+id.New())
	if _, err := keepRoleMessage(cfg, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep a copy on role %s's lane: %v", role, err)
	}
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
	before := len(reads.Reads())
	clk.Advance(roleKeepDrainRetryPause)
	if forwarded := testwait.Receive(t, "the copy's forward to the role's holder", forwards); forwarded != item.EventID {
		t.Fatalf("the drain forwarded event %s, want %s", forwarded, item.EventID)
	}
	if err := testwait.Receive(t, "the drain's end", ended); err != nil {
		t.Fatalf("the drain ended with %v once the leader read the kept messages again", err)
	}
	for _, read := range reads.Reads()[before:] {
		if read.Kind == bustest.NextRead && read.Seq < stopped {
			t.Errorf("the pass after the failed one read %s from %d, want nothing before %d, where the failed walk stopped", read.Subject, read.Seq, stopped)
		}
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

type pausedWalk struct {
	*bus.Client
	searches       int
	paused, resume chan struct{}
}

func (w *pausedWalk) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	if w.searches++; w.searches == 2 {
		w.paused <- struct{}{}
		<-w.resume
	}
	return w.Client.NextStoredMessage(ctx, subject, seq)
}

func TestAClaimWaitsBehindOneSearchOfASweepNotBehindItsWalk(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET."+bus.Stream)
	client := setupPublishTestClientOn(t, relay.URL(), append(listenerStreamOptions(listenerSettings(t, nil, nil)), bus.WithClock(clocktest.New(time.Now())))...)
	harness := newListenerDeliveryHarnessOn(t, client)
	lane := keptLane{role: "kept-in-turn"}
	keepEndedOnOtherRoles(t, client, lane.role+"-before", 3)
	first := keepUnendedOn(t, client, lane)
	keepUnendedOn(t, client, lane)
	ctx := testwait.Context(t)
	end, _, err := client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	claim := func(ctx context.Context) (uint64, error) {
		stored, _, err := nextKeptCopyOn(ctx, harness.config, lane, 0, bus.KeptSearch{})
		return stored.Sequence, err
	}
	sweep := &pausedWalk{Client: client, paused: make(chan struct{}, 1), resume: make(chan struct{})}
	held := make(chan struct{})
	answer, resume := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(sweep.resume) })
	defer answer()
	defer resume()
	type ended struct {
		walk keptCopyWalk
		err  error
	}
	walked := make(chan ended, 1)
	relay.HoldNext(held)
	go func() {
		walk, err := walkKeptCopies(ctx, sweep, 0, end)
		walked <- ended{walk, err}
	}()
	testwait.Until(t, "the walk's first search to reach the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})

	waits, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if found, err := claim(waits); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("with the walk's search unanswered the claim found the copy at %d (%v), want it to wait until its context ended", found, err)
	}

	answer()
	testwait.Receive(t, "the walk to come to its second search", sweep.paused)
	if found, err := claim(ctx); err != nil || found != first {
		t.Errorf("between two searches of the walk the claim found the copy at %d (%v), want its first, at %d", found, err, first)
	}

	resume()
	if got := testwait.Receive(t, "the walk to end", walked); got.err != nil || got.walk.copies != 5 {
		t.Errorf("the walk read %d copies (%v), want all five", got.walk.copies, got.err)
	}
}

type searchingDrain struct {
	ended  <-chan error
	resume func()
}

func startDrainHeldInItsSearch(t *testing.T, cfg listenerDeliveryHandlerConfig, role string) searchingDrain {
	t.Helper()
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	cfg.client = setupPublishTestClientOn(t, reads.URL(), bus.WithClock(clocktest.New(time.Now())))
	searching, held := make(chan struct{}, 1), make(chan struct{})
	resume := sync.OnceFunc(func() { close(held) })
	t.Cleanup(resume)
	hold := sync.OnceFunc(func() {
		searching <- struct{}{}
		<-held
	})
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptTopicPrefix+">" {
			hold()
		}
	})
	ended := startDrain(testwait.Context(t), cfg, role, time.Now)
	testwait.Receive(t, "the drain's first search", searching)
	return searchingDrain{ended: ended, resume: resume}
}

func TestAClaimDuringADrainsSearchReadsNoStretchOfItAgain(t *testing.T) {
	t.Parallel()
	const role, holder = "kept-claimed-in-search", "ses_kept_claimed_in_search"
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	client := harness.client
	lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	keepEndedOnOtherRoles(t, client, role+"-before", 4)
	keys := lane.keep(t, role, role, 2)
	lane.register(t, holder)
	first, err := client.NextStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role), 1)
	if err != nil {
		t.Fatalf("read role %s's first copy: %v", role, err)
	}
	drain := startDrainHeldInItsSearch(t, *lane.deps.delivery, role)
	wire := watchTakeoverWire(t, testnats.URL(t))

	lane.claim(t, holder, role)
	drain.resume()
	if err := testwait.Receive(t, "the drain that found no holder to end", drain.ended); err != nil {
		t.Fatalf("the drain that found no holder ended with %v", err)
	}
	var handed []string
	for _, forwarded := range lane.await(t, len(keys)) {
		handed = append(handed, forwarded.key)
	}
	if !slices.Equal(handed, keys) {
		t.Fatalf("the claim forwarded %v, want %v", handed, keys)
	}

	starts := searchesOf(wire.count(client).nexts, bus.KeptTopicPrefix+">")
	for i, start := range starts {
		if start < first.Sequence && slices.Contains(starts[:i], start) {
			t.Errorf("the drain and the claim behind it searched from %v, want no start before the first copy, at %d, twice", starts, first.Sequence)
			break
		}
	}
}

func TestASweepWalksBehindTheSearchOfAClaimAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held bool
	}{{"a drain that found a live holder", true}, {"a drain that found no holder", false}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, holder = "kept-before-the-sweep", "ses_kept_before_the_sweep"
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			keepEndedOnOtherRoles(t, harness.client, role+"-before", 2)
			lane.keep(t, role, role, 2)
			if row.held {
				claimRoleWith(t, harness, holder, role, liveRoleActEntry)
			}
			drain := startDrainHeldInItsSearch(t, *lane.deps.delivery, role)
			sweeping := *lane.deps.delivery
			if first := sweeping.roleKeepDrains.claims.underWay() != nil; first != row.held {
				t.Fatalf("the search of %s goes before the sweep's = %t, want %t", row.name, first, row.held)
			}
			clk := clocktest.New(time.Now())
			sweeping.clock = clk
			swept := make(chan struct{})
			go func() {
				defer close(swept)
				sweepKeptRoleLanes(testwait.Context(t), sweeping, newKeptRoleSweep())
			}()

			if row.held {
				clk.AwaitArmedAt(t, "the walk's wait for the claim's search", clk.Now().Add(bus.KeptRoleClaimWindow))
				if walk := sweeping.roleKeepDrains.walked.Load(); walk != nil {
					t.Errorf("the sweep walked %d copies during a claim's search, want it to wait", walk.copies)
				}
				drain.resume()
			}
			testwait.Receive(t, "the sweep to end", swept)
			if walk := sweeping.roleKeepDrains.walked.Load(); walk == nil || walk.copies != 4 {
				t.Errorf("the sweep's walk is %+v, want one of all four copies", walk)
			}
			drain.resume()
			if err := testwait.Receive(t, "the drain to end", drain.ended); err != nil {
				t.Errorf("the drain ended with %v", err)
			}
		})
	}
}

func TestClaimsWithoutEndHoldAWalkBackForOneClaimWindowInAll(t *testing.T) {
	t.Parallel()
	const parts = 5
	client := setupPublishTestClient(t)
	keepEndedOnOtherRoles(t, client, "kept-behind-claims", 3)
	ctx := testwait.Context(t)
	end, _, err := client.NewestKeptPosition(ctx)
	if err != nil {
		t.Fatalf("read the newest kept message: %v", err)
	}
	var claims claimSearches
	clk := clocktest.New(time.Now())
	began := clk.Now()
	found := claims.begin()
	walked := make(chan int, 1)
	go func() {
		walk, err := walkKeptCopies(ctx, &walkBehindClaims{keptSearcher: client, claims: &claims, clk: clk, left: bus.KeptRoleClaimWindow}, 0, end)
		if err != nil {
			t.Errorf("the walk ended with %v", err)
		}
		walked <- walk.copies
	}()
	for range parts {
		clk.AwaitArmedAt(t, "the walk's wait for the claims' searches", began.Add(bus.KeptRoleClaimWindow))
		select {
		case copies := <-walked:
			t.Fatalf("the walk read %d copies %s after it began, want it to wait for the claims for %s", copies, clk.Now().Sub(began), bus.KeptRoleClaimWindow)
		default:
		}
		next := claims.begin()
		found()
		found = next
		clk.Advance(bus.KeptRoleClaimWindow / parts)
	}
	if copies := testwait.Receive(t, "the walk to end while a claim still searches", walked); copies != 3 {
		t.Errorf("the walk read %d copies, want all three", copies)
	}
}
