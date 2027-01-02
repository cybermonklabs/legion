package repocache

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

var scheduleStart = time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC)

// firstFetched returns a schedule whose first fetch began and ended at scheduleStart.
func firstFetched(clk *clocktest.Fake, refresh, backstop time.Duration) *fetchSchedule {
	s := newFetchSchedule(refresh, backstop, clk)
	s.begin()
	s.end(true)
	return s
}

func TestWithNothingOwedTheNextFetchWaitsForTheBackstop(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	s.begin()
	clk.Advance(time.Minute)
	s.end(true)
	if got, want := s.due(), scheduleStart.Add(time.Hour); !got.Equal(want) {
		t.Errorf("due() with nothing owed = %s, want the backstop after the last fetch began, %s", got, want)
	}
}

func TestTheFirstFetchsTurnCountsFromItsEnd(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(10*time.Minute, time.Hour, clk)
	s.begin()
	clk.Advance(3 * time.Minute)
	s.end(true)
	s.owe()
	filled := scheduleStart.Add(3 * time.Minute)
	if got, want := s.due(), filled.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() owed after a 3-minute first fill = %s, want refresh after the fill ended, %s: main's timer started then", got, want)
	}
	clk.Set(filled.Add(10 * time.Minute))
	s.begin()
	clk.Advance(time.Minute)
	s.end(true)
	s.owe()
	if got, want := s.due(), filled.Add(20*time.Minute); !got.Equal(want) {
		t.Errorf("due() owed after the second fetch = %s, want refresh after it began, %s", got, want)
	}
}

func TestAnOwedFetchWaitsOutRefreshSinceTheLastFetchBegan(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(10*time.Minute, time.Hour, clk)
	s.begin()
	s.end(true)
	clk.Advance(2 * time.Minute)
	s.owe()
	if got, want := s.due(), scheduleStart.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() owed 2 minutes after a fetch = %s, want refresh after that fetch began, %s: the cache fetches no more often than main's timer", got, want)
	}
	clk.Advance(20 * time.Minute)
	if got := s.due(); got.After(clk.Now()) {
		t.Errorf("due() owed 22 minutes after a fetch = %s, after now %s: an owed fetch past refresh starts at once", got, clk.Now())
	}
}

func TestOwingWakesTheLoop(t *testing.T) {
	s := newFetchSchedule(10*time.Minute, time.Hour, clocktest.New(scheduleStart))
	s.owe()
	s.owe()
	select {
	case <-s.wake:
	default:
		t.Fatal("owe() left nothing on the wake channel")
	}
	select {
	case <-s.wake:
		t.Fatal("two owes left two wakes; the loop needs one to read due() again")
	default:
	}
	s.owe()
	select {
	case <-s.wake:
		t.Fatal("owe() with a fetch already owed woke the loop, though due() did not change")
	default:
	}
	s.begin()
	s.owe()
	select {
	case <-s.wake:
	default:
		t.Fatal("owe() once the owed fetch began left nothing on the wake channel")
	}
}

func TestAFailedFetchStaysOwed(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(10*time.Minute, time.Hour, clk)
	s.begin()
	s.end(false)
	if got, want := s.due(), scheduleStart.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() after a failed fetch = %s, want refresh after it began, %s, as main's timer tried again", got, want)
	}
}

func TestAChangeOwedDuringAFetchOwesTheNextOne(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	s.owe()
	s.begin()
	clk.Advance(time.Second)
	s.owe()
	s.end(true)
	if got, want := s.due(), scheduleStart.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() after a fetch with a notice during it = %s, want refresh after it began, %s: the notice may name a push the fetch missed", got, want)
	}
	s.begin()
	s.end(true)
	if got, want := s.due(), clk.Now().Add(time.Hour); !got.Equal(want) {
		t.Errorf("due() once the owed fetch ran = %s, want the backstop, %s", got, want)
	}
}

func TestTheCacheIsCurrentWithinRefreshOfTheLastFinishedFetch(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(10*time.Minute, time.Hour, clk)
	later := scheduleStart.Add(24 * time.Hour) // a reader that asked after every fetch here
	if current, _ := s.current(later); current {
		t.Fatal("current() before any fetch = true")
	}
	s.begin()
	s.end(true)
	clk.Set(scheduleStart.Add(10 * time.Minute))
	s.begin()
	clk.Advance(30 * time.Second)
	s.end(true)
	clk.Set(scheduleStart.Add(20 * time.Minute))
	if current, _ := s.current(later); !current {
		t.Error("current() refresh after the last fetch began = false, want true: main's timer allows that age")
	}
	clk.Advance(time.Nanosecond)
	if current, _ := s.current(later); current {
		t.Error("current() past refresh after the last fetch began = true")
	}
	s.begin()
	if current, _ := s.current(later); current {
		t.Error("current() while a fetch runs = true, want the last finished fetch to decide")
	}
}

func TestAfterALongFirstFillTheCacheIsCurrentUntilTheNextFetchMayStart(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(10*time.Minute, time.Hour, clk)
	s.begin()
	clk.Advance(15 * time.Minute)
	s.end(true)
	filled := scheduleStart.Add(15 * time.Minute)
	clk.Advance(time.Second)
	if current, _ := s.current(s.now()); !current {
		t.Error("current() a second after a 15-minute first fill = false, want true: the next fetch may not start until refresh after the fill ended, so a reader held now would wait for nothing")
	}
	s.owe()
	if got, want := s.due(), filled.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() owed after the long first fill = %s, want %s", got, want)
	}
	clk.Set(filled.Add(10*time.Minute + time.Nanosecond))
	if current, _ := s.current(s.now()); current {
		t.Error("current() past refresh after the first fill ended = true, want false: main's timer had fetched by then")
	}
}

func TestAReaderIsCurrentOnceAFetchBegunAfterItAskedEnds(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	clk.Advance(time.Hour)
	asked := s.now()
	if current, _ := s.current(asked); current {
		t.Fatal("current() an hour after the last fetch, for a reader that asked now = true")
	}
	s.begin()
	clk.Advance(20 * time.Minute) // a fetch and check longer than refresh
	s.end(false)
	if current, _ := s.current(asked); !current {
		t.Error("current() once a fetch begun after the reader asked ended = false, want true: that is the fetch it waited for, whatever it brought")
	}
}

func TestTheEndOfAFetchClosesTheChangeChannel(t *testing.T) {
	s := newFetchSchedule(10*time.Minute, time.Hour, clocktest.New(scheduleStart))
	_, changed := s.current(s.now())
	s.begin()
	select {
	case <-changed:
		t.Fatal("the change channel closed when a fetch began")
	default:
	}
	s.end(false)
	select {
	case <-changed:
	default:
		t.Fatal("the change channel stayed open after a fetch ended")
	}
	_, next := s.current(s.now())
	s.changed()
	select {
	case <-next:
	default:
		t.Fatal("changed() left the change channel open")
	}
}

func TestABackstopShorterThanRefreshWaitsRefresh(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := newFetchSchedule(time.Hour, time.Minute, clk)
	s.begin()
	s.end(true)
	if got, want := s.due(), scheduleStart.Add(time.Hour); !got.Equal(want) {
		t.Errorf("due() with a backstop under refresh = %s, want refresh, %s", got, want)
	}
}

func TestAReaderOwesNoFetchWhileOneRuns(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	s.begin()
	s.oweIdle()
	s.end(true)
	if got, want := s.due(), scheduleStart.Add(time.Hour); !got.Equal(want) {
		t.Errorf("due() after a reader asked during a fetch = %s, want the backstop, %s: the reader asks again once that fetch ends", got, want)
	}
	s.oweIdle()
	if got, want := s.due(), scheduleStart.Add(10*time.Minute); !got.Equal(want) {
		t.Errorf("due() after a reader asked with no fetch running = %s, want refresh after the last fetch began, %s", got, want)
	}
}

func TestWithNothingOwedUpkeepComesEveryRefreshUntilTheBackstop(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	for turn := 1; turn < 6; turn++ {
		at, fetch := s.next()
		if want := scheduleStart.Add(time.Duration(turn) * 10 * time.Minute); fetch || !at.Equal(want) {
			t.Fatalf("next() at upkeep turn %d = %s, fetch %t; want upkeep at %s: the fixed timer's turns came every refresh", turn, at, fetch, want)
		}
		clk.Set(at)
		s.tend()
	}
	if at, fetch := s.next(); !fetch || !at.Equal(scheduleStart.Add(time.Hour)) {
		t.Errorf("next() an hour's upkeep after the last fetch = %s, fetch %t; want the backstop's fetch at %s", at, fetch, scheduleStart.Add(time.Hour))
	}
}

func TestUpkeepNeverPutsOffAnOwedOrFailedFetch(t *testing.T) {
	clk := clocktest.New(scheduleStart)
	s := firstFetched(clk, 10*time.Minute, time.Hour)
	clk.Advance(4 * time.Minute)
	s.tend()
	s.owe()
	if at, fetch := s.next(); !fetch || !at.Equal(scheduleStart.Add(10*time.Minute)) {
		t.Errorf("next() owed after upkeep = %s, fetch %t; want the fetch refresh after the last fetch began, %s", at, fetch, scheduleStart.Add(10*time.Minute))
	}
	clk.Set(scheduleStart.Add(10 * time.Minute))
	s.begin()
	s.end(false)
	if at, fetch := s.next(); !fetch || !at.Equal(scheduleStart.Add(20*time.Minute)) {
		t.Errorf("next() after a failed fetch = %s, fetch %t; want that fetch again refresh after it began, %s", at, fetch, scheduleStart.Add(20*time.Minute))
	}
	equal := firstFetched(clocktest.New(scheduleStart), 10*time.Minute, 10*time.Minute)
	if at, fetch := equal.next(); !fetch || !at.Equal(scheduleStart.Add(10*time.Minute)) {
		t.Errorf("next() with the backstop at refresh = %s, fetch %t; want the backstop's fetch at %s, not upkeep at the same time", at, fetch, scheduleStart.Add(10*time.Minute))
	}
}
