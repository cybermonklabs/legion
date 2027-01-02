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

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolenotice"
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
			snap, err := testnats.SnapshotStream(testwait.Context(t), client.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			keepEndedOnOtherRoles(t, client, role+"-swept", 5)
			sweepAgain(t, *lane.deps.delivery, newKeptRoleSweep())
			if index := lane.deps.delivery.keptIndex.view(keptLane{role: role}); !index.ready || index.through <= cursor {
				t.Fatalf("the sweep left the drains the index %+v, want one read through past the cursor at %d", index, cursor)
			}
			// #15225 changed the walk's end alone; #13421's drain falls back to the pass's record, so the stream is restored for real.
			if row.restored {
				restoreNotificationStream(t, client, snap)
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
	seen := []uint64{lane.deps.delivery.keptIndex.view(keptLane{role: role}).through}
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
		t.Errorf("the claim read the messages at %v, want only the end the sweep read through and the two copies, at %v", read, want)
	}
	// #13421's drain asks who leads at each read of the sweep's index (nextKeptCopy), the read that finds the lane's end too.
	if reads.leaders != len(keys)+1 {
		t.Errorf("the claim asked %d times who leads the stream for %d copies, want once for each copy and once at the lane's end", reads.leaders, len(keys))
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
	walk := endedKeptWalk(t, *lane.deps.delivery)
	if len(walk.lanes[during][0]) != 2 || len(walk.lanes[beforePass][0]) != 1 || len(walk.lanes[afterPass][0]) != 1 || sweep.from != copies[during][0].Sequence {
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

// TestACopyALeaderCannotReadIsPassedOverAndTheCopiesBehindItGoOut keeps a copy on one lane, then two
// copies on a role's lane of a three-member stream, then a copy on another lane, and lets two passes
// under one leader name the role's copies. The first message stays readable, so the stream's first
// sequence lies below the role's copies throughout. In the first row the role's first copy is then
// damaged on another member's disk and that member made the leader. A read of the first copy at its
// sequence finds nothing, and the leader's state shows that the stream still holds it
// (KeptMessageAt): the server cannot read it. As main's drain passes over a message its walk cannot
// load (#19899), the drains under that leader, with a pass under it between them, must pass over the
// first copy and forward the second, with no notice. The second row keeps another copy and lets a
// third pass read through it, then damages, with the first copy, the message that pass read through
// and the message the sweep's record rests on, and keeps a copy past them. The third row damages,
// with the first copy, the sweep's record itself, and keeps a copy past it. In these two rows the
// walk of the former leader lists the copy that the new leader cannot read, so the first drain under
// the new leader can end with bus.ErrUnreadableSubject, as main's drain does (nextKeptCopyOn), and
// the lane is then drained again, as main's handover drains it again (retryUnreadLanes). The
// drains under the new leader may wait for a walk or read the index of the former leader, so the
// second copy goes out once, under the new leader or once the first leader leads again, after the
// first copy or alone, with no notice. In the control row the role's first copy is deleted from the
// stream under the leader whose reads named it, while its keep time lasts. The leader's list of
// removed messages shows that it left: a drain gives it up in one notice from the lane's start to the
// copy, with reason missing, and forwards the second.
func TestACopyALeaderCannotReadIsPassedOverAndTheCopiesBehindItGoOut(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                               string
		removed, endDamaged, recordDamaged bool
	}{
		{name: "the leader that leads cannot read the copy"},
		{name: "the leader that leads cannot read the copy or the ends the index and the record rest on", endDamaged: true},
		{name: "the leader that leads cannot read the copy or the sweep's record", recordDamaged: true},
		{name: "control: the copy left the stream", removed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const whole, damaged = 0, 2
			cluster := testnats.StartCluster(t, 3)
			client, err := bus.ConnectOwningStream([]string{cluster.URLs()[whole]}, heldClient(t, bus.WithReplicas(3))...)
			if err != nil {
				t.Fatalf("connect the listener to the cluster: %v", err)
			}
			t.Cleanup(client.Close)
			harness := newListenerDeliveryHarnessAt(t, client, clocktest.New(time.Now()).Now, []store.OpenOption{store.WithReplicas(3)}, session.WithSessionReplicas(3))
			rig := newKeptDrainRigOn(t, "unread-named", harness)
			ctx := testwait.Context(t)
			cluster.MoveStreamLeader(t, bus.Stream, whole)
			rig.keep(t, rig.role+"-earlier", "a copy before the lane")
			first, firstSeq := rig.keep(t, rig.role, "the copy one leader cannot read")
			second, secondSeq := rig.keep(t, rig.role, "the copy after it")
			_, last := rig.keep(t, rig.role+"-later", "a copy past the lane")
			cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
			sweep := newKeptRoleSweep()
			for range 2 {
				sweepAgain(t, rig.cfg, sweep)
			}
			var named []uint64
			for _, walked := range rig.cfg.keptIndex.view(keptLane{role: rig.role}).named {
				named = append(named, walked.seq)
			}
			slices.Sort(named)
			if early := rig.forwardsSoFar(); !slices.Equal(named, []uint64{firstSeq, secondSeq}) || len(early) != 0 {
				t.Fatalf("UNKNOWN: two passes left the index naming %v and forwarded %v, want the copies at %d and %d named and nothing forwarded before a holder claims the role", named, early, firstSeq, secondSeq)
			}
			firstAt, err := client.StoredMessageAtInTurn(ctx, firstSeq)
			if err != nil {
				t.Fatalf("read the copy at %d: %v", firstSeq, err)
			}
			notices := func() []string {
				t.Helper()
				return givenUpRanges(givenUpNoticesOf(t, client, rig.role))
			}
			if row.removed {
				if err := client.JS().DeleteMsg(bus.Stream, firstSeq); err != nil {
					t.Fatalf("delete the copy at %d: %v", firstSeq, err)
				}
				if _, start, _, err := client.StreamPosition(ctx); err != nil || start >= firstSeq {
					t.Fatalf("UNKNOWN: after the delete the stream's first sequence is %d (%v), want below the copy at %d, so that only the copy's own read can show that it left", start, err, firstSeq)
				}
			} else {
				damage, unread, newest := [][]byte{firstAt.Data}, []uint64{firstSeq}, last
				switch {
				case row.endDamaged:
					_, kept := rig.keep(t, rig.role+"-after", "a copy past the passes' first end")
					cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, kept)
					sweepAgain(t, rig.cfg, sweep)
					end := sweep.mark.Sequence
					start, found, err := client.ReadKeptSweepStart(ctx)
					recordSeq, seqErr := client.LastStoredSequence(ctx, bus.KeptSweepSubject)
					if err != nil || !found || seqErr != nil || end <= secondSeq || start.Through <= secondSeq || recordSeq == end || recordSeq == start.Through {
						t.Fatalf("UNKNOWN: a third pass read through %d and the record at %d (%v) rests on %d (found %v, %v); want both ends past the role's copies at %d and %d, and neither of them the record itself", end, recordSeq, seqErr, start.Through, found, err, firstSeq, secondSeq)
					}
					ends := []uint64{end}
					if start.Through != end {
						ends = append(ends, start.Through)
					}
					for _, seq := range ends {
						at, err := client.StoredMessageAtInTurn(ctx, seq)
						if err != nil {
							t.Fatalf("read the end at %d: %v", seq, err)
						}
						damage, unread = append(damage, at.Data), append(unread, seq)
					}
				case row.recordDamaged:
					recordSeq, err := client.LastStoredSequence(ctx, bus.KeptSweepSubject)
					if err != nil || recordSeq <= secondSeq {
						t.Fatalf("UNKNOWN: the sweep's record is at %d (%v), want past the role's copies at %d and %d", recordSeq, err, firstSeq, secondSeq)
					}
					at, err := client.StoredMessageAtInTurn(ctx, recordSeq)
					if err != nil {
						t.Fatalf("read the sweep's record at %d: %v", recordSeq, err)
					}
					damage, unread = append(damage, at.Data), append(unread, recordSeq)
				}
				if row.endDamaged || row.recordDamaged {
					_, newest = rig.keep(t, rig.role+"-past", "a copy past every damaged message")
					cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, newest)
				}
				cluster.Servers[damaged].FlipStored(t, bus.Stream, damage...)
				cluster.AwaitReady(t)
				cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, newest)
				cluster.MoveStreamLeader(t, bus.Stream, damaged)
				for _, seq := range unread {
					if _, err := client.StoredMessageAtInTurn(ctx, seq); !errors.Is(err, natsgo.ErrMsgNotFound) {
						t.Fatalf("UNKNOWN: under the leader with the damaged disk a read at %d answered %v, want no message: the damage did not take", seq, err)
					}
				}
				if _, _, err := client.ReadKeptSweepStart(ctx); row.recordDamaged != (err != nil) {
					t.Fatalf("UNKNOWN: under the leader with the damaged disk the sweep's record reads with error %v, want an error exactly where the row damages the record", err)
				}
			}
			claimRoleWith(t, rig.harness, rig.holder, rig.role, liveRoleActEntry)

			if row.removed {
				result := rig.walk(t)
				want := fmt.Sprintf("1-%d %s", firstSeq, bus.KeptGivenUpMissing)
				if given := notices(); !slices.Equal(given, []string{want}) {
					t.Fatalf("with the copy deleted and its keep time not over the drain stored the given-up notices %v, want %s: the leader's list of removed messages shows that the copy left (log:\n%s)", given, want, rig.harness.logs.String())
				}
				if forwarded := rig.forwardsSoFar(); !slices.Equal(forwarded, []string{second.EventID}) {
					t.Fatalf("with the copy deleted the drains forwarded %v (the walk %d of them), want %s once", forwarded, result.forwarded, second.EventID)
				}
				return
			}
			if row.endDamaged || row.recordDamaged {
				lane := keptLane{role: rig.role}
				head, err := readKeptLaneHead(ctx, rig.harness.client, lane)
				if err != nil {
					t.Fatalf("read role %s's lane head: %v", rig.role, err)
				}
				if _, err := walkKeptRole(ctx, rig.cfg, lane, rig.holder, liveRoleActEntry, head, time.Now, reportsInline); err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
					t.Fatalf("the first drain under the leader that cannot read the copy at %d failed with %v, want no error or bus.ErrUnreadableSubject, as main's drain answers (log:\n%s)", firstSeq, err, rig.harness.logs.String())
				}
			}
			rig.walk(t)
			sweepAgain(t, rig.cfg, sweep)
			rig.walk(t)
			forwarded := rig.forwardsSoFar()
			if !row.endDamaged && !row.recordDamaged && !slices.Equal(forwarded, []string{second.EventID}) {
				t.Fatalf("under the leader that cannot read the copy at %d the drains forwarded %v, want %s alone: the drain passes over the copy, as main's does (log:\n%s)", firstSeq, forwarded, second.EventID, rig.harness.logs.String())
			}
			cluster.MoveStreamLeader(t, bus.Stream, whole)
			rig.walk(t)
			if forwarded = append(forwarded, rig.forwardsSoFar()...); !slices.Equal(forwarded, []string{second.EventID}) && !slices.Equal(forwarded, []string{first.EventID, second.EventID}) {
				t.Fatalf("once the leader that reads the copy leads again the drains forwarded %v, want %s once, alone or after %s", forwarded, second.EventID, first.EventID)
			}
			if given := notices(); len(given) != 0 {
				t.Fatalf("the drains stored the given-up notices %v, want none", given)
			}
		})
	}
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
	t.Run("between the start and the end it read through", func(t *testing.T) {
		t.Parallel()
		const role, holder = "kept-former-leader-mark", "ses_kept_former_leader_mark"
		swept := sweepThroughALaterCursor(t, role)
		swept.newest.Store(swept.waiting)
		sweepAgain(t, *swept.lane.deps.delivery, swept.sweep)
		swept.newest.Store(0)
		restoreNotificationStream(t, swept.direct, swept.before)

		requireBothKeptCopiesForwarded(t, swept.lane, swept.direct, role, holder, swept.waiting-1)
	})
	t.Run("between the start and the end it read through, under a live holder", func(t *testing.T) {
		t.Parallel()
		const role, holder = "kept-former-leader-holder", "ses_kept_former_leader_holder"
		swept := sweepThroughALaterCursor(t, role)
		swept.lane.register(t, holder)
		if _, _, err := swept.lane.harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
			t.Fatalf("claim %s for %s: %v", role, holder, err)
		}
		swept.newest.Store(swept.waiting)

		sweepAgain(t, *swept.lane.deps.delivery, swept.sweep)

		if handed := swept.lane.keys(); !slices.Equal(handed, swept.keys[1:]) {
			t.Fatalf("the pass handed the holder %v, want the waiting copy, %v", handed, swept.keys[1:])
		}
	})
}

type throughSweep struct {
	lane    *keptLaneUnderClaim
	direct  *bus.Client
	newest  *atomic.Uint64
	sweep   *keptRoleSweep
	keys    []string
	waiting uint64
	before  testnats.StreamSnapshot
}

func sweepThroughALaterCursor(t *testing.T, role string) throughSweep {
	t.Helper()
	swept := throughSweep{newest: new(atomic.Uint64), sweep: newKeptRoleSweep(), direct: setupPublishTestClient(t)}
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, startFormerLeader(t, swept.newest)))
	swept.lane = newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
	swept.keys = swept.lane.keep(t, role, role, 2)
	swept.waiting = streamLastSeq(t, swept.direct)
	var err error
	if swept.before, err = testnats.SnapshotStream(testwait.Context(t), swept.direct.Conn, bus.Stream); err != nil {
		t.Fatalf("take a snapshot of the stream: %v", err)
	}
	cursor := writeCursor(t, swept.direct, role, bus.KeptRoleCursor{Kept: swept.waiting - 1}, 0)
	sweepAgain(t, *swept.lane.deps.delivery, swept.sweep)
	if swept.sweep.from != swept.waiting || swept.sweep.mark.Sequence != cursor {
		t.Fatalf("the first sweep left its next walk's start at %d, having read through %d; want the waiting copy, %d, read through the cursor at %d", swept.sweep.from, swept.sweep.mark.Sequence, swept.waiting, cursor)
	}
	return swept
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
	sweep := newKeptRoleSweep()
	// #13421's first pass walks the kept messages from the stream's start, as #15225's first pass did.
	sweepAgain(t, *lane.deps.delivery, sweep)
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
		t.Fatalf("the first sweep left its next walk's start at %d, having read through %d; want both at the waiting copy, %d", sweep.from, sweep.mark.Sequence, waiting)
	}
	var begun atomic.Int32
	reads.Before(func(read bustest.StoredRead) {
		newest := read.Kind == bustest.LastRead && read.Subject == bus.KeptTopicPrefix+">"
		readBack := read.Kind == bustest.SequenceRead && read.Seq == waiting
		if (newest || readBack) && begun.Add(1) == 2 {
			restoreNotificationStream(t, direct, snap)
			keepUnended(t, direct, role)
			keepUnended(t, direct, role)
		}
	})

	sweepAgain(t, *lane.deps.delivery, sweep)

	if begun.Load() < 2 {
		t.Fatal("the second sweep did not read both the newest message and the one its last pass read through, so the stream lost nothing between them")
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
	sweep := newKeptRoleSweep()
	// #13421's first pass walks the kept messages from the stream's start, as #15225's first pass did.
	sweepAgain(t, *lane.deps.delivery, sweep)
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
	if walked := lane.deps.delivery.keptIndex.view(keptLane{role: role}).named; len(walked) != 1 {
		t.Fatalf("the second sweep left the index %d copies of role %s, want the one its cursor has not ended", len(walked), role)
	}

	restoreNotificationStream(t, client, snap)

	requireBothKeptCopiesForwarded(t, lane, client, role, holder, ended)
}

func TestARecoveredStreamHidesNoCopyBehindAWalkOfTheOneBefore(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(walks *keptWalks, walk *keptCopyWalk)
	}{
		{name: "a walk that ended", end: func(walks *keptWalks, walk *keptCopyWalk) { walks.finish(walk) }},
		{name: "a walk that failed", end: func(walks *keptWalks, walk *keptCopyWalk) { walks.fail(walk, false) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
			client, cfg, ctx := harness.client, harness.config, testwait.Context(t)
			lane := keptLane{role: "kept-recovered"}
			back := keepUnendedOn(t, client, lane)
			keepEndedOnOtherRoles(t, client, lane.role+"-after", 2)
			snap, err := testnats.SnapshotStream(ctx, client.Conn, bus.Stream)
			if err != nil {
				t.Fatalf("take a snapshot of the stream: %v", err)
			}
			if err := client.JS().DeleteMsg(bus.Stream, back); err != nil {
				t.Fatalf("delete the copy at %d: %v", back, err)
			}
			walk := beginKeptWalk(t, cfg)
			if err := walkKeptCopies(ctx, cfg, walk, 0); err != nil {
				t.Fatalf("walk the kept messages up to %d: %v", walk.end.Sequence, err)
			}
			row.end(&cfg.roleKeepDrains.walks, walk)
			restoreNotificationStream(t, client, snap)
			info, err := client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatalf("read the restored stream: %v", err)
			}
			info.Config.Metadata[bus.StreamIDMetadataKey] = id.New()
			if _, err := client.JS().UpdateStream(&info.Config); err != nil {
				t.Fatalf("give the restored stream its new identity: %v", err)
			}
			keepUnendedOn(t, client, lane)

			stored, _, err := nextKeptCopyOn(ctx, cfg, lane, 0, bus.KeptSearch{})

			if err != nil || stored.Sequence != back {
				t.Errorf("the claim's next copy is the one at %d (%v), want the one at %d, which the recovery brought back", stored.Sequence, err, back)
			}
		})
	}
}

func TestAWalkedCopyThatIsGoneStopsNoSearchWhereTheNewestKeptMessageCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		named func(t *testing.T, harness listenerDeliveryHarness, lane keptLane, gone bus.KeptPosition, leader bus.StreamLeader)
		read  func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane) (uint64, error)
	}{
		{
			name: "the sweep's index names the copy",
			named: func(t *testing.T, harness listenerDeliveryHarness, lane keptLane, gone bus.KeptPosition, leader bus.StreamLeader) {
				stream, err := harness.client.StreamID(testwait.Context(t))
				if err != nil {
					t.Fatalf("read the stream's identity: %v", err)
				}
				harness.config.keptIndex.publish(keptIndexWalk{
					lanes: map[string]map[time.Duration][]keptIndexCopy{lane.role: {lane.keepFor: {{seq: gone.Sequence, stored: gone.Stored}}}},
				}, 1, gone.Sequence, gone.Stored, stream, leader)
			},
			read: func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane) (uint64, error) {
				next, _, err := nextKeptCopy(ctx, cfg, lane, 0, bus.KeptSearch{})
				return next.stored.Sequence, err
			},
		},
		{
			name: "a walk found the copy",
			named: func(t *testing.T, harness listenerDeliveryHarness, lane keptLane, gone bus.KeptPosition, leader bus.StreamLeader) {
				walks := &harness.config.roleKeepDrains.walks
				walk := walks.begin(newKeptRoleSweep(), gone, leader)
				walks.found(walk, bus.StoredMessage{Subject: lane.subject(), Sequence: gone.Sequence, Time: gone.Stored})
				walks.finish(walk)
			},
			read: func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane) (uint64, error) {
				stored, _, err := nextKeptCopyOn(ctx, cfg, lane, 0, bus.KeptSearch{})
				return stored.Sequence, err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads, harness := unreadableHarness(t)
			direct := setupPublishTestClient(t)
			ctx := testwait.Context(t)
			lane := keptLane{role: "kept-stale-walk"}
			waiting := keepUnendedOn(t, direct, lane)
			end, leader, err := harness.client.NewestKeptPosition(ctx)
			if err != nil {
				t.Fatalf("read the newest kept message: %v", err)
			}
			gone := bus.KeptPosition{Sequence: end.Sequence + 1000, Stored: end.Stored}
			row.named(t, harness, lane, gone, leader)
			reads.Fail(bustest.LastRead, lane.subject(), -1)

			found, err := row.read(ctx, harness.config, lane)

			if err != nil || found != waiting {
				t.Fatalf("the search found the copy at %d (%v), want the one at %d", found, err, waiting)
			}
			if sent := reads.Reads(); !slices.ContainsFunc(sent, func(read bustest.StoredRead) bool { return read.Unread }) {
				t.Fatalf("no read of %+v was refused; the test proves nothing", sent)
			}
		})
	}
}

func TestASearchOfARestoredStreamGoesOnPastItsFirstSlice(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, rests string
		rest        func(t *testing.T, harness listenerDeliveryHarness) bus.KeptPosition
		read        func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, searched bus.KeptSearch) (uint64, bus.KeptSearch, error)
	}{
		{
			name: "the sweep's index rests on a message that left", rests: "index",
			rest: func(t *testing.T, harness listenerDeliveryHarness) bus.KeptPosition {
				ctx := testwait.Context(t)
				end, leader, err := harness.client.NewestKeptPosition(ctx)
				if err != nil {
					t.Fatalf("read the newest kept message: %v", err)
				}
				stream, err := harness.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the stream's identity: %v", err)
				}
				walk, _, err := walkKeptStretch(ctx, harness.config, &keptCopyWalk{from: 1, until: end.Sequence, end: end, leader: leader}, 1, 1)
				if err != nil {
					t.Fatalf("walk the kept messages up to %d: %v", end.Sequence, err)
				}
				harness.config.keptIndex.publish(walk, 1, end.Sequence, end.Stored, stream, leader)
				return end
			},
			read: func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, searched bus.KeptSearch) (uint64, bus.KeptSearch, error) {
				next, searched, err := nextKeptCopy(ctx, cfg, lane, 0, searched)
				return next.stored.Sequence, searched, err
			},
		},
		{
			name: "a walk rests on a message that left", rests: "walk",
			rest: func(t *testing.T, harness listenerDeliveryHarness) bus.KeptPosition {
				return finishKeptWalk(t, harness.config).end
			},
			read: func(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, searched bus.KeptSearch) (uint64, bus.KeptSearch, error) {
				stored, searched, err := nextKeptCopyOn(ctx, cfg, lane, 0, searched)
				return stored.Sequence, searched, err
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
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
			end := row.rest(t, harness)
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

			_, searched, err := row.read(slice, harness.config, lane, bus.KeptSearch{})
			if !errors.Is(err, context.Canceled) || searched.Through != waiting-1 {
				t.Fatalf("the search cut at %d got through %d (%v), want context.Canceled past %d", waiting, searched.Through, err, waiting-1)
			}
			reads.Before(nil)
			before := len(reads.Reads())
			found, _, err := row.read(ctx, harness.config, lane, searched)

			if err != nil || found != waiting {
				t.Fatalf("the next slice found the copy at %d (%v), want the one at %d", found, err, waiting)
			}
			for _, read := range reads.Reads()[before:] {
				if read.Kind == bustest.NextRead && read.Seq < waiting {
					t.Errorf("the next slice read %s from %d, want nothing before %d: the %s's end at %d left with the restore, so it proves less than the first slice did", read.Subject, read.Seq, waiting, row.rests, end.Sequence)
				}
			}
		})
	}
}

func TestAClaimWhoseLeaderDoesNotSayThatItLeadsHandsOverItsCopyInItsKeep(t *testing.T) {
	t.Parallel()
	const role, holder, keepFor = "kept-silent-leader", "ses_kept_silent_leader", time.Minute
	for _, row := range []struct {
		name  string
		reach uint64
	}{
		{name: "near its cursor", reach: keptSearchReach},
		{name: "far past its cursor", reach: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			infos, reads, harness := slowLeaderHarness(t)
			lane := newKeptLaneUnderClaim(t, harness, func(int, string, contracts.Envelope) error { return nil })
			lane.deps.delivery.keptSearchMax = row.reach
			keepEndedOnOtherRoles(t, harness.client, role+"-before", 3)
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
		})
	}
}

func slowLeaderHarness(t *testing.T, options ...bus.ConnectOption) (*testnats.UnansweredRelay, *bustest.UnreadableReads, listenerDeliveryHarness) {
	t.Helper()
	infos := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	reads := bustest.StartUnreadableReads(t, infos.URL())
	options = append([]bus.ConnectOption{bus.WithClock(clock.Real()), bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld)}, options...)
	harness, _ := heldSessionHarness(t, setupPublishTestClientOn(t, reads.URL(), options...))
	return infos, reads, harness
}

func TestTheSweepWakesTheRoleOfAFarCopyInTheRoundInWhichTheLeaderChanges(t *testing.T) {
	t.Parallel()
	const role, sender = "kept-woken-by-position", "ses_kept_woken_sender"
	const ofTheHandover, ofTheScan = 1, 2
	const nextOne = `{"name":"cluster","leader":"the next one"}`
	letter := string(rolenotice.DeliveryMode)
	for _, row := range []struct {
		name       string
		look, back int32
		cluster    string
		refused    [2]bool
		cursor     func(copies [2]uint64) bus.KeptRoleCursor
		wakes      int
	}{
		{name: "before the handover looks at the copy", look: ofTheHandover, cluster: nextOne, wakes: 1},
		{name: "before the scan for wakes looks at the copy", look: ofTheScan, cluster: nextOne, wakes: 1},
		{name: "before the scan for wakes, and no server leads yet", look: ofTheScan, cluster: `{"name":"cluster"}`, wakes: 1},
		{name: "with one copy left that is claimed for a dead letter", look: ofTheHandover, cluster: nextOne,
			cursor: func(copies [2]uint64) bus.KeptRoleCursor {
				return bus.KeptRoleCursor{Kept: copies[0], Claiming: copies[1], DeadLetter: letter}
			}},
		{name: "with one copy left that is claimed for a forward", look: ofTheHandover, cluster: nextOne, wakes: 1,
			cursor: func(copies [2]uint64) bus.KeptRoleCursor {
				return bus.KeptRoleCursor{Kept: copies[0], Claiming: copies[1]}
			}},
		{name: "with a copy that waits behind one claimed for a dead letter", look: ofTheHandover, cluster: nextOne, wakes: 1,
			cursor: func(copies [2]uint64) bus.KeptRoleCursor {
				return bus.KeptRoleCursor{Claiming: copies[0], DeadLetter: letter}
			}},
		{name: "with no copy that the source check takes", look: ofTheHandover, cluster: nextOne, refused: [2]bool{true, true}},
		{name: "with a copy that waits behind one that the source check refuses", look: ofTheHandover, cluster: nextOne, refused: [2]bool{true, false}, wakes: 1},
		{name: "and is back for the scan with one copy claimed for a dead letter and one that the source check refuses",
			look: ofTheHandover, back: ofTheScan, cluster: nextOne, refused: [2]bool{false, true},
			cursor: func(copies [2]uint64) bus.KeptRoleCursor {
				return bus.KeptRoleCursor{Claiming: copies[0], DeadLetter: letter}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			infos, reads, harness := slowLeaderHarness(t, bus.WithSourceCheck(true))
			cfg := harness.config
			cfg.keptSearchMax = 1
			cfg.now = func() time.Time { return time.Now().Add(2 * bus.KeptRoleClaimWindow) }
			keepEndedOnOtherRoles(t, harness.client, role+"-before", 3)
			var copies [2]uint64
			for i := range copies {
				item := listenerCopy(role, sender, fmt.Sprintf("copy %d kept for the role", i))
				if row.refused[i] {
					item.Source = "github"
				}
				kept, err := keepRoleMessage(cfg, role, item, bus.Keep{})
				if err != nil {
					t.Fatalf("keep copy %d of role %s: %v", i, role, err)
				}
				copies[i] = kept.sequence
				keepEndedOnOtherRoles(t, harness.client, fmt.Sprintf("%s-after-copy-%d", role, i), 1)
			}
			first := copies[0]
			if row.cursor != nil {
				cursor := row.cursor(copies)
				writeCursor(t, harness.client, role, cursor, 0)
				if cursor.Kept == copies[0] {
					first = copies[1]
				}
			}
			next := testnats.Connect(t, testnats.URL(t))
			t.Cleanup(next.Close)
			answered := "test.next-leader." + id.New()
			testnats.RespondOn(t, next, answered, fmt.Sprintf(`{"type":"io.nats.jetstream.api.v1.stream_info_response","config":{"name":%q},"total":1,"state":{"messages":%d,"last_seq":%d,"subjects":{%q:2}},"cluster":%s}`,
				bus.Stream, copies[1], copies[1], bus.KeptRoleSubject(role), row.cluster))
			var looks atomic.Int32
			var searched atomic.Bool
			reads.Before(func(read bustest.StoredRead) {
				switch {
				case read.Kind == bustest.SequenceRead && read.Seq == first:
					switch looks.Add(1) {
					case row.look:
						infos.Misdirect(0, 1<<10, answered)
					case row.back:
						infos.Arm(0)
					}
				case read.Kind == bustest.NextRead && bus.SubjectContains(bus.KeptTopicPrefix+">", read.Subject) && looks.Load() >= row.look:
					searched.Store(true)
				}
			})

			sweepAgain(t, cfg, newKeptRoleSweep())

			infos.Arm(0)
			if looks.Load() < max(row.look, row.back) {
				t.Fatalf("the sweep looked at the first copy left %d times, so the leader did not change as this test needs; want it to change at look %d and to be back at look %d (0: not back)", looks.Load(), row.look, row.back)
			}
			if searched.Load() {
				t.Error("the sweep searched the kept messages again after its walk, want it to read the copies that its walk listed")
			}
			if wakes := sweptRoleWakes(t, harness.client, role); len(wakes) != row.wakes {
				t.Errorf("the sweep in whose round the leader changed raised %d wake reports for role %s, want %d: a role wakes for a copy that waits for its holder, and for no other", len(wakes), role, row.wakes)
			}
		})
	}
}

func TestAClaimSearchesForItselfWhereTheLeaderIsSlowTwiceAtACopyThatAWalkFound(t *testing.T) {
	t.Parallel()
	const looksWanted = 2
	infos, reads, harness := slowLeaderHarness(t)
	cfg, lane := harness.config, keptLane{role: "kept-slow-at-its-copy"}
	cfg.keptSearchMax = 1
	keepEndedOnOtherRoles(t, harness.client, lane.role+"-before", 3)
	waiting := keepUnendedOn(t, harness.client, lane)
	keepUnendedOn(t, harness.client, lane)
	finishKeptWalk(t, cfg)
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	var looks atomic.Int32
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.SequenceRead || read.Seq != waiting {
			return
		}
		if looks.Add(1) > looksWanted {
			stop()
		}
		infos.Arm(1)
	})

	stored, _, err := nextKeptCopyOn(ctx, cfg, lane, 0, bus.KeptSearch{})

	if err != nil || stored.Sequence != waiting || looks.Load() != looksWanted {
		t.Errorf("behind a leader that is slow each time the claim looks at the walk's copy, it answered the copy at %d (%v) after %d looks, want the one at %d after %d", stored.Sequence, err, looks.Load(), waiting, looksWanted)
	}
}

func TestAClaimLooksAtTheWalksCopyAgainAfterItsShareOfMessagesWhereTheLeaderWasSlowTwice(t *testing.T) {
	t.Parallel()
	const slowLooks, looksWanted, between = 2, 3, keptSearchMessages + 50
	infos, reads, harness := slowLeaderHarness(t)
	cfg, lane := harness.config, keptLane{role: "kept-slow-then-named"}
	cfg.keptSearchMax = 1
	keepManyOnAnotherRole(t, harness.client, lane.role+"-between", between)
	waiting := keepUnendedOn(t, harness.client, lane)
	keepUnendedOn(t, harness.client, lane)
	finishKeptWalk(t, cfg)
	var looks, crossed atomic.Int32
	reads.Before(func(read bustest.StoredRead) {
		switch {
		case read.Kind == bustest.NextRead:
			crossed.Add(1)
		case read.Kind == bustest.SequenceRead && read.Seq == waiting && looks.Add(1) <= slowLooks:
			infos.Arm(1)
		}
	})

	stored, _, err := nextKeptCopyOn(testwait.Context(t), cfg, lane, 0, bus.KeptSearch{})

	if err != nil || stored.Sequence != waiting || looks.Load() != looksWanted || crossed.Load() > keptSearchMessages {
		t.Errorf("behind a leader that was slow at two looks and gave its name in the search between them, the claim answered the copy at %d (%v) after %d looks and %d messages searched, want the one at %d after %d looks and at most %d messages", stored.Sequence, err, looks.Load(), crossed.Load(), waiting, looksWanted, keptSearchMessages)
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
	startHandover(cfg, role, runKeptRoleDrain)
	clk.AwaitArmedAt(t, "the next look at the lane whose search stopped", clk.Now().Add(roleKeepDrainRetryPause))
	reads.Before(nil)
	reads.Heal()
	before := len(reads.Reads())
	clk.Advance(roleKeepDrainRetryPause)
	if forwarded := testwait.Receive(t, "the copy's forward to the role's holder", forwards); forwarded != item.EventID {
		t.Fatalf("the drain forwarded event %s, want %s", forwarded, item.EventID)
	}
	awaitKeptHandoversIdle(t, &cfg, role)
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
	go func() { ended <- lane.endWith(bus.WithLockHeld(ctx), bus.KeptRoleCursor{Kept: kept, EndID: id.New()}) }()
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
