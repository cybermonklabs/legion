//go:build testhooks

package docs

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/docstest"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/reearth/ygo/awareness"
)

type renewalRig struct {
	pair       processPair
	busOfA     *testnats.Proxy
	clockOfA   *clocktest.Fake
	postgres   <-chan string
	alice, bob *docstest.Peer
}

func newRenewalRig(t *testing.T) *renewalRig {
	t.Helper()
	clockOfA := clocktest.New(time.Now())
	pair, busOfA := newCutProcessPair(t, clock.Real(), envoybustest.WithClock(clockOfA))
	rig := &renewalRig{pair: pair, busOfA: busOfA, clockOfA: clockOfA, postgres: tapPostgresAwareness(t, pair)}
	rig.alice, rig.bob = pair.openReader(t, pair.serverA, "alice"), pair.openReader(t, pair.serverB, "bob")
	rig.alicesCursorCrosses(t, 1, "before the renewal")
	rig.bobsCursorCrosses(t, 1, "before the renewal")
	return rig
}

func (r *renewalRig) alicesCursorCrosses(t *testing.T, at int, when string) {
	t.Helper()
	setAwareness(t, r.alice, aliceClient, cursorOf("alice", at))
	r.requireAlicesCursor(t, at, when)
}

func (r *renewalRig) requireAlicesCursor(t *testing.T, at int, when string) {
	t.Helper()
	requireAwareness(t, r.bob, holdsAwareness(aliceClient, cursorOf("alice", at)), "alice's cursor on task A reaching bob on task B "+when)
}

func (r *renewalRig) bobsCursorCrosses(t *testing.T, at int, when string) {
	t.Helper()
	setAwareness(t, r.bob, bobClient, cursorOf("bob", at))
	r.requireBobsCursor(t, at, when)
}

func (r *renewalRig) requireBobsCursor(t *testing.T, at int, when string) {
	t.Helper()
	requireAwareness(t, r.alice, holdsAwareness(bobClient, cursorOf("bob", at)), "bob's cursor on task B reaching alice on task A "+when)
}

func (r *renewalRig) holdRenewal(t *testing.T) (end func()) {
	t.Helper()
	r.busOfA.Freeze()
	ctx, renewed := testwait.Context(t), make(chan bool, 1)
	go func() { renewed <- r.pair.roomsA.RenewLoginForTest(ctx) }()
	testwait.Eventually(t, "task A to be away for its renewal", func() bool { return r.pair.roomsA.Connection() == envoybus.RoomRenewing })
	return func() {
		t.Helper()
		r.busOfA.Restore()
		if !testwait.Receive(t, "the renewal to end", renewed) {
			t.Fatal("the renewal ended without its connection")
		}
		awaitRoomBuses(t, r.pair)
	}
}

func (r *renewalRig) awaitTaken(t *testing.T, what string, client uint64, recorded func(clock uint64, here bool) bool) {
	t.Helper()
	testwait.Eventually(t, "task A to take "+what+" for sending", func() bool {
		relay := r.pair.taskA.awarenessRelay
		relay.mu.Lock()
		defer relay.mu.Unlock()
		room := relay.roomIn(r.pair.artifactID)
		clock, here := room.local[client]
		return recorded(clock, here) && room.pending == nil
	})
}

func (r *renewalRig) requireNothingOnPostgres(t *testing.T, when string) {
	t.Helper()
	if sent := sentOnPostgresBefore(t, r.pair, r.postgres, 7_001); len(sent) != 0 {
		t.Fatalf("%s, the processes sent %q on Postgres, want nothing there", when, sent)
	}
}

func TestAPlannedRenewalOfTheBusLoginSendsNothingOnPostgres(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t)
	carol := rig.pair.openReader(t, rig.pair.serverA, "carol")
	setAwareness(t, carol, carolClient, cursorOf("carol", 1))
	requireAwareness(t, rig.bob, holdsAwareness(carolClient, cursorOf("carol", 1)), "carol's cursor on task A reaching bob on task B")

	end := rig.holdRenewal(t)
	setAwareness(t, rig.alice, aliceClient, cursorOf("alice", 2))
	setAwareness(t, rig.bob, bobClient, cursorOf("bob", 2))
	carol.Close()
	rig.awaitTaken(t, "carol's leave", carolClient, func(_ uint64, here bool) bool { return !here })
	end()

	if err := rig.bob.WaitForAwareness(awarenessExpiry/2, lacksAwareness(carolClient)); err != nil {
		t.Fatalf("carol, who left task A during its renewal, still shows to bob on task B: %v", err)
	}
	rig.requireAlicesCursor(t, 2, "once the renewal has ended")
	rig.requireBobsCursor(t, 2, "once the renewal has ended")
	rig.requireNothingOnPostgres(t, "over a planned renewal")
}

func TestACursorLostAsARenewalBeganIsSentAgain(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t)
	if err := rig.pair.taskA.roomFaults.Set(roombus.FaultSettings{DropSent: []roombus.Kind{roombus.KindAwareness}}); err != nil {
		t.Fatal(err)
	}
	sent := rig.pair.taskA.awarenessRelay.order.Load()
	setAwareness(t, rig.alice, aliceClient, cursorOf("alice", 2))
	testwait.Eventually(t, "task A to hand alice's cursor to the bus", func() bool { return rig.pair.taskA.awarenessRelay.order.Load() > sent })

	end := rig.holdRenewal(t)
	if err := rig.pair.taskA.roomFaults.Set(roombus.FaultSettings{}); err != nil {
		t.Fatal(err)
	}
	end()

	if err := rig.bob.WaitForAwareness(awarenessExpiry/2, holdsAwareness(aliceClient, cursorOf("alice", 2))); err != nil {
		t.Fatalf("alice's cursor, lost on its way to the bus as the renewal began, did not reach bob on task B: %v", err)
	}
	rig.requireNothingOnPostgres(t, "over a planned renewal")
}

func TestAPlannedRenewalThatDoesNotEndBecomesAnOutage(t *testing.T) {
	t.Parallel()
	rig := newRenewalRig(t)
	var before uint64
	rig.awaitTaken(t, "alice's first cursor", aliceClient, func(clock uint64, here bool) bool {
		before = clock
		return here
	})
	end := rig.holdRenewal(t)
	setAwareness(t, rig.alice, aliceClient, cursorOf("alice", 2))
	rig.awaitTaken(t, "the cursor that alice moved during the renewal", aliceClient, func(clock uint64, _ bool) bool { return clock > before })
	rig.clockOfA.Advance(envoybus.RoomRenewalLimit - time.Nanosecond)
	rig.requireNothingOnPostgres(t, "just before the renewal's limit")

	rig.clockOfA.Advance(time.Nanosecond)
	rig.requireAlicesCursor(t, 2, "once the renewal has passed its limit")
	fromA := awaitRelayedState(t, rig.postgres, rig.pair.taskA, aliceClient, documentAwarenessChannel)
	if _, mark := readAwarenessPayload(t, fromA); !mark.Outage {
		t.Fatalf("task A, whose renewal passed its limit, sent %s with no outage mark", fromA)
	}
	rig.bobsCursorCrosses(t, 2, "once the renewal has passed its limit")
	end()
	rig.alicesCursorCrosses(t, 3, "once the late renewal has ended")
	rig.bobsCursorCrosses(t, 3, "once the late renewal has ended")
}

func TestALeaveHeardBesideAnEntryTheRoomDoesNotTakeReachesThePage(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		beside string
		entry  func(*testing.T, *awareness.Awareness) []byte
	}{
		{"an unchanged cursor", func(t *testing.T, heard *awareness.Awareness) []byte {
			unchanged, err := decodeAwarenessEntries(heard.EncodeUpdate([]uint64{aliceClient}))
			if err != nil {
				t.Fatal(err)
			}
			return unchanged[0].raw
		}},
		{"the leave of a page the room does not show", func(*testing.T, *awareness.Awareness) []byte {
			return awarenessRemoval(carolClient+1_000, 1)
		}},
	} {
		t.Run(test.beside, func(t *testing.T) {
			t.Parallel()
			rig := newRenewalRig(t)
			carol := rig.pair.openReader(t, rig.pair.serverA, "carol")
			setAwareness(t, carol, carolClient, cursorOf("carol", 1))
			requireAwareness(t, rig.bob, holdsAwareness(carolClient, cursorOf("carol", 1)), "carol's cursor on task A reaching bob on task B")

			heard, resident := rig.pair.taskB.roomAwareness(rig.pair.artifactID)
			if !resident {
				t.Fatal("task B holds no room for the document")
			}
			clock, live := awarenessClientStanding(nil, heard, carolClient)
			if !live {
				t.Fatal("task B does not hold carol's cursor")
			}
			payload, err := json.Marshal(awarenessMessage{
				Sender: rig.pair.taskA.processID, Room: rig.pair.artifactID, Order: math.MaxUint64,
				Data: base64.StdEncoding.EncodeToString(encodeAwarenessEntries([][]byte{test.entry(t, heard), awarenessRemoval(carolClient, clock)})),
			})
			if err != nil {
				t.Fatal(err)
			}
			rig.pair.taskB.awarenessRelay.received(testwait.Context(t), string(payload))

			if err := rig.bob.WaitForAwareness(awarenessExpiry/2, lacksAwareness(carolClient)); err != nil {
				t.Fatalf("task B heard of carol's leave beside %s, and carol still shows to bob there: %v", test.beside, err)
			}
		})
	}
}
