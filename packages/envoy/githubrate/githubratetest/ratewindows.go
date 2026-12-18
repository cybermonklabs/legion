// Package githubratetest is a stand-in of GitHub's REST rate counters for tests: one
// installation's several windows, each answering the calls its route names (RateWindows). It sits
// beside githubrate, outside internal/, and holds standard library code alone, so the daemon's
// module (packages/daemon) can import it as it imports githubrate.
package githubratetest

import (
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"
)

// RateWindows is one installation's REST counters as GitHub keeps them: several windows at once,
// each with its own used count, limit and reset, the endpoint deciding which answers a call
// (INFRA-3663's rate-counters report, §2.2). Route names the window of each request.
type RateWindows struct {
	route   func(*http.Request) string
	clock   func() time.Time
	mu      sync.Mutex
	windows map[string]*RateWindow
	// calls and refusals are the answered and the refused calls of each window.
	calls, refusals map[string]int
}

// RateWindow is one window of the counter: its used count, its limit and when it resets.
type RateWindow struct {
	Used, Limit int
	Reset       time.Time
}

// refusal is GitHub's body of the primary refusal of an installation token's REST call.
const refusal = `{"message":"API rate limit exceeded for installation.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api"}`

// NewRateWindows is a stand-in whose route names the window of each request ("" for a request
// that is no window's), on clock (time.Now where it is nil), with windows as they stand.
func NewRateWindows(route func(*http.Request) string, clock func() time.Time, windows map[string]RateWindow) *RateWindows {
	if clock == nil {
		clock = time.Now
	}
	s := &RateWindows{route: route, clock: clock, windows: map[string]*RateWindow{}, calls: map[string]int{}, refusals: map[string]int{}}
	for name, window := range windows {
		s.windows[name] = &window
	}
	return s
}

// Answer answers r from the window its route names, and says whether it refused it. A window whose
// reset is not after the clock starts again first: used 0, reset an hour from the clock. Below its
// limit, the window counts the call (used + 1), sets GitHub's rate headers (X-RateLimit-Resource
// core, -Limit, -Used, -Remaining and -Reset in epoch seconds) and answers false: the caller writes
// the answer. At its limit it counts a refusal, sets the same headers with Remaining 0, writes
// GitHub's primary refusal, 403 and its message, and answers true. A request whose route is "" is
// no window's: Answer sets nothing, counts nothing and answers false. A route that names a window
// the stand-in does not hold is the test's fault, and panics.
func (s *RateWindows) Answer(w http.ResponseWriter, r *http.Request) (refused bool) {
	name := s.route(r)
	if name == "" {
		return false
	}
	now := s.clock()
	s.mu.Lock()
	window, ok := s.windows[name]
	if !ok {
		s.mu.Unlock()
		panic("githubratetest: the route of " + r.Method + " " + r.URL.Path + " names window " + strconv.Quote(name) + ", which the stand-in does not hold")
	}
	if !window.Reset.After(now) {
		window.Used, window.Reset = 0, now.Add(time.Hour)
	}
	refused = window.Used >= window.Limit
	if refused {
		window.Used = window.Limit
		s.refusals[name]++
	} else {
		window.Used++
		s.calls[name]++
	}
	answer := *window
	s.mu.Unlock()
	header := w.Header()
	header.Set("X-RateLimit-Resource", "core")
	header.Set("X-RateLimit-Limit", strconv.Itoa(answer.Limit))
	header.Set("X-RateLimit-Used", strconv.Itoa(answer.Used))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(answer.Limit-answer.Used))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(answer.Reset.Unix(), 10))
	if refused {
		header.Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, refusal)
	}
	return refused
}

// Set replaces window name, as GitHub's own count stands: a test sets a window at its limit, or
// into its next hour.
func (s *RateWindows) Set(name string, window RateWindow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.windows[name] = &window
}

// Calls is how many calls window name answered.
func (s *RateWindows) Calls(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[name]
}

// Refusals is how many calls window name refused at its limit.
func (s *RateWindows) Refusals(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.refusals[name]
}
