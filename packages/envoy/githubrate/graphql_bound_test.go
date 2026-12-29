package githubrate

import (
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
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
	_, _, gotPoints, gotBound := r.counter.OwnWithPoints("101", false)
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
	_, _, points, bound := rig.counter.OwnWithPoints("101", false)
	if sum := points["api"] + bound["api"]; sum != 8001 {
		t.Fatalf("the first answer's points %v and bound %v add up to %d, want its used count 8001", points, bound, sum)
	}
	rig.wantPoints(t, "the first answer after the reading", map[string]int{}, map[string]int{"api": 8001})
}
