package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/servicedurables"
)

// l-v-floor, the floor counting's process check (docs/architecture.md, "Service durables", "The
// census bucket"; cases F11-F15): listener executables of the observation build count the floors of a
// filtered durable named as the daemon's are and of a durable outside the list in code, which the
// test acknowledges on as their programs would, beside a session's consumer and the census
// durable. The test keeps its own count of each acknowledgement and of each message it made
// uncountable, and reads /metrics after each read of the consumer list it drives, of the listeners
// that run alone; it reads the committed checkpoint from NATS at the crash barriers and beside each
// read of the floor epoch's start, which holds through restarts and takeovers and moves on at a
// deleted checkpoint and at a replaced stream. While one listener's census store is held at an
// older checkpoint than the holder's, each serves the epoch start and the totals of its own.

const (
	// floorLivePayload is the max_payload of the run's server: the checkpoint, which the padding
	// durables' filters make larger, is written as chunks under one manifest head in every row.
	floorLivePayload = 32768
	// floorLiveUnlistedSubject is the unlisted durable's filter, and the session consumer's.
	floorLiveUnlistedSubject = "notifications.team.floor-unlisted"
	// floorLivePinSubject is the subject the run stores a message on to have a listener the
	// census pins count it, which no durable of the run matches.
	floorLivePinSubject = "notifications.team.floor-pin"
	// floorLiveSession is the session whose consumer stands beside the durables.
	floorLiveSession = "ses_floor_live"
	// floorLivePads and floorLivePadFilters are the padding durables, legion-go-pad<n>-github,
	// each filtered on that many subjects no message is stored on.
	floorLivePads       = 6
	floorLivePadFilters = 180
)

// floorCount is the run's own count of one `durable` value: the matching messages it acknowledged
// that a floor must pass, and the messages it made uncountable, by reason.
type floorCount struct {
	passed    uint64
	uncounted map[string]uint64
}

// floorLive is one run: its rig over the listeners' stream, the two durables it acknowledges on, and
// its own count of each.
type floorLive struct {
	rig            *floorCountRig
	wire           *censusWire
	wake, unlisted *floorConsumer
	counts         map[string]*floorCount
}

// durables makes the run's durables on the stream: the two it acknowledges on, a session's
// consumer beside them, and the padding durables whose filters make the checkpoint chunks.
func (r *floorLive) durables(t *testing.T) {
	t.Helper()
	r.wake = r.rig.durable(t, floorWake, []string{floorWakeSubject})
	r.unlisted = r.rig.durable(t, floorUnlisted, []string{floorLiveUnlistedSubject})
	session, _ := bus.SessionConsumerName(floorLiveSession)
	r.rig.durable(t, session, []string{floorLiveUnlistedSubject})
	for pad := range floorLivePads {
		var filters []string
		for i := range floorLivePadFilters {
			filters = append(filters, fmt.Sprintf("notifications.team.floor-pad-%d-%03d", pad, i))
		}
		r.rig.durable(t, fmt.Sprintf("legion-go-pad%d-github", pad), filters)
	}
}

// count is the run's count of value.
func (r *floorLive) count(value string) *floorCount {
	if r.counts[value] == nil {
		r.counts[value] = &floorCount{uncounted: map[string]uint64{}}
	}
	return r.counts[value]
}

// floorTotals is what one listener's /metrics served of the floor totals, by value: the floor
// passed and each reason's uncounted, each with whether it was served.
type floorServedTotals map[string]map[string]float64

// floorTotalsOf reads the floor totals one /metrics body serves for each value the run counts.
func (r *floorLive) floorTotalsOf(t *testing.T, body string) floorServedTotals {
	t.Helper()
	totals := floorServedTotals{}
	for value := range r.counts {
		totals[value] = map[string]float64{}
		if got, ok := listenertest.SampleOf(t, body, floorPassedSeries(value)); ok {
			totals[value]["passed"] = got
		}
		for _, reason := range floorUncountedReasons {
			if got, ok := listenertest.SampleOf(t, body, floorUncountedSeries(value, reason)); ok {
				totals[value][reason] = got
			}
		}
	}
	return totals
}

// want is the run's own count as floorServedTotals.
func (r *floorLive) want() floorServedTotals {
	want := floorServedTotals{}
	for value, count := range r.counts {
		want[value] = map[string]float64{"passed": float64(count.passed)}
		for _, reason := range floorUncountedReasons {
			want[value][reason] = float64(count.uncounted[reason])
		}
	}
	return want
}

// equalTotals reports whether a and b serve every total alike.
func equalTotals(a, b floorServedTotals) bool {
	return maps.EqualFunc(a, b, func(x, y map[string]float64) bool { return maps.Equal(x, y) })
}

// require fails unless listener serves the run's own count, read from its /metrics after its last
// read of the consumer list.
func (r *floorLive) require(t *testing.T, what string, listener *censusListener) floorServedTotals {
	t.Helper()
	served := r.floorTotalsOf(t, listener.Metrics(t))
	if want := r.want(); !equalTotals(served, want) {
		t.Fatalf("%s: %s serves the floor totals %v, want the run's own count %v", what, listener.machineID, served, want)
	}
	return served
}

// awaitServed waits until listener, which does not count, serves the run's own count from the
// newest committed checkpoint its watcher holds.
func (r *floorLive) awaitServed(t *testing.T, what string, listener *censusListener) floorServedTotals {
	t.Helper()
	want := r.want()
	return testwait.Until(t, fmt.Sprintf("%s: %s to serve the run's own count %v", what, listener.machineID, want), func() (floorServedTotals, bool) {
		served := r.floorTotalsOf(t, listener.Metrics(t))
		return served, equalTotals(served, want)
	})
}

// read has listener read the consumer list once and requires the run's own count of it.
func (r *floorLive) read(t *testing.T, what string, listener *censusListener) floorServedTotals {
	t.Helper()
	floorListRead(t, listener)
	return r.require(t, what, listener)
}

// requireEpoch fails unless the committed checkpoint starts a nonzero epoch, at want where want is
// set, and holds the run's own count, and each of listeners serves that epoch start and those
// totals from one scrape; it answers the epoch start. listeners[0] holds the count, and is held
// before its fetch while the run reads, so no commit lands between the reads of the checkpoint and
// the scrapes.
func (r *floorLive) requireEpoch(t *testing.T, what string, want time.Time, listeners ...*censusListener) time.Time {
	t.Helper()
	hold, _ := listeners[0].Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	defer listeners[0].Control.Release(t, hold.ID)
	read, state := r.rig.checkpoint(t)
	if state.EpochStartedAt.IsZero() || (!want.IsZero() && !state.EpochStartedAt.Equal(want)) {
		t.Fatalf("%s: checkpoint revision %d starts its epoch at %s, want the nonzero committed epoch %s", what, read.Revision, state.EpochStartedAt, want)
	}
	for value, count := range r.counts {
		requireCounted(t, what, state, value, count.passed, count.uncounted)
	}
	for _, listener := range listeners {
		if got, ok := r.servesEpoch(t, listener, state.EpochStartedAt, r.want()); !ok {
			t.Fatalf("%s: %s from one scrape, want checkpoint revision %d's epoch %s and totals %v", what, got, read.Revision, state.EpochStartedAt, r.want())
		}
	}
	after, _ := r.rig.checkpoint(t)
	if after.Revision != read.Revision || after.Record.Nonce != read.Record.Nonce {
		t.Fatalf("%s: the committed checkpoint changed from revision %d to %d while reading the listeners", what, read.Revision, after.Revision)
	}
	return state.EpochStartedAt
}

// servesEpoch reports whether one scrape of listener serves the epoch start epoch together with
// totals, and what it served.
func (r *floorLive) servesEpoch(t *testing.T, listener *censusListener, epoch time.Time, totals floorServedTotals) (string, bool) {
	t.Helper()
	body := listener.Metrics(t)
	got, served := listenertest.SampleOf(t, body, floorEpochMetric)
	gotTotals := r.floorTotalsOf(t, body)
	return fmt.Sprintf("%s serves epoch %v (served %t) and totals %v", listener.machineID, got, served, gotTotals),
		served && got == float64(epoch.UnixNano())/1e9 && equalTotals(gotTotals, totals)
}

// floorReading reads each of listeners' /metrics once and answers the Design's reading of the floor
// totals: the largest of each total among the listeners that serve the newest epoch start. Beside it,
// across is the largest across every listener, which a reading must not take.
func (r *floorLive) floorReading(t *testing.T, listeners ...*censusListener) (newest, across floorServedTotals) {
	t.Helper()
	type served struct {
		epoch  float64
		totals floorServedTotals
	}
	var all []served
	var latest float64
	for _, listener := range listeners {
		body := listener.Metrics(t)
		epoch, ok := listenertest.SampleOf(t, body, floorEpochMetric)
		if !ok {
			t.Fatalf("%s serves no floor epoch start", listener.machineID)
		}
		all = append(all, served{epoch, r.floorTotalsOf(t, body)})
		latest = max(latest, epoch)
	}
	largest := func(into, totals floorServedTotals) {
		for value, cells := range totals {
			if into[value] == nil {
				into[value] = map[string]float64{}
			}
			for name, n := range cells {
				into[value][name] = max(into[value][name], n)
			}
		}
	}
	newest, across = floorServedTotals{}, floorServedTotals{}
	for _, s := range all {
		largest(across, s.totals)
		if s.epoch == latest {
			largest(newest, s.totals)
		}
	}
	return newest, across
}

// floorListRead has listener's census read the consumer list once, from a list taken after the
// call, and waits until that read and the floor counting at it are done: the census passes
// census-before-fetch after it. The census is held at census-before-fetch first, where no read of
// the list is in flight, and the clock moves there. So the read the release brings due is made
// after the step before the call, and this call's move of the clock owes no read that a step after
// it could count as its own. The pass is awaited from a sequence read once the count rose: a read
// that fails counts nothing and is made again after the next pass, which must not end the wait.
func floorListRead(t *testing.T, listener *censusListener) {
	t.Helper()
	fetch, _ := listener.Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	listener.Control.Advance(t, 5*time.Minute)
	reads, _ := listener.Sample(t, listenertest.CensusListReadsSeries)
	listener.Control.Release(t, fetch.ID)
	testwait.Until(t, "the census of "+listener.machineID+" to read the consumer list once released", func() (float64, bool) {
		got, _ := listener.Sample(t, listenertest.CensusListReadsSeries)
		return got, got > reads
	})
	after := listener.Control.Seq(t)
	listener.Control.Await(t, after, "the census of "+listener.machineID+" to pass census-before-fetch after its read of the consumer list", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
}

// heldAt arms a hold of barrier on listener, moves its list clock so its census reads the consumer
// list, and waits until the floor counting waits at barrier; it answers the hold and the event.
func heldAt(t *testing.T, listener *censusListener, barrier string) (listenertest.Hold, listenertest.Event) {
	t.Helper()
	seq := listener.Control.Seq(t)
	hold := listener.Control.Arm(t, barrier, listenertest.Selector{})
	listener.Control.Advance(t, 5*time.Minute)
	reached := listener.Control.AwaitReached(t, seq, hold)
	if reached.Floor == nil {
		t.Fatalf("%s reached %s with no floor report: %+v", listener.machineID, barrier, reached)
	}
	return hold, reached
}

// takeOver has successor hold the count: the run stores a message no durable matches, and waits
// until successor's census counted it, which its pin gain's read of the consumer list, and the
// floor counting's claim at it, came before.
func (r *floorLive) takeOver(t *testing.T, successor *censusListener) {
	t.Helper()
	from := successor.counted(t)
	r.rig.store(t, floorLivePinSubject)
	testwait.Until(t, "the census of "+successor.machineID+" to take the count", func() (int, bool) {
		counted := successor.counted(t)
		return counted, counted > from
	})
}

// requireHandover fails unless, across a change of counting listener, the total the stopped one
// kept, the survivor's growth over it and the uncounted the run made add up to what the run
// acknowledged, each once: survivor serves kept grown by exactly what the run counted since.
func (r *floorLive) requireHandover(t *testing.T, what string, kept, survivor floorServedTotals, acknowledged map[string]uint64, uncountable map[string]map[string]uint64) {
	t.Helper()
	for value := range r.counts {
		grown := survivor[value]["passed"] - kept[value]["passed"]
		var uncounted float64
		for _, reason := range floorUncountedReasons {
			got := survivor[value][reason] - kept[value][reason]
			if got != float64(uncountable[value][reason]) {
				t.Fatalf("%s: the survivor's %s total for %s grew by %v over the kept %v, want the %d the run made uncountable", what, reason, value, got, kept[value][reason], uncountable[value][reason])
			}
			uncounted += got
		}
		if grown+uncounted != float64(acknowledged[value]+sumOf(uncountable[value])) || grown != float64(acknowledged[value]) {
			t.Fatalf("%s: for %s the kept total %v, the survivor's growth %v and the uncounted %v do not add up to the %d acknowledged and the %v made uncountable",
				what, value, kept[value]["passed"], grown, uncounted, acknowledged[value], uncountable[value])
		}
	}
}

// sumOf is the sum of counts.
func sumOf(counts map[string]uint64) uint64 {
	var n uint64
	for _, count := range counts {
		n += count
	}
	return n
}

// serverPositions is each value's lowest acknowledgement floor among the stream's service
// durables, as the server reports them in one read of the consumer list.
func (r *floorLive) serverPositions(t *testing.T) map[string]uint64 {
	t.Helper()
	list, err := r.wire.consumers.ListConsumers(r.rig.ctx)
	if err != nil {
		t.Fatalf("read the consumer list: %v", err)
	}
	positions := map[string]uint64{}
	for _, info := range list.Consumers {
		if !bus.IsServiceDurable(info) {
			continue
		}
		value := servicedurables.Label(info.Name)
		if floor, ok := positions[value]; !ok || info.AckFloor.Stream < floor {
			positions[value] = info.AckFloor.Stream
		}
	}
	return positions
}

// servedPositions is every position sample listener serves, by value.
func servedPositions(t *testing.T, listener *censusListener) map[string]uint64 {
	t.Helper()
	positions := map[string]uint64{}
	for line := range strings.Lines(listener.Metrics(t)) {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), floorPositionMetric+`{durable="`)
		if !ok {
			continue
		}
		value, _, _ := strings.Cut(rest, `"`)
		got, _ := listenertest.SampleOf(t, line, floorPositionSeries(value))
		positions[value] = uint64(got)
	}
	return positions
}

func TestTheMessagesAFloorPassedAreCountedOnceAcrossAChangeOfCounter(t *testing.T) {
	t.Parallel()
	server, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", floorLivePayload), []string{"-js"}, true)
	// No session consumer sweep may pass during the run (reapWiringSweepInterval): the fixture's
	// session consumer is one of a session the registry never holds, so a sweep reads it as gone,
	// and its delete stores a resume record on the notification stream, a message the census is
	// pinned to deliver, which ends the quiet the gap below waits on.
	env := []string{config.StreamCensusListIntervalEnvVar + "=2s", "ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=" + reapWiringSweepInterval(t).String()}
	a := startCensusListener(t, uri, "floor-a", env...)
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	rig := &floorCountRig{ctx: wire.ctx, url: uri, js: wire.js, stream: wire.stream, admin: wire.admin}
	run := &floorLive{rig: rig, wire: wire, counts: map[string]*floorCount{}}
	run.durables(t)
	wake, other := run.count(floorWakeValue), run.count(metrics.Other)
	b := startCensusListener(t, uri, "floor-b", env...)
	holder, second := censusHolderOf(t, wire, a, b)
	began := time.Now()
	step := func(name string) { t.Logf("%s at %s", name, time.Since(began).Round(time.Millisecond)) }
	step("both listeners run")

	// The baseline, before any measured acknowledgement: every total at 0, in a checkpoint of
	// chunks. Each step below stores what the next step acknowledges before the read that ends
	// it, so that read is the read of the consumer list the next step's acknowledgements follow.
	var matching []uint64
	for range 3 {
		matching = append(matching, rig.store(t, floorWakeSubject))
		rig.store(t, floorOtherSubject)
	}
	run.read(t, "the baseline", holder)
	requireChunked(t, rig, uri)
	epochStart := run.requireEpoch(t, "the baseline", time.Time{}, holder)

	// The first matching message held, the later ones acknowledged, then the held one: matching
	// messages interleaved with others the filter does not match.
	run.wake.take(t, matching[0])
	run.wake.acked(t, matching[1:]...)
	run.read(t, "with the first matching message held", holder)
	run.wake.acked(t, matching[0])
	run.wake.awaitFloor(t, matching[2])
	wake.passed += 3
	recreated := rig.storeN(t, floorWakeSubject, 3)
	run.read(t, "once the held message was acknowledged", holder)
	step("the held message")

	// Messages acknowledged after a read, then the durable deleted and made again to start after
	// them, before the next read: they count as recreated.
	run.wake.acked(t, recreated[0], recreated[1])
	run.wake.remade(t, recreated[1]+1)
	wake.uncounted[floorUncountedRecreated] += 2
	later := rig.store(t, floorWakeSubject)
	run.read(t, "after the durable was made again", holder)
	step("the recreation while counting")

	// A matching message removed from the stream before the floor passes it counts as unread.
	rig.deleted(t, recreated[2])
	wake.uncounted[floorUncountedUnread]++
	run.wake.acked(t, later)
	run.wake.awaitFloor(t, later)
	wake.passed++
	unlisted := rig.storeN(t, floorLiveUnlistedSubject, 3)
	run.read(t, "once the floor passed the removed message", holder)

	// The unlisted durable's messages count under other.
	run.unlisted.acked(t, unlisted...)
	run.unlisted.awaitFloor(t, unlisted[2])
	other.passed += 3
	batch := rig.storeN(t, floorWakeSubject, 2)
	kept := run.read(t, "once the unlisted durable's floor passed its messages", holder)
	step("the removal and the unlisted durable")

	// F12: the counting listener commits a read that holds a batch and is killed after the
	// commit, before it publishes: the successor serves the batch from the checkpoint.
	run.wake.acked(t, batch...)
	run.wake.awaitFloor(t, batch[1])
	_, reached := heldAt(t, holder, listenertest.BarrierFloorAfterCommitBeforePublish)
	read, state := rig.checkpoint(t)
	if read.Record.Nonce != reached.Floor.Nonce || read.Revision != reached.Floor.Revision {
		t.Fatalf("F12: the checkpoint is %s at revision %d, want the commit the holder reported, %+v", read.Record.Nonce, read.Revision, *reached.Floor)
	}
	if created := state.Durables[floorWake].Created; !created.Equal(run.wake.consumer.CachedInfo().Created) {
		t.Fatalf("F12: the checkpoint keeps %s's Created as %s, want its generation's %s", floorWake, created, run.wake.consumer.CachedInfo().Created)
	}
	if state.FloorPassed[floorWakeValue] != wake.passed+2 {
		t.Fatalf("F12: the committed checkpoint counts %d floor passed for %s, want the %d acknowledged, the batch included", state.FloorPassed[floorWakeValue], floorWakeValue, wake.passed+2)
	}
	run.require(t, "F12: at the stop point, after the commit and before its publication", holder)
	wake.passed += 2
	holder.Killed(t)
	run.takeOver(t, second)
	survivor := run.require(t, "F12: after the successor took over", second)
	run.requireHandover(t, "F12", kept, survivor, map[string]uint64{floorWakeValue: 2}, nil)
	run.requireEpoch(t, "F12: after takeover", epochStart, second)

	// F13: the counting listener publishes a commit and is killed: the successor counts later
	// acknowledgements and never the batch again.
	again := startCensusListener(t, uri, "floor-a", env...)
	holder = second

	// F15: while both listeners run and both serve nonzero totals, the largest value across them
	// is the run's own count and their sum exceeds it.
	fromHolder, fromAgain := run.require(t, "F15: beside the listener started again", holder), run.awaitServed(t, "F15: beside the holder", again)
	for value, totals := range run.want() {
		for kind, want := range totals {
			if want == 0 {
				continue
			}
			x, y := fromHolder[value][kind], fromAgain[value][kind]
			if max(x, y) != want || x+y <= want {
				t.Fatalf("F15: the listeners serve %v and %v of %s %s, want the largest %v and a sum past it", x, y, value, kind, want)
			}
		}
	}
	run.requireEpoch(t, "F15: both listeners from one checkpoint", epochStart, holder, again)

	// An ordinary restart deletes nothing: the listener started again serves the same epoch start,
	// and it is the one that takes the count at F13.
	again.Stopped(t)
	again = startCensusListener(t, uri, "floor-a", env...)
	run.awaitServed(t, "after the ordinary restart", again)
	run.requireEpoch(t, "after the ordinary restart", epochStart, holder, again)
	step("F12 and F15")
	batch = rig.storeN(t, floorWakeSubject, 2)
	run.wake.acked(t, batch...)
	run.wake.awaitFloor(t, batch[1])
	wake.passed += 2
	heldAt(t, holder, listenertest.BarrierFloorAfterPublish)
	kept = run.require(t, "F13: at floor-after-publish", holder)
	holder.Killed(t)
	run.takeOver(t, again)
	holder = again
	more := rig.store(t, floorWakeSubject)
	unseen := rig.storeN(t, floorWakeSubject, 3)
	run.wake.acked(t, more)
	run.wake.awaitFloor(t, more)
	wake.passed++
	survivor = run.read(t, "F13: after the successor counted one more", holder)
	run.requireHandover(t, "F13", kept, survivor, map[string]uint64{floorWakeValue: 1}, nil)
	run.requireEpoch(t, "F13: after takeover", epochStart, holder)
	step("F13")

	// F11: the durable made again while no listener counts. The checkpoint holds its generation,
	// committed by the read that ended F13; the next listener is held behind a closed gate, the
	// counting one stops, the run acknowledges on the old durable and makes it again after them,
	// and only then opens the gate.
	kept = survivor
	if _, state := rig.checkpoint(t); !state.Durables[floorWake].Created.Equal(run.wake.consumer.CachedInfo().Created) {
		t.Fatalf("F11: the checkpoint keeps %s's Created as %s, want the old generation's %s", floorWake, state.Durables[floorWake].Created, run.wake.consumer.CachedInfo().Created)
	}
	gate := testnats.StartGate(t, server)
	gate.Close()
	relay := testnats.StartReplyHoldRelay(t, gate.URL(), testnats.KVSubject(bus.CensusBucket, censusstate.FloorKey))
	passing := passAnswers(t, relay)
	late := startGatedCensusListener(t, relay.URL(), "floor-b", env...)
	holder.Stopped(t)
	run.wake.acked(t, unseen...)
	run.wake.awaitFloor(t, unseen[2])
	run.wake.remade(t, unseen[2]+1)
	wake.uncounted[floorUncountedRecreated] += 3
	gate.Open()
	late.WaitForOutput(t, readyLine)
	run.takeOver(t, late)
	holder = late
	survivor = run.require(t, "F11: after the listener behind the gate took over", holder)
	run.requireHandover(t, "F11", kept, survivor, nil, map[string]map[string]uint64{floorWakeValue: {floorUncountedRecreated: 3}})
	run.requireEpoch(t, "F11: after takeover", epochStart, holder)
	step("F11")
	batch = rig.storeN(t, floorWakeSubject, 2)
	run.wake.acked(t, batch...)
	run.wake.awaitFloor(t, batch[1])
	wake.passed += 2
	refused := rig.store(t, floorWakeSubject)
	run.read(t, "F11: once the new holder's floor passed more", holder)

	// F14: a commit refused by the test's write of the checkpoint keeps the served totals, and
	// the retry counts the batch once.
	run.wake.acked(t, refused)
	run.wake.awaitFloor(t, refused)
	hold, _ := heldAt(t, holder, listenertest.BarrierFloorBeforeCommit)
	before := run.require(t, "F14: before the refused commit", holder)
	kv, err := rig.js.KeyValue(rig.ctx, bus.CensusBucket)
	if err != nil {
		t.Fatalf("open the census bucket: %v", err)
	}
	head, err := kv.Get(rig.ctx, censusstate.FloorKey)
	if err != nil {
		t.Fatalf("read the checkpoint's head: %v", err)
	}
	if _, err := kv.Put(rig.ctx, censusstate.FloorKey, head.Value()); err != nil {
		t.Fatalf("write the checkpoint's head again: %v", err)
	}
	seq := holder.Control.Seq(t)
	holder.Control.Release(t, hold.ID)
	holder.Control.Await(t, seq, "the holder to pass census-before-fetch after the refused commit", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	for _, event := range holder.Control.Events(t, seq) {
		if event.Barrier == listenertest.BarrierFloorAfterPublish {
			t.Fatalf("F14: the refused commit was published: %+v", event)
		}
	}
	if served := run.floorTotalsOf(t, holder.Metrics(t)); !equalTotals(served, before) {
		t.Fatalf("F14: after the refused commit %s serves %v, want the totals it served, %v", holder.machineID, served, before)
	}
	wake.passed++
	uncertain := rig.store(t, floorWakeSubject)
	run.read(t, "F14: after the refused commit's retry", holder)
	step("F14, the refused commit")

	// F14: a commit whose answer is lost lands; the run confirms it from its own connection and
	// drops the answer, and the holder settles it by its nonce, adding nothing again.
	run.wake.acked(t, uncertain)
	run.wake.awaitFloor(t, uncertain)
	wake.passed++
	hold, _ = heldAt(t, holder, listenertest.BarrierFloorBeforeCommit)
	passing.stop()
	seq = holder.Control.Seq(t)
	holder.Control.Release(t, hold.ID)
	testwait.Eventually(t, "the relay to hold the answer of the holder's commit", relay.Held)
	read, state = rig.checkpoint(t)
	if state.FloorPassed[floorWakeValue] != wake.passed {
		t.Fatalf("F14: the checkpoint whose answer is held counts %d floor passed, want %d", state.FloorPassed[floorWakeValue], wake.passed)
	}
	relay.Drop()
	holder.Control.Await(t, seq, "the holder to publish the commit it read back by its nonce", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierFloorAfterPublish && event.Floor != nil && event.Floor.Nonce == read.Record.Nonce
	})
	passAnswers(t, relay)
	run.require(t, "F14: once the commit was read back", holder)
	// The holder's census was held past its PinnedTTL in the commit whose answer was lost, so the
	// server unpinned it: a message stored now pins it again, and the floor counting's claim at
	// that pin gain adds nothing again.
	run.takeOver(t, holder)
	run.require(t, "F14: once the holder held the count again", holder)
	step("F14, the lost answer")

	// The position: each value's lowest floor as the server reports it, under listener the lower
	// of the two listeners' durables, and no session consumer or census durable among them.
	t.Logf("positions: %s", run.requirePositions(t, holder))
	listeners := []uint64{run.positionOf(t, bus.ListenerDurable("floor-a")), run.positionOf(t, bus.ListenerDurable("floor-b"))}
	if got := servedPositions(t, holder)["listener"]; got != slices.Min(listeners) {
		t.Fatalf("the holder serves the listener position %d, want the lower floor of the two listeners' durables %v", got, listeners)
	}
	if got := servedPositions(t, holder)[metrics.Other]; got != run.positionOf(t, floorUnlisted) {
		t.Fatalf("the holder serves the other position %d, want the unlisted durable's floor %d: no session consumer or census durable among it", got, run.positionOf(t, floorUnlisted))
	}
	run.require(t, "after the positions", holder)
	step("the positions")

	// The move: the census's pin moves from the holder to a listener started beside it while both
	// run. The holder waits before its fetch while the run clears the durable's pin, as a move of
	// its leader does, and the other listener gains the pin with the next stored message; the
	// released holder's fetch is then answered 423, a loss of its hold. From that loss on the former
	// holder serves no position sample, before any read of the consumer list of its own, and the
	// committed totals still, while the new holder serves the server's positions. The two then
	// trade places for the gap.
	standby := startCensusListener(t, uri, "floor-a", env...)
	const lostAtFetch = "answered that it no longer pins"
	lostBefore := strings.Count(holder.Output.Lines(lostAtFetch), "\n")
	fetch, _ := holder.Control.HeldAt(t, listenertest.BarrierCensusBeforeFetch)
	run.wire.unpinned(t)
	run.takeOver(t, standby)
	seq = holder.Control.Seq(t)
	holder.Control.Release(t, fetch.ID)
	holder.Control.Await(t, seq, "the former holder to pull again once the pin moved", func(event listenertest.Event) bool {
		return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
	})
	testwait.Until(t, "the former holder "+holder.machineID+" to log the loss of its hold at its fetch", func() (int, bool) {
		lost := strings.Count(holder.Output.Lines(lostAtFetch), "\n")
		return lost, lost == lostBefore+1
	})
	if served := servedPositions(t, holder); len(served) != 0 {
		t.Fatalf("the move: the former holder %s still serves the positions %v after the pin moved to %s, which serves %v", holder.machineID, served, standby.machineID, servedPositions(t, standby))
	}
	run.require(t, "the move: the former holder", holder)
	t.Logf("the move: %s", run.requirePositions(t, standby))
	run.require(t, "the move: the new holder", standby)
	holder, standby = standby, holder
	run.requireEpoch(t, "the move: both listeners from one checkpoint", epochStart, holder, standby)
	step("the move")

	// The gap: the holder stops on a quiet stream and its pin lapses, and the server pins no
	// other listener until a message is stored. While no listener holds the pin the standby, the
	// holder before the move, serves no position sample, and the committed totals alone; once the
	// next stored message pins it, its reads count the floors that passed in the gap, each message
	// once, over as many reads as the counting takes to reach the stream's last sequence.
	between := rig.storeN(t, floorWakeSubject, 2)
	run.wire.caughtUp(t)
	kept = run.read(t, "the gap: before the holder stops", holder)
	// The gap's premise: the fixture's session consumer is still on the stream, so no session
	// consumer sweep deleted it and stored a resume record the census would be pinned to deliver.
	if _, err := run.wire.consumers.Info(run.wire.ctx, floorLiveSession); errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the gap: the session consumer of %s is gone before the holder stops: a session consumer sweep took it and stored a resume record, so the gap's stream is not quiet", floorLiveSession)
	} else if err != nil {
		t.Fatalf("the gap: read the session consumer of %s: %v", floorLiveSession, err)
	}
	holder.Killed(t)
	// reading is the pin wait's last whole reading, which a failed read names beside its error:
	// the wait reads once more at its give-up moment, under the wire's testwait.Context, whose
	// deadline is that moment, so that read fails and would otherwise name its error alone and
	// not where the census durable stood (listenertest.CensusCaughtUp).
	reading := "none"
	testwait.Until(t, "the census durable's pin to lapse on the quiet stream", func() (string, bool) {
		info, err := run.wire.consumers.CensusInfo(run.wire.ctx)
		if err != nil {
			return fmt.Sprintf("read the census durable's info: %v; the last whole reading: %s", err, reading), false
		}
		reading = fmt.Sprintf("pin id %q, delivered stream sequence %d, %d pending and %d unacknowledged", info.PinnedClientID, info.Delivered, info.NumPending, info.NumAckPending)
		return reading, info.PinnedClientID == ""
	})
	run.wake.acked(t, between...)
	run.wake.awaitFloor(t, between[1])
	floorListRead(t, standby)
	if served := servedPositions(t, standby); len(served) != 0 {
		t.Fatalf("the gap: %s, which the census does not pin, serves the positions %v, want none", standby.machineID, served)
	}
	if served := run.floorTotalsOf(t, standby.Metrics(t)); !equalTotals(served, kept) {
		t.Fatalf("the gap: %s serves the floor totals %v while no listener holds the pin, want the committed %v", standby.machineID, served, kept)
	}
	wake.passed += 2
	run.takeOver(t, standby)
	holder = standby
	info, err := rig.stream.Info(rig.ctx)
	if err != nil {
		t.Fatalf("read the stream's info: %v", err)
	}
	reads := 0
	testwait.Until(t, "the new holder's reads to reach the stream's last sequence", func() (uint64, bool) {
		floorListRead(t, holder)
		reads++
		_, state := rig.checkpoint(t)
		return state.ReadFrontier, state.ReadFrontier >= info.State.LastSeq
	})
	run.require(t, fmt.Sprintf("the gap: once %d reads of the new holder reached the stream's last sequence %d", reads, info.State.LastSeq), holder)
	run.read(t, "the gap: at a later read", holder)
	run.requirePositions(t, holder)
	run.requireEpoch(t, "the gap: after takeover", epochStart, holder)
	step("the gap")

	// Two epochs at once: a listener started beside the holder is held before its census store
	// takes a record of the floor checkpoint (floor-before-heard), the checkpoint is deleted while
	// both run, and the holder commits a new epoch. Each listener serves an epoch start with the
	// totals of the one checkpoint it holds: the holder the new epoch's, the held listener the old
	// epoch's, until its release.
	beside := startCensusListener(t, uri, "floor-a", env...)
	run.awaitServed(t, "two epochs: beside the holder", beside)
	run.requireEpoch(t, "two epochs: before the deletion", epochStart, holder, beside)
	oldCheckpoint, _ := rig.checkpoint(t)
	oldTotals := run.want()
	seq = beside.Control.Seq(t)
	heard := beside.Control.Arm(t, listenertest.BarrierFloorBeforeHeard, listenertest.Selector{})
	released := false
	t.Cleanup(func() {
		if _, exited := beside.ExitCode(); !released && !exited {
			beside.Control.Release(t, heard.ID)
		}
	})
	if err := kv.Delete(rig.ctx, censusstate.FloorKey); err != nil {
		t.Fatalf("two epochs: delete the floor checkpoint while both listeners run: %v", err)
	}
	if reached := beside.Control.AwaitReached(t, seq, heard); reached.Floor == nil || reached.Floor.Revision <= oldCheckpoint.Revision {
		t.Fatalf("two epochs: %s's census store was held at %+v, want the deletion after the checkpoint's revision %d", beside.machineID, reached.Floor, oldCheckpoint.Revision)
	}
	for _, count := range run.counts {
		count.passed = 0
		clear(count.uncounted)
	}
	// The holder's first read after the deletion finds its commit refused and the key empty; a
	// later read commits the new epoch.
	testwait.Until(t, "two epochs: the holder to commit a new epoch over the deleted checkpoint", func() (string, bool) {
		floorListRead(t, holder)
		read, err := rig.admin.ReadFloor(rig.ctx)
		return fmt.Sprintf("revision %d, a checkpoint %t (%v)", read.Revision, read.Record != nil, err), err == nil && read.Record != nil
	})
	waking := rig.storeN(t, floorWakeSubject, 2)
	run.wake.acked(t, waking...)
	run.wake.awaitFloor(t, waking[1])
	wake.passed += 2
	run.read(t, "two epochs: the holder counts in the new epoch", holder)
	newEpoch := run.requireEpoch(t, "two epochs: the holder", time.Time{}, holder)
	if !newEpoch.After(epochStart) {
		t.Fatalf("two epochs: the holder's new epoch %s is not newer than %s", newEpoch, epochStart)
	}
	if got, ok := run.servesEpoch(t, beside, epochStart, oldTotals); !ok {
		t.Fatalf("two epochs: held before the deletion, %s from one scrape, want the old epoch %s and its totals %v", got, epochStart, oldTotals)
	}
	if newest, across := run.floorReading(t, holder, beside); !equalTotals(newest, run.want()) || !equalTotals(across, oldTotals) {
		t.Fatalf("two epochs: the reading takes %v among the newest epoch's listeners and %v across both, want the new epoch's %v and, across both, the old epoch's larger %v", newest, across, run.want(), oldTotals)
	}
	beside.Control.Release(t, heard.ID)
	released = true
	want := run.want()
	testwait.Until(t, "two epochs: the released listener to serve the new epoch and its totals", func() (string, bool) {
		return run.servesEpoch(t, beside, newEpoch, want)
	})
	run.requireEpoch(t, "two epochs: both listeners in the new epoch", newEpoch, holder, beside)
	epochStart = newEpoch
	step("two epochs at once")

	// The lost checkpoint: with every listener stopped, the floor checkpoint is deleted. The
	// listener started next commits a new epoch, whose start is newer and whose totals count only
	// what the run acknowledges after that epoch's baseline.
	beside.Stopped(t)
	holder.Stopped(t)
	if err := kv.Delete(rig.ctx, censusstate.FloorKey); err != nil {
		t.Fatalf("delete the floor checkpoint while every listener is stopped: %v", err)
	}
	for _, count := range run.counts {
		count.passed = 0
		clear(count.uncounted)
	}
	holder = startCensusListener(t, uri, "floor-a", env...)
	run.takeOver(t, holder)
	run.read(t, "the baseline after checkpoint deletion", holder)
	resetEpoch := run.requireEpoch(t, "the baseline after checkpoint deletion", time.Time{}, holder)
	if !resetEpoch.After(epochStart) {
		t.Fatalf("checkpoint deletion: the restarted epoch %s is not newer than %s", resetEpoch, epochStart)
	}
	countResetBatch := func(what string, wakeN, otherN int) {
		t.Helper()
		waking := rig.storeN(t, floorWakeSubject, wakeN)
		others := rig.storeN(t, floorLiveUnlistedSubject, otherN)
		run.wake.acked(t, waking...)
		run.wake.awaitFloor(t, waking[len(waking)-1])
		run.unlisted.acked(t, others...)
		run.unlisted.awaitFloor(t, others[len(others)-1])
		wake.passed += uint64(wakeN)
		other.passed += uint64(otherN)
		run.read(t, what, holder)
		run.requireEpoch(t, what, resetEpoch, holder)
	}
	countResetBatch("after checkpoint deletion: only the new batch", 2, 3)
	step("the lost floor checkpoint")

	// The replaced stream: with every listener stopped, the notification stream is deleted and made
	// again under a new identity, read as the listener reads it (bus.StreamIDMetadataKey), while the
	// old stream's floor checkpoint stays. The durables went with the old stream, so the run makes
	// them again, with new consumer handles.
	holder.Stopped(t)
	retained, _ := rig.checkpoint(t)
	oldStream, err := wire.consumers.StreamID(rig.ctx)
	if err != nil || oldStream == "" || retained.Record.Stream != oldStream {
		t.Fatalf("before stream replacement: identity %q (%v), checkpoint stream %q; want the old stream's checkpoint retained", oldStream, err, retained.Record.Stream)
	}
	if err := rig.js.DeleteStream(rig.ctx, bus.Stream); err != nil {
		t.Fatalf("delete the notification stream while every listener is stopped: %v", err)
	}
	owner, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatalf("create the replacement notification stream: %v", err)
	}
	t.Cleanup(owner.Close)
	newStream, err := wire.consumers.StreamID(rig.ctx)
	if err != nil || newStream == "" || newStream == oldStream {
		t.Fatalf("the replacement notification stream has identity %q (%v), want a new nonempty identity other than %q", newStream, err, oldStream)
	}
	if still, _ := rig.checkpoint(t); still.Revision != retained.Revision || still.Record.Nonce != retained.Record.Nonce || still.Record.Stream != oldStream {
		t.Fatalf("after the stream's replacement the floor checkpoint is revision %d of the stream %q, want the retained revision %d of %q", still.Revision, still.Record.Stream, retained.Revision, oldStream)
	}
	run.durables(t)
	for _, count := range run.counts {
		count.passed = 0
		clear(count.uncounted)
	}
	holder = startCensusListener(t, uri, "floor-a", env...)
	run.takeOver(t, holder)
	run.read(t, "the baseline on the replacement stream", holder)
	replacementEpoch := run.requireEpoch(t, "the baseline on the replacement stream", time.Time{}, holder)
	if !replacementEpoch.After(resetEpoch) {
		t.Fatalf("stream replacement: the restarted epoch %s is not newer than %s", replacementEpoch, resetEpoch)
	}
	if read, _ := rig.checkpoint(t); read.Record.Stream != newStream {
		t.Fatalf("the replacement stream's floor checkpoint names %q, want the new identity %q", read.Record.Stream, newStream)
	}
	resetEpoch = replacementEpoch
	countResetBatch("on the replacement stream: only the new batch", 3, 2)
	step("the replacement notification stream")

	// The final restart deletes nothing: the epoch start and its totals stay.
	holder.Stopped(t)
	holder = startCensusListener(t, uri, "floor-a", env...)
	run.takeOver(t, holder)
	run.read(t, "the final restart without deleting state", holder)
	run.requireEpoch(t, "the final restart retains the epoch and its totals", replacementEpoch, holder)
	step("the final restart")
}

// requirePositions waits until listener, after a read of the consumer list, serves each value's
// lowest floor as the server reports it before and after that read, and answers what it served.
func (r *floorLive) requirePositions(t *testing.T, listener *censusListener) string {
	t.Helper()
	return testwait.Until(t, listener.machineID+" to serve the server's floors after a read of the list", func() (string, bool) {
		from := r.serverPositions(t)
		floorListRead(t, listener)
		served, to := servedPositions(t, listener), r.serverPositions(t)
		return fmt.Sprintf("served %v, server %v then %v", served, from, to), maps.Equal(from, to) && maps.Equal(served, to)
	})
}

// startGatedCensusListener starts a listener process of the census build as machineID against the
// NATS at uri, which a closed gate holds shut: it waits for its control server alone, and the run
// waits for it to be ready once it opens the gate. It starts on the server as the run's earlier
// listeners' starts provisioned it, since no provisioning connection passes the closed gate.
func startGatedCensusListener(t *testing.T, uri, machineID string, env ...string) *censusListener {
	t.Helper()
	started := listenertest.Start(t, listenertest.Options{Binary: censusListenerBinary(t), NATSURL: uri, MachineID: machineID, Token: listenerTestToken, Observe: true, Env: env, Unprovisioned: true})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", machineID, started.Output.String())
		}
	})
	return &censusListener{Listener: started, machineID: machineID}
}

// positionOf is the acknowledgement floor the server reports for the consumer name.
func (r *floorLive) positionOf(t *testing.T, name string) uint64 {
	t.Helper()
	list, err := r.wire.consumers.ListConsumers(r.rig.ctx)
	if err != nil {
		t.Fatalf("read the consumer list: %v", err)
	}
	for _, info := range list.Consumers {
		if info.Name == name {
			return info.AckFloor.Stream
		}
	}
	t.Fatalf("the consumer list holds no %s", name)
	return 0
}
