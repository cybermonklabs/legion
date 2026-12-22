package githubrate

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// graphQLCounter answers every request as GitHub's GraphQL counter at the reset and used count
// set between calls; a used count below 0 answers with no X-RateLimit-Used header.
type graphQLCounter struct {
	mu    sync.Mutex
	reset time.Time
	used  int
}

func (s *graphQLCounter) set(reset time.Time, used int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reset, s.used = reset, used
}

// boundRig is a Counter on a clock the test moves, with installation 101's token ghs_first
// registered, a client that counts through it and a GraphQL endpoint whose counter the test sets.
type boundRig struct {
	now     time.Time
	counter *Counter
	client  *http.Client
	github  *graphQLCounter
	url     string
}

func newBoundRig(t *testing.T, now time.Time) *boundRig {
	t.Helper()
	rig := &boundRig{now: now, github: &graphQLCounter{}}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		rig.github.mu.Lock()
		defer rig.github.mu.Unlock()
		w.Header().Set("X-RateLimit-Resource", GraphQL)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(rig.github.reset.Unix(), 10))
		if rig.github.used >= 0 {
			w.Header().Set("X-RateLimit-Used", strconv.Itoa(rig.github.used))
		}
		w.Header().Set("X-RateLimit-Limit", "5000")
	}})
	rig.url = server.URL + "/graphql"
	rig.counter = NewCounterWithClock(func() time.Time { return rig.now })
	rig.counter.Register("ghs_first", "101")
	rig.client = &http.Client{Transport: rig.counter.Transport(server.URL, nil)}
	return rig
}

// answer is one GraphQL call as caller, which GitHub answers at used in the window ending at reset.
func (r *boundRig) answer(t *testing.T, reset time.Time, used int, caller string) {
	t.Helper()
	r.github.set(reset, used)
	call(t, r.client, r.url, "Bearer ghs_first", caller)
}

// wantPoints fails t unless installation 101's measured points and point bound in its live windows
// (Snapshot) are points and bound.
func (r *boundRig) wantPoints(t *testing.T, what string, points, bound map[string]int) {
	t.Helper()
	_, _, gotPoints, gotBound := r.counter.Snapshot("101")
	wantCounts(t, what+": the measured points", gotPoints, points)
	wantCounts(t, what+": the point bound", gotBound, bound)
}

// The first GraphQL answer a Counter sees in a window, as at a process's start, costs points it
// cannot measure: GitHub's used count holds every holder's points since the reset. That count
// includes the answer's own cost, so its whole used count bounds the answer's points, and none
// of it is a measured point.
func TestTheFirstGraphQLAnswerOfAWindowIsBoundedNotFree(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	rig.answer(t, reset, 2, "api")
	rig.wantPoints(t, "a new window's first answer", map[string]int{}, map[string]int{"api": 2})
}

// A window that ended takes its points and its bound with it, and the next window's first answer
// is bounded by its whole used count as a process's first answer is.
func TestTheFirstAnswerAfterAResetIsBounded(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	rig.answer(t, reset, 4, "api")
	rig.answer(t, reset, 9, "api")
	rig.wantPoints(t, "the first window", map[string]int{"api": 5}, map[string]int{"api": 4})

	rig.now = reset.Add(time.Minute)
	rig.answer(t, reset.Add(time.Hour), 3, "outbox")
	rig.wantPoints(t, "the next window's first answer", map[string]int{}, map[string]int{"outbox": 3})
}

// An answer whose window held no used count above 0 when it came has no count to rise from: an
// idle answer of 0 starts no window, and an answer that names no used count names none. Its whole
// used count bounds it.
func TestAnAnswerAfterAZeroUsedCountIsBounded(t *testing.T) {
	for _, row := range []struct {
		name string
		used int
	}{
		{"after an idle answer", 0},
		{"after an answer that named no used count", -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
			rig := newBoundRig(t, reset.Add(-30*time.Minute))
			rig.answer(t, reset, row.used, "api")
			rig.answer(t, reset, 5, "outbox")
			rig.wantPoints(t, "the answer after it", map[string]int{}, map[string]int{"outbox": 5})
		})
	}
}

// Once an answer of the window named a used count, each later answer that names a higher one
// costs the rise as a measured point, under its own caller kind, and adds nothing to the bound;
// an equal or a lower count costs nothing. The bound and the points together are the largest used
// count the answers named.
func TestAMeasuredRiseStaysInPoints(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	rig.answer(t, reset, 4, "outbox")
	rig.answer(t, reset, 9, "pull_request_reads")
	rig.answer(t, reset, 9, "outbox")
	rig.answer(t, reset, 7, "outbox")
	rig.answer(t, reset, 12, "outbox")
	rig.wantPoints(t, "one window's answers",
		map[string]int{"outbox": 3, "pull_request_reads": 5}, map[string]int{"outbox": 4})
}

// A reading's used count holds every holder's points, an answer of this Counter's that GitHub
// charged before the reading and answered after it among them. Measured from the reading's count,
// that answer would cost nothing, and the points of the window's answers would fall below what
// they cost. Each rise is measured from the largest used count the Counter's own answers named.
func TestAReadingHidesNoAnswerChargedBeforeIt(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	rig.answer(t, reset, 10, "api")
	if _, err := rig.counter.Observe("101", GraphQL, Bucket{Used: 20, Limit: 5000, Reset: reset}); err != nil {
		t.Fatalf("the reading's GraphQL counter: %v", err)
	}
	rig.answer(t, reset, 15, "api")
	rig.answer(t, reset, 25, "api")
	rig.wantPoints(t, "the answers around the reading", map[string]int{"api": 15}, map[string]int{"api": 10})
}

// A reading that opens the window holds a used count, but none of the Counter's own: its count
// holds every holder's points, and an answer GitHub charged before it among them. So the first own
// answer after it still has nothing to rise from, and its points and bound together are its whole
// used count, never the rise over the reading's.
func TestTheFirstAnswerAfterAReadingOpensTheWindowIsBounded(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	if _, err := rig.counter.Observe("101", GraphQL, Bucket{Used: 7999, Limit: 10000, Reset: reset}); err != nil {
		t.Fatalf("the reading's GraphQL counter: %v", err)
	}
	rig.answer(t, reset, 8001, "api")
	_, _, points, bound := rig.counter.Snapshot("101")
	if sum := points["api"] + bound["api"]; sum != 8001 {
		t.Fatalf("the first answer's points %v and bound %v add up to %d, want its used count 8001", points, bound, sum)
	}
	rig.wantPoints(t, "the first answer after the reading", map[string]int{}, map[string]int{"api": 8001})
}

// GitHub keeps several GraphQL windows of one installation at once, and each keeps its own points
// and its own bound: an answer's rise is measured from the largest used count the Counter's own
// answers named in its window alone, and the first own answer of each window is bounded by its
// whole used count, a window a reading opened among them. The reading's figures (Snapshot) sum
// every live window's, and a window that resets takes its own with it and leaves the other
// window's, and that window's baseline, as they were.
func TestEachLiveGraphQLWindowKeepsItsOwnPointsAndBound(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	x, y := reset, reset.Add(20*time.Minute)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	want := func(what string, points, bound map[string]int) {
		t.Helper()
		rig.wantPoints(t, what, points, bound)
	}
	rig.answer(t, x, 4, "api")
	rig.answer(t, x, 9, "api")
	// A reading opens Y, 20 minutes past X's first reset: no point and no bound, and no count of
	// the Counter's own in Y to rise from.
	if _, err := rig.counter.Observe("101", GraphQL, Bucket{Used: 7999, Limit: 10000, Reset: y}); err != nil {
		t.Fatalf("the reading's GraphQL counter on Y: %v", err)
	}
	want("X's two answers and the reading that opened Y", map[string]int{"api": 5}, map[string]int{"api": 4})
	rig.answer(t, y, 8001, "api")
	rig.answer(t, y, 8008, "api")
	want("both windows", map[string]int{"api": 5 + 7}, map[string]int{"api": 4 + 8001})
	if windows := snapshotWindows(rig.counter, "101", GraphQL); len(windows) != 2 {
		t.Fatalf("GraphQL windows = %+v, want X and Y", windows)
	}

	rig.now = x
	want("at X's reset", map[string]int{"api": 7}, map[string]int{"api": 8001})
	rig.answer(t, y, 8010, "api")
	want("Y's next answer, measured from Y's own 8008", map[string]int{"api": 9}, map[string]int{"api": 8001})
}
