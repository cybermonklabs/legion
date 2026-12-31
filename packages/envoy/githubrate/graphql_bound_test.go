package githubrate

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/githubtest"
)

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

func (r *boundRig) answer(t *testing.T, reset time.Time, used int, caller string) {
	t.Helper()
	r.github.set(reset, used)
	call(t, r.client, r.url, "Bearer ghs_first", caller)
}

func (r *boundRig) wantPoints(t *testing.T, what string, points, bound map[string]int) {
	t.Helper()
	_, _, gotPoints, gotBound := r.counter.Snapshot("101")
	wantCounts(t, what+": the measured points", gotPoints, points)
	wantCounts(t, what+": the point bound", gotBound, bound)
}

func TestTheFirstGraphQLAnswerOfAWindowIsBoundedNotFree(t *testing.T) {
	reset := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	rig := newBoundRig(t, reset.Add(-30*time.Minute))
	rig.answer(t, reset, 2, "api")
	rig.wantPoints(t, "a new window's first answer", map[string]int{}, map[string]int{"api": 2})
}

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
