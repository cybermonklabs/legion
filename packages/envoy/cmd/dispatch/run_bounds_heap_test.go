//go:build memory && testhooks

package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The bounds and the seed of c26.
const (
	// heapRise is the most the server's live heap outside the document rooms may rise above its
	// level before the runs, and heapSettleShare the most it may differ from that level once the
	// rooms have closed.
	heapRise        = 1 << 30
	heapSettleShare = 0.05
	// heapRoster is production's roster: GET /api/v1/people listed 15 people on 2026-12-29.
	heapRoster = 15
	// heapIssues is the issues of the project the runs list: production's largest project
	// numbers its issues past 5,700, and a run lists at most 5,000 (goingagent's issuesMax).
	heapIssues = 6000
	// heapComments is the comments of each issue whose spec and comments a run reads. No figure
	// of production's is recorded; a run reads the newest 50.
	heapComments = 1000
	// heapEvents is the events of each issue a run names, a page of which the test reads while
	// the runs work. No figure of production's is recorded; a read pages at most 200.
	heapEvents = 1000
	// heapSpec is the length of each run's spec: its read answers it whole within the 1 MiB a
	// read of the planner may carry (agentwire.CallBodyLimit).
	heapSpec = 1_000_000
	// heapEditPause is the pause between two edits of one spec while the runs work.
	heapEditPause = 250 * time.Millisecond
	// heapWatch is how often the load asks the server for a heap profile after a collection.
	heapWatch = 500 * time.Millisecond
	// heapDecisionDelay is how long the fake model holds each decision of the measured round
	// before the barrier: without it the round ends within one pass of the edits.
	heapDecisionDelay = 250 * time.Millisecond
)

// heapControlEnv, set to a number of rows, runs c26's negative control: the roster holds that
// many people, and each run's read of it (GET /api/v2/users, which loads every row) is to take
// the server's heap past the bound. The control's mutant raises the read's page (Work.People's
// page and the route's largest page) with CallBodyLimit and the agent wire's limits, because the
// planner reads the roster in pages of 200, so a larger CallBodyLimit alone no longer makes one
// read carry the whole roster.
const heapControlEnv = "RUN_BOUNDS_TEST_ROSTER_ROWS"

// heapPeak is the most the server's live heap outside the rooms reached while the runs worked,
// read two ways: each collection the load asked for, whose heap profile parts the rooms from the
// rest; and each collection the server's trace reports (GODEBUG=gctrace=1), less the smaller of
// the rooms' parts of the profiles before and after it.
type heapPeak struct {
	outside, rooms   int64
	how, roomsTop    string
	profiles, traces int
}

func (p *heapPeak) see(outside, rooms int64, how, roomsTop string) {
	if outside > p.outside {
		p.outside, p.how = outside, how
	}
	if rooms > p.rooms {
		p.rooms, p.roomsTop = rooms, roomsTop
	}
}

// watchHeap reads the server's heap every heapWatch until stop is closed (heapPeak).
func (s *runServer) watchHeap(stop <-chan struct{}) (heapPeak, error) {
	var peak heapPeak
	ticker := time.NewTicker(heapWatch)
	defer ticker.Stop()
	offset := s.output.Len()
	lastRooms := int64(-1)
	for {
		heap, err := s.profileHeap(true)
		if err != nil {
			return peak, err
		}
		peak.profiles++
		peak.see(heap.total-heap.rooms, heap.rooms, "a heap profile after a collection", heap.roomsTop)
		window := s.outputFrom(offset)
		offset += len(window)
		cycles, err := collections(window)
		if err != nil {
			return peak, err
		}
		rooms := heap.rooms
		if lastRooms >= 0 {
			rooms = min(rooms, lastRooms)
		}
		for _, cycle := range cycles {
			peak.traces++
			peak.see(cycle.live-rooms, 0, fmt.Sprintf("collection %d of the server's trace", cycle.number), "")
		}
		lastRooms = heap.rooms
		select {
		case <-stop:
			return peak, nil
		case <-ticker.C:
		}
	}
}

// fillReadCache copies the first target's spec until the copies weigh more than the document
// read cache's budget, the one the server's memory limit gives it, and reads each copy's text,
// which puts it in the cache, until the cache is within two entries of its budget, as
// production's is (c26 fills the caches first).
func (s *runServer) fillReadCache(t *testing.T) docs.ReadCacheFigures {
	t.Helper()
	weight, err := docs.DocumentReadWeightForTest(s.spec())
	if err != nil {
		t.Fatalf("weigh the spec: %v", err)
	}
	empty, err := s.vars()
	if err != nil {
		t.Fatal(err)
	}
	copies := int(empty.ReadCache.Budget/weight) + 3
	update, err := docs.SeededUpdateForTest(s.spec())
	if err != nil {
		t.Fatalf("encode the spec: %v", err)
	}
	ids := storeColdReadCopies(t, s.memory, update, copies)
	var reads sync.WaitGroup
	failures := make([]error, copies)
	slots := make(chan struct{}, 4)
	for index, id := range ids {
		reads.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			failures[index] = s.tryGet("/api/v1/artifacts/" + id + "/text")
		})
	}
	reads.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	figures, err := s.vars()
	if err != nil {
		t.Fatal(err)
	}
	held := figures.ReadCache
	if held.Entries == 0 || held.Bytes <= held.Budget-2*(held.Bytes/int64(held.Entries)) {
		t.Fatalf("after %d reads of copies weighing %d MiB the read cache holds %d entries of %d MiB, want within two entries of its %d MiB budget",
			copies, weight>>20, held.Entries, held.Bytes>>20, held.Budget>>20)
	}
	return held
}

// TestTheServerHeapWithEveryRunPlaceInUse: the server's memory for the planner's runs has the
// bound a load test measures (check c26, in its form of version 85). The server holds as many
// rows as production of each kind the runs read (the constants above say how many and why), and
// its document read cache is full (fillReadCache); a round of runs like the measured one fills
// every other cache the runs fill. Then 4 Deep runs of 4 people fill every run place of the
// server, the fake model holding each decision until all 4 ask it, so they read at once: the
// roster, the named issue, the project's labels, its issue listing (5,000 issues in 25 pages), a
// search, and the named issue's spec of 1 MB and its newest comments. While they work the test
// edits each run's spec and reads a page of 200 of the 1,000 events of each named issue, each
// every 250 ms: the planner reads no events, so the test reads them beside the runs. The
// server's live heap outside the document rooms (ygo's code and the docs package's room code,
// which dispatch://INFRA-179 bounds) stays under 1 GiB above its level at rest before the runs,
// and at rest once the rooms have closed comes back to within 5% of that level.
func TestTheServerHeapWithEveryRunPlaceInUse(t *testing.T) { //nolint:paralleltest // it measures one server's heap, so it runs with no other test beside it
	roster := heapRoster
	if rows := os.Getenv(heapControlEnv); rows != "" {
		parsed, err := strconv.Atoi(rows)
		if err != nil {
			t.Fatalf("%s=%q: %v", heapControlEnv, rows, err)
		}
		roster = parsed
		t.Logf("c26 negative control: the roster holds %d people", roster)
	}
	s := startRunServer(t, runSeed{issues: heapIssues, targets: runBoundsPlaces, spec: heapSpec, comments: heapComments, roster: roster,
		events: heapEvents}, "GODEBUG=gctrace=1")
	cache := s.fillReadCache(t)
	s.model.set(0, runBoundsPlaces)
	if err := s.round(t, nil); err != nil {
		if roster == heapRoster {
			t.Fatalf("the round that fills the caches: %v\n%s", err, s.outputTail())
		}
		t.Logf("c26 negative control: the round that fills the caches: %v", err)
	}
	before := s.rest(t)

	s.model.set(heapDecisionDelay, runBoundsPlaces)
	var peak heapPeak
	var watchErr, editErr, eventsErr error
	eventReads := 0
	roundErr := s.round(t, func(stop <-chan struct{}) {
		var beside sync.WaitGroup
		beside.Go(func() { peak, watchErr = s.watchHeap(stop) })
		beside.Go(func() {
			ticker := time.NewTicker(heapEditPause)
			defer ticker.Stop()
			for {
				for _, target := range s.targets {
					read, err := s.readEvents(target.Key)
					if err == nil && read != runBoundsEventPage {
						err = fmt.Errorf("a read of the events of %s paged %d, want %d of its %d", target.Key, read, runBoundsEventPage, heapEvents)
					}
					if err != nil {
						eventsErr = err
						return
					}
					eventReads++
				}
				select {
				case <-stop:
					return
				case <-ticker.C:
				}
			}
		})
		beside.Go(func() {
			ticker := time.NewTicker(heapEditPause)
			defer ticker.Stop()
			for {
				for _, target := range s.targets {
					if editErr = s.edit(target); editErr != nil {
						return
					}
				}
				select {
				case <-stop:
					return
				case <-ticker.C:
				}
			}
		})
		beside.Wait()
	})
	rounds := s.model.heldRounds()
	if watchErr != nil {
		t.Fatal(watchErr)
	}
	after := s.rest(t)
	edits := 0
	for _, n := range s.edits {
		edits += n
	}
	t.Logf("c26: roster %d people, %d issues, read cache %d entries of %d MiB (budget %d MiB)",
		roster, heapIssues, cache.Entries, cache.Bytes>>20, cache.Budget>>20)
	t.Logf("c26: at rest before: %d MiB live outside the rooms (%d MiB live, rooms %d MiB)", before.outside>>20, before.live>>20, before.rooms>>20)
	t.Logf("c26: while the runs worked: %d MiB live outside the rooms at the most, %d MiB above before, read from %s; rooms at most %d MiB (%s); %d profiles, %d traced collections; %d edits; %d reads of a page of events; the fake model held decision rounds of %v",
		peak.outside>>20, (peak.outside-before.outside)>>20, peak.how, peak.rooms>>20, peak.roomsTop, peak.profiles, peak.traces, edits, eventReads, rounds)
	t.Logf("c26: at rest after: %d MiB live outside the rooms (%d MiB live, rooms %d MiB), %+.1f%% of before",
		after.outside>>20, after.live>>20, after.rooms>>20, 100*float64(after.outside-before.outside)/float64(before.outside))

	if rise := peak.outside - before.outside; rise >= heapRise {
		t.Errorf("with every run place working the server's live heap outside the rooms rose %d MiB above its level before, want under %d MiB",
			rise>>20, heapRise>>20)
	}
	if drift := after.outside - before.outside; float64(max(drift, -drift)) > heapSettleShare*float64(before.outside) {
		t.Errorf("once the rooms closed the server's live heap outside them is %d MiB, %+d MiB from its %d MiB before the runs, want within %.0f%%",
			after.outside>>20, drift>>20, before.outside>>20, 100*heapSettleShare)
	}
	if roundErr != nil {
		t.Errorf("the measured round: %v", roundErr)
	}
	if editErr != nil {
		t.Errorf("an edit while the runs worked: %v", editErr)
	}
	if edits == 0 {
		t.Error("no spec was edited while the runs worked")
	}
	if eventsErr != nil {
		t.Errorf("a read of an issue's events while the runs worked: %v", eventsErr)
	}
	if eventReads == 0 {
		t.Error("no issue's events were read while the runs worked")
	}
	for _, held := range rounds {
		if held != runBoundsPlaces {
			t.Errorf("the fake model held decision rounds of %v, want each of %d: not every run place worked at once", rounds, runBoundsPlaces)
			break
		}
	}
	if len(rounds) == 0 {
		t.Error("the fake model held no decision round while the runs worked")
	}
}
