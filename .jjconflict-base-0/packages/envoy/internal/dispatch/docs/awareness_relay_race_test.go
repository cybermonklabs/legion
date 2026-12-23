package docs

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/awareness"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reader leaving is relayed at the clock its awareness client stood at, whatever else the room
// is doing in that moment. ygo fires a room's update observers with the awareness unlocked, and
// every inbound apply and every other removal purges the room's tombstones as it goes
// (reclaimAwarenessSlots, a grace of one nanosecond), so a purge can free the departing client's
// entry between the removal's apply and the relay's encode of it. Read from the room's awareness
// then, the removal would name the client at a clock of 0, which task B drops as older than the
// state it holds, and alice's cursor would sit in bob's reader until it expired (awarenessExpiry,
// 30 s). Here the purge is put ahead of the relay's own observer, so it lands in that window
// every time.
func TestAReaderLeavingIsRelayedAtItsClientsClockThoughAPurgeRacesTheEncode(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, "First.\n\nSecond.\n")
	var purged atomic.Int64
	pair.taskA.beforeAwarenessWatch = func(room string, aw *awareness.Awareness) {
		aw.OnUpdate(func(event awareness.UpdateEvent) {
			if len(event.Removed) == 0 {
				return
			}
			purged.Add(1)
			reclaimAwarenessSlots(nil, room, aw)
		})
	}
	runAwareness(t, pair.taskA)
	handledB := runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")
	clock := awarenessClockOf(t, pair.taskA, pair.artifactID, aliceClient)

	alice.Close()
	relayed := relayedRemovalClock(t, handledB, pair.artifactID, aliceClient)
	if purged.Load() == 0 {
		t.Fatal("no purge ran ahead of the relay's observer on task A's room, so the race this test is about never happened")
	}
	if relayed < clock {
		t.Errorf("alice's removal was relayed at clock %d, want at least the %d her client stood at: task B holds her at %d and drops a lower clock, so her cursor stays in its room until it expires",
			relayed, clock, clock)
	}
	requireAwareness(t, bob, lacksAwareness(aliceClient),
		"alice leaving task A, with a tombstone purge between the removal and the relay's encode of it, removing her from bob's reader on task B")
}

type returnRace struct {
	wire   func(service *Service, back func(aw *awareness.Awareness))
	ready  func(t *testing.T, pair processPair)
	window string
}

func aReturnRacingARemoval(t *testing.T, race returnRace) {
	t.Helper()
	pair := newSeededProcessPair(t, "First.\n\nSecond.\n")
	returned := cursorOf("alice", 2)
	state, err := json.Marshal(returned)
	if err != nil {
		t.Fatalf("encode alice's next state: %v", err)
	}
	var announced atomic.Int64
	race.wire(pair.taskA, func(aw *awareness.Awareness) {
		if announced.Add(1) > 1 {
			return
		}
		meta, known := aw.Meta(aliceClient)
		if !known {
			t.Errorf("task A's room holds nothing of alice's client to announce her again from")
			return
		}
		if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, meta.Clock+1, string(state)), "alice's next frame"); err != nil {
			t.Errorf("announce alice again at clock %d: %v", meta.Clock+1, err)
		}
	})
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursorOf("alice", 1))
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursorOf("alice", 1)), "alice's cursor on task A reaching bob on task B")
	clock := awarenessClockOf(t, pair.taskA, pair.artifactID, aliceClient)
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so nothing holds alice's client")
	}
	if race.ready != nil {
		race.ready(t, pair)
	}

	if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock, "null"), "a removal of task A's own"); err != nil {
		t.Fatalf("remove alice's client at clock %d: %v", clock, err)
	}
	if announced.Load() == 0 {
		t.Fatalf("alice was never announced again %s, so the race this test is about never happened", race.window)
	}
	if !roomHoldsClient(pair.taskA, pair.artifactID, aliceClient) {
		t.Fatal("task A's room does not hold alice's client after her return, so nothing here is tested")
	}

	if relayed, listed := relayedClientClock(pair.taskA, pair.artifactID, aliceClient); !listed {
		t.Errorf("task A's relay no longer lists alice among the clients it relays, though she is in its room: its answer to another process's query leaves her out")
	} else if relayed <= clock {
		t.Errorf("task A's relay holds alice at clock %d, want the %d her return stands at", relayed, clock+1)
	}
	requireAwareness(t, bob, holdsAwareness(aliceClient, returned),
		fmt.Sprintf("alice, back in task A's room %s, keeping her cursor on bob's reader on task B", race.window))
}

func removesAlice(entries []awarenessEntry) bool {
	return slices.ContainsFunc(entries, func(entry awarenessEntry) bool {
		return entry.client == aliceClient && entry.removed
	})
}

func announcesAlice(entries []awarenessEntry, clock uint64) bool {
	return slices.ContainsFunc(entries, func(entry awarenessEntry) bool {
		return entry.client == aliceClient && !entry.removed && entry.clock >= clock
	})
}

// Alice is announced again from an observer ahead of the relay's own, so her return lands
// between her removal's apply and the relay hearing of it every time.
func TestAReaderInTheRoomAgainKeepsItsStateThoughARemovalRacesItsReturn(t *testing.T) {
	t.Parallel()
	aReturnRacingARemoval(t, returnRace{
		window: "before the relay's own observer heard of her removal",
		wire: func(service *Service, back func(aw *awareness.Awareness)) {
			service.beforeAwarenessWatch = func(room string, aw *awareness.Awareness) {
				aw.OnUpdate(func(event awareness.UpdateEvent) {
					if slices.Contains(event.Removed, aliceClient) {
						back(aw)
					}
				})
			}
		},
	})
}

// A removal the relay built is settled against the room again as it is recorded (record): what
// the observer decided and what the relay records are two moments, and a return of that client
// recorded in between is the later state. Recorded over it, the removal takes the client off the
// list this process relays and answers queries from and replaces the client's own entry in the
// batch, so every other process drops the cursor of a reader who is in the room.
//
// Here alice is announced again from the window between the relay's observer deciding her
// removal and recording it, so her return - and the record of it, which the announcement runs
// through - lands in it every time.
func TestAReaderBackBeforeItsRemovalIsRecordedKeepsItsState(t *testing.T) {
	t.Parallel()
	aReturnRacingARemoval(t, returnRace{
		window: "between her removal being decided and being recorded",
		wire: func(service *Service, back func(aw *awareness.Awareness)) {
			service.beforeAwarenessRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
				if removesAlice(entries) {
					back(aw)
				}
			}
		},
	})
}

// The answer to another process's query reads the states of this process's clients and records
// them, and those are two moments too (answer): a client the room moved on from in between is
// read at the clock it stood at then. Recorded as that clock, it would lower the clock the relay
// holds for a client that is in the room at a later one - and then the removal that took her
// away at the older clock, recorded after it, is no longer older than the list and is taken for
// that state's own removal. Every other process accepts a null at the clock it holds a state at
// (awareness/awareness.go:669-686), so the cursor of a reader who is in the room goes from all
// of them.
//
// Here task A answers a query while alice is live at c, and the answer's record is held until
// her return at c+1 and its record have run, with her removal at c recorded after both: the
// clock the relay holds for her must stay c+1, so the removal is settled against the room and
// dropped.
func TestAReaderBackWhileAnOlderStateOfHersIsAnsweredToAQueryKeepsItsState(t *testing.T) {
	t.Parallel()
	var answering, holding, settling atomic.Bool
	read := make(chan struct{})
	record := make(chan struct{})
	recorded := make(chan struct{})
	aReturnRacingARemoval(t, returnRace{
		window: "with an answer to another process's query recorded over her older state before her removal",
		wire: func(service *Service, back func(aw *awareness.Awareness)) {
			service.beforeAwarenessAnswerRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
				if !answering.Load() || !announcesAlice(entries, 0) || !holding.CompareAndSwap(false, true) {
					return
				}
				close(read)
				<-record
			}
			service.beforeAwarenessRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
				if !removesAlice(entries) || !settling.CompareAndSwap(false, true) {
					return
				}
				back(aw)
				close(record)
				awaitInHook(t, "beforeAwarenessRecord", "the answer to another process's query to record what it read", recorded)
			}
		},
		ready: func(t *testing.T, pair processPair) {
			answering.Store(true)
			go func() {
				defer close(recorded)
				pair.taskA.awarenessRelay.answer(pair.artifactID)
			}()
			testwait.Receive(t, "the answer to another process's query to read alice's state", read)
		},
	})
}

func anAnswerRecordedOverARemoval(t *testing.T, flushed bool) {
	t.Helper()
	pair := newSeededProcessPair(t, "First.\n\nSecond.\n")
	cursor := cursorOf("alice", 1)
	var answering, holding atomic.Bool
	read := make(chan struct{})
	record := make(chan struct{})
	recorded := make(chan struct{})
	pair.taskA.beforeAwarenessAnswerRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
		if !answering.Load() || !announcesAlice(entries, 0) || !holding.CompareAndSwap(false, true) {
			return
		}
		close(read)
		awaitInHook(t, "beforeAwarenessAnswerRecord", "alice's removal to be recorded while the answer's read was held", record)
	}
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursor)
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursor), "alice's cursor on task A reaching bob on task B")
	clock := awarenessClockOf(t, pair.taskA, pair.artifactID, aliceClient)
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so nothing holds alice's client")
	}

	answering.Store(true)
	var running sync.WaitGroup
	releaseRecord := sync.OnceFunc(func() { close(record) })
	testcleanup.Add(t, func() {
		releaseRecord()
		testwait.Returns(t, "the test-owned awareness workers to return after their release gates opened", running.Wait)
	})
	running.Add(1)
	go func() {
		defer running.Done()
		defer close(recorded)
		pair.taskA.awarenessRelay.answer(pair.artifactID)
	}()
	testwait.Receive(t, "the answer to another process's query to read alice's state", read)

	if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock, "null"), "a removal of task A's own"); err != nil {
		t.Fatalf("remove alice's client at clock %d: %v", clock, err)
	}
	if roomHoldsClient(pair.taskA, pair.artifactID, aliceClient) {
		t.Fatal("task A's room still holds alice's client after her removal, so nothing here is tested")
	}
	if flushed {
		requireAwareness(t, bob, lacksAwareness(aliceClient),
			"alice leaving task A reaching bob on task B before the answer records the older state it read of her")
	}
	releaseRecord()
	<-recorded

	if relayed, listed := relayedClientClock(pair.taskA, pair.artifactID, aliceClient); listed {
		t.Errorf("task A's relay lists alice at clock %d among the clients it relays, though she left its room: its next answer to another process's query puts her cursor back",
			relayed)
	}
	requireAwareness(t, bob, lacksAwareness(aliceClient),
		"alice leaving task A, her removal recorded while an answer to another process's query held an older state of her, removing her from bob's reader on task B")
}

// The answer records the state it read after the removal, and before the batch carrying the
// removal is sent: the removal is what that batch must carry.
func TestAReaderLeavingWhileAnOlderStateOfHersIsAnsweredToAQueryStillLeaves(t *testing.T) {
	t.Parallel()
	anAnswerRecordedOverARemoval(t, false)
}

// The same with her removal already sent, which the other processes have taken and purged her
// tombstone behind (received, reclaimAwarenessSlots): the stale state the answer records then
// would reach rooms that hold nothing of her and be taken for a reader who has just joined, so
// it must not be sent at all, and task A's own list must be left without a reader who is gone.
func TestAReaderLeavingBeforeAnOlderStateOfHersIsAnsweredToAQueryIsNotRelisted(t *testing.T) {
	t.Parallel()
	anAnswerRecordedOverARemoval(t, true)
}

func aHeartbeatRacingARemoval(t *testing.T, removalLast bool) {
	t.Helper()
	pair := newSeededProcessPair(t, "First.\n\nSecond.\n")
	cursor := cursorOf("alice", 1)
	state, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("encode alice's state: %v", err)
	}
	var purged, removals atomic.Int64
	var beating atomic.Bool
	var heartbeatClock atomic.Uint64
	held := make(chan struct{})
	decided := make(chan struct{})
	gone := make(chan struct{})
	recorded := make(chan struct{})
	pair.taskA.beforeAwarenessWatch = func(room string, aw *awareness.Awareness) {
		aw.OnUpdate(func(event awareness.UpdateEvent) {
			if !slices.Contains(event.Removed, aliceClient) {
				return
			}
			purged.Add(1)
			reclaimAwarenessSlots(nil, room, aw)
		})
	}
	pair.taskA.beforeAwarenessRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
		switch beat := heartbeatClock.Load(); {
		case removesAlice(entries):
			if removals.Add(1) > 1 || !removalLast {
				return
			}
			close(decided)
			awaitInHook(t, "beforeAwarenessRecord", "alice's heartbeat to be recorded, so her removal is recorded late", recorded)
		case beat != 0 && announcesAlice(entries, beat) && beating.CompareAndSwap(false, true):
			close(held)
			waking, what := gone, "alice's removal to be recorded while her heartbeat's record waited"
			if removalLast {
				waking, what = decided, "alice's removal to be decided while her heartbeat's record waited"
			}
			awaitInHook(t, "beforeAwarenessRecord", what, waking)
		}
	}
	runAwareness(t, pair.taskA)
	runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursor)
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursor), "alice's cursor on task A reaching bob on task B")
	clock := awarenessClockOf(t, pair.taskA, pair.artifactID, aliceClient)
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so nothing holds alice's client")
	}

	heartbeatClock.Store(clock + 1)
	go func() {
		defer close(recorded)
		if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock+1, string(state)), "alice's heartbeat"); err != nil {
			t.Errorf("announce alice's heartbeat at clock %d: %v", clock+1, err)
		}
	}()
	testwait.Receive(t, "alice's heartbeat to reach the relay's record", held)

	if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock+1, "null"), "a removal of task A's own"); err != nil {
		t.Fatalf("remove alice's client at clock %d: %v", clock+1, err)
	}
	if removals.Load() == 0 {
		t.Fatal("alice's removal never reached the relay's record, so the race this test is about never happened")
	}
	if !removalLast {
		close(gone)
	}
	<-recorded
	if purged.Load() == 0 {
		t.Fatal("no purge ran ahead of the relay's observer on task A's room, so the race this test is about never happened")
	}
	if roomHoldsClient(pair.taskA, pair.artifactID, aliceClient) {
		t.Fatal("task A's room still holds alice's client after her removal, so nothing here is tested")
	}

	if relayed, listed := relayedClientClock(pair.taskA, pair.artifactID, aliceClient); listed {
		t.Errorf("task A's relay lists alice at clock %d among the clients it relays, though she left its room: its next answer to another process's query puts her cursor back",
			relayed)
	}
	order := "her heartbeat recorded after her removal"
	if removalLast {
		order = "her removal recorded after her heartbeat"
	}
	prompt := min(roomWait(t), awarenessExpiry/3)
	if err := bob.WaitForAwareness(prompt, lacksAwareness(aliceClient)); err != nil {
		t.Fatalf("alice leaving task A over her own heartbeat, %s, did not remove her from bob's reader on task B within %v: %v",
			order, prompt, err)
	}
}

// The removal recorded last: her heartbeat is decided and its record held, her removal is
// decided at the clock the relay's list still holds her at, her heartbeat records, and her
// removal records over it.
// If this test fails because it is brittle, delete it.
func TestAReaderLeavingOverItsOwnHeartbeatStillLeavesTheOtherProcess(t *testing.T) {
	t.Parallel()
	aHeartbeatRacingARemoval(t, true)
}

// The mirror of it, the same pair of changes in the other order: alice stands on the relay's
// list at c, her heartbeat at c+1 is decided and its record held there, her removal at c+1 is
// recorded first - which takes her off the list this process relays and answers queries from
// and puts her removal in the room's pending batch - and her heartbeat's record follows it.
// If this test fails because it is brittle, delete it.
func TestAReadersHeartbeatRecordedOverItsOwnRemovalStillLeavesTheOtherProcess(t *testing.T) {
	t.Parallel()
	aHeartbeatRacingARemoval(t, false)
}

// What a flush sends is what the other processes hold, so the relay's list must stand where the
// flush left it. Deciding what to send and sending it are two moments as well: the flush reads
// each pending client's state from the room as it stands then (resolve), which can be a clock
// later than any record of the list's has seen - a heartbeat applied while the batch waited,
// its own record not yet run. A removal of that client built from the list, as one is whenever
// a purge has freed her tombstone before the relay's snapshot reads it (touched), is then older
// than the state every other process holds, which drops it
// (awareness/awareness.go:669-686) and keeps the departed reader's cursor until it expires
// (awarenessExpiry, 30 s).
//
// Alice beats twice here. The first beat's record is held until the second has been decided, so
// the batch the first arms is sent with the clock of the second, which no record has put on the
// list and none ever will: her removal, her tombstone purged before the relay reads it, is
// recorded while the second beat's record still waits, and that record, settled against a room
// that holds nothing of her, is dropped whole. Her removal is the last word on her, and it has
// to stand at the clock the flush sent her at.
//
// It drives three records where the two orders above drive two - two beats and a removal, with
// a send between them - so it keeps a body of its own.
// If this test fails because it is brittle, delete it.
func TestAReaderLeavingAfterAFlushSentALaterClockStillLeavesTheOtherProcess(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, "First.\n\nSecond.\n")
	cursor := cursorOf("alice", 1)
	state, err := json.Marshal(cursor)
	if err != nil {
		t.Fatalf("encode alice's state: %v", err)
	}
	var purged atomic.Int64
	var arming, beating atomic.Bool
	var firstBeat, secondBeat atomic.Uint64
	armed := make(chan struct{})
	beaten := make(chan struct{})
	sending := make(chan struct{})
	gone := make(chan struct{})
	recorded := make(chan struct{})
	pair.taskA.beforeAwarenessWatch = func(room string, aw *awareness.Awareness) {
		aw.OnUpdate(func(event awareness.UpdateEvent) {
			if !slices.Contains(event.Removed, aliceClient) {
				return
			}
			purged.Add(1)
			reclaimAwarenessSlots(nil, room, aw)
		})
	}
	pair.taskA.beforeAwarenessRecord = func(room string, aw *awareness.Awareness, entries []awarenessEntry) {
		switch second, first := secondBeat.Load(), firstBeat.Load(); {
		case second != 0 && announcesAlice(entries, second) && beating.CompareAndSwap(false, true):
			close(beaten)
			awaitInHook(t, "beforeAwarenessRecord", "alice's removal to be recorded while her second heartbeat's record waited", gone)
		case first != 0 && announcesAlice(entries, first) && arming.CompareAndSwap(false, true):
			close(armed)
			awaitInHook(t, "beforeAwarenessRecord", "alice's second heartbeat to be decided while her first's record waited", sending)
		}
	}
	runAwareness(t, pair.taskA)
	handledB := runAwareness(t, pair.taskB)
	alice := pair.openReader(t, pair.serverA, "alice")
	bob := pair.openReader(t, pair.serverB, "bob")
	setAwareness(t, alice, aliceClient, cursor)
	requireAwareness(t, bob, holdsAwareness(aliceClient, cursor), "alice's cursor on task A reaching bob on task B")
	clock := awarenessClockOf(t, pair.taskA, pair.artifactID, aliceClient)
	aw, resident := pair.taskA.srv.GetAwareness(pair.artifactID)
	if !resident {
		t.Fatal("task A's room is not resident, so nothing holds alice's client")
	}

	firstBeat.Store(clock + 1)
	var running sync.WaitGroup
	releaseSending := sync.OnceFunc(func() { close(sending) })
	releaseGone := sync.OnceFunc(func() { close(gone) })
	testcleanup.Add(t, func() {
		releaseSending()
		releaseGone()
		testwait.Returns(t, "the test-owned awareness workers to return after their release gates opened", running.Wait)
	})
	running.Add(1)
	go func() {
		defer running.Done()
		if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock+1, string(state)), "alice's first heartbeat"); err != nil {
			t.Errorf("announce alice's heartbeat at clock %d: %v", clock+1, err)
		}
	}()
	testwait.Receive(t, "alice's first heartbeat to reach the relay's record", armed)

	secondBeat.Store(clock + 2)
	running.Add(1)
	go func() {
		defer running.Done()
		defer close(recorded)
		if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock+2, string(state)), "alice's second heartbeat"); err != nil {
			t.Errorf("announce alice's heartbeat at clock %d: %v", clock+2, err)
		}
	}()
	testwait.Receive(t, "alice's second heartbeat to reach the relay's record", beaten)

	releaseSending()
	if relayed := relayedStateClock(t, handledB, pair.artifactID, aliceClient, clock+2); relayed != clock+2 {
		t.Fatalf("the flush sent alice's state at clock %d, want the %d her second heartbeat stands at: the race this test is about never happened",
			relayed, clock+2)
	}

	if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, clock+2, "null"), "a removal of task A's own"); err != nil {
		t.Fatalf("remove alice's client at clock %d: %v", clock+2, err)
	}
	if purged.Load() == 0 {
		t.Fatal("no purge ran ahead of the relay's observer on task A's room, so the race this test is about never happened")
	}
	releaseGone()
	<-recorded
	if roomHoldsClient(pair.taskA, pair.artifactID, aliceClient) {
		t.Fatal("task A's room still holds alice's client after her removal, so nothing here is tested")
	}

	if relayed, listed := relayedClientClock(pair.taskA, pair.artifactID, aliceClient); listed {
		t.Errorf("task A's relay lists alice at clock %d among the clients it relays, though she left its room: its next answer to another process's query puts her cursor back",
			relayed)
	}
	prompt := min(roomWait(t), awarenessExpiry/3)
	if err := bob.WaitForAwareness(prompt, lacksAwareness(aliceClient)); err != nil {
		t.Fatalf("alice leaving task A at the clock a flush had just sent her state at did not remove her from bob's reader on task B within %v: %v",
			prompt, err)
	}
}

// The relay reads a room's awareness while it holds its own lock (record,
// awarenessClientStanding), and a room's awareness tells the relay what each change touched -
// which takes that same lock - from inside ygo's own write paths. The one order is safe only
// while ygo fires its observers with its awareness released: fired under it, an observer would
// take the relay's lock behind ygo's where the relay takes ygo's behind its own, and a removal
// recorded while another goroutine wrote the room would deadlock it. ygo keeps that lock
// private, so nothing of this package can hold it other than by being inside one of these
// calls, and an observer is the one place the order can invert.
//
// Each write below runs with an observer that reads the awareness every way the relay does and
// then waits for a write of another goroutine's, queued from inside the observer itself. An
// awareness still locked when its observer runs never returns from those reads; one fired under
// the read side of its lock alone (sync.RWMutex, awareness/awareness.go:135) returns from them
// only while no writer is queued - Go's RWMutex holds a further read lock behind a waiting
// writer - and never from the wait, since that queued writer is what a room's record would
// deadlock against. Either hang leaves the write itself unfinished, and the write's return is the
// one bounded wait here (testwait.Receive). The observer's wait for the write it queued has no
// bound of its own, since the observer runs inside the write: the wait for the write's return
// bounds it too. A bound of the observer's, on the write's goroutine, would be ReceiveInHelper's,
// MainGiveUpAt, which is no later than the subtest's (GiveUpAt): ending there, it would let the
// write return, and the hang would fail the subtest only if the observer reported it itself.
func TestARoomsAwarenessFiresItsObserversWithItsLockReleased(t *testing.T) {
	t.Parallel()
	const cursor = `{"user":{"name":"alice"}}`
	live := func(aw *awareness.Awareness) {
		if err := aw.ApplyUpdate(awarenessStates(aliceClient, 1, 1, cursor), "a peer of this process"); err != nil {
			t.Fatalf("announce alice's client: %v", err)
		}
	}
	writes := []struct {
		what  string
		seed  func(aw *awareness.Awareness)
		write func(aw *awareness.Awareness) error
	}{
		{what: "a client's state", write: func(aw *awareness.Awareness) error {
			return aw.ApplyUpdate(awarenessStates(aliceClient, 1, 1, cursor), "a peer of this process")
		}},
		{what: "a client's heartbeat", seed: live, write: func(aw *awareness.Awareness) error {
			return aw.ApplyUpdate(awarenessStates(aliceClient, 1, 2, cursor), "a peer of this process")
		}},
		{what: "a client's removal", seed: live, write: func(aw *awareness.Awareness) error {
			return aw.ApplyUpdate(awarenessStates(aliceClient, 1, 2, "null"), "a peer of this process")
		}},
		{what: "the local client's own state", write: func(aw *awareness.Awareness) error {
			aw.SetLocalState(cursorOf("bob", 1))
			return nil
		}},
		{what: "the local client's heartbeat", seed: func(aw *awareness.Awareness) { aw.SetLocalState(cursorOf("bob", 1)) },
			write: func(aw *awareness.Awareness) error {
				aw.Heartbeat()
				return nil
			}},
		{what: "an expiry", seed: live, write: func(aw *awareness.Awareness) error {
			aw.RemoveExpired(time.Nanosecond)
			return nil
		}},
	}
	for _, write := range writes {
		t.Run(write.what, func(t *testing.T) {
			aw := awareness.New(bobClient)
			if write.seed != nil {
				write.seed(aw)
			}
			var fired atomic.Int64
			var queueing atomic.Bool
			aw.OnUpdate(func(event awareness.UpdateEvent) {
				fired.Add(1)
				var queued chan struct{}
				if queueing.CompareAndSwap(false, true) {
					queued = make(chan struct{})
					go func() {
						defer close(queued)
						aw.SetLocalState(cursorOf("bob", 2))
					}()
				}
				aw.Meta(aliceClient)
				aw.EncodeUpdate([]uint64{aliceClient})
				aw.GetStates()
				if queued != nil {
					<-queued
				}
			})
			done := make(chan error, 1)
			go func() { done <- write.write(aw) }()
			if err := testwait.Receive(t, write.what+" to finish, with the room's awareness released while its observer ran: reading it from inside the observer it fires, and the write of another goroutine's queued there", done); err != nil {
				t.Fatalf("apply %s: %v", write.what, err)
			}
			if fired.Load() == 0 {
				t.Fatalf("%s fired no update observer, so nothing here is tested", write.what)
			}
			if !queueing.Load() {
				t.Fatalf("no write of another goroutine's was queued from inside the observer %s fires, so the lock it would wait on is untested", write.what)
			}
		})
	}
}

func awaitInHook(t *testing.T, hook, what string, ch <-chan struct{}) {
	t.Helper()
	if _, err := testwait.ReceiveInHelper(hook, what, ch); err != nil {
		t.Error(err)
	}
}

func relayedClientClock(service *Service, room string, client uint64) (uint64, bool) {
	relay := service.awarenessRelay
	relay.mu.Lock()
	defer relay.mu.Unlock()
	clock, listed := relay.local[room][client]
	return clock, listed
}

func awarenessClockOf(t *testing.T, service *Service, artifactID string, client uint64) uint64 {
	t.Helper()
	aw, resident := service.srv.GetAwareness(artifactID)
	if !resident {
		t.Fatalf("no resident room of %s to read client %d's clock from", artifactID, client)
	}
	state, held := aw.GetStates()[client]
	if !held {
		t.Fatalf("the resident room of %s holds no state of client %d", artifactID, client)
	}
	return state.Clock
}

func relayedRemovalClock(t *testing.T, handled <-chan awarenessMessage, artifactID string, client uint64) uint64 {
	t.Helper()
	return relayedEntryClock(t, handled, artifactID, client, fmt.Sprintf("removal of client %d", client),
		func(entry awarenessEntry) bool { return entry.removed })
}

func relayedStateClock(t *testing.T, handled <-chan awarenessMessage, artifactID string, client, clock uint64) uint64 {
	t.Helper()
	return relayedEntryClock(t, handled, artifactID, client, fmt.Sprintf("state of client %d at clock %d or later", client, clock),
		func(entry awarenessEntry) bool { return !entry.removed && entry.clock >= clock })
}

func relayedEntryClock(t *testing.T, handled <-chan awarenessMessage, artifactID string, client uint64, what string, takes func(awarenessEntry) bool) uint64 {
	t.Helper()
	wait := roomWait(t)
	deadline := time.After(wait)
	for {
		select {
		case message := <-handled:
			if message.Room != artifactID || message.Query {
				continue
			}
			update, err := base64.StdEncoding.DecodeString(message.Data)
			if err != nil {
				t.Fatalf("decode a relayed awareness update: %v", err)
			}
			entries, err := decodeAwarenessEntries(update)
			if err != nil {
				t.Fatalf("read a relayed awareness update: %v", err)
			}
			for _, entry := range entries {
				if entry.client == client && takes(entry) {
					return entry.clock
				}
			}
		case <-deadline:
			t.Fatalf("no %s was relayed for %s within %v", what, artifactID, wait)
		}
	}
}
