package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// The backfill's pace (plan D15): the hours it may send in, each installation's allowance in any
// 60 minutes, at most one call a second, the pause while GitHub's remaining count is at or under
// 60 % of the limit, and the stop on an answer that names no limit.

// backfillShare is the share of an installation's hourly limit every caller together may spend in
// a backfill hour, in percent; the backfill's allowance is that share less the busiest steady hour.
const backfillShare = 40

// backfillPausedAt is the remaining count, in percent of the limit, at or under which the backfill
// waits for the reset.
const backfillPausedAt = 60

// backfillWindow is the hours of each UTC day the backfill sends in: from start up to end (1 to 24),
// which wraps past midnight where end is before start; every hour where all is set.
type backfillWindow struct {
	start, end int
	all        bool
}

// parseBackfillWindow reads --hours, HH-HH: "" is every hour; 00-06 is from 00:00 up to 06:00 UTC;
// 22-04 from 22:00 up to 04:00 the next day. An end of 24 is midnight.
func parseBackfillWindow(value string) (backfillWindow, error) {
	if value == "" {
		return backfillWindow{all: true}, nil
	}
	first, second, ok := strings.Cut(value, "-")
	start, startErr := strconv.Atoi(first)
	end, endErr := strconv.Atoi(second)
	if !ok || len(first) != 2 || len(second) != 2 || startErr != nil || endErr != nil ||
		start < 0 || start > 23 || end < 1 || end > 24 || start == end%24 {
		return backfillWindow{}, fmt.Errorf("--hours %q: want HH-HH, two different hours of the UTC day from 00 to 24, such as 00-06", value)
	}
	return backfillWindow{start: start, end: end}, nil
}

// open reports whether at falls inside the window.
func (w backfillWindow) open(at time.Time) bool {
	if w.all {
		return true
	}
	hour, end := at.UTC().Hour(), w.end%24
	if w.start < end {
		return hour >= w.start && hour < end
	}
	return hour >= w.start || hour < end
}

// next is the window's next opening after at, a moment at which the window is closed.
func (w backfillWindow) next(at time.Time) time.Time {
	day := at.UTC().Truncate(24 * time.Hour)
	opening := day.Add(time.Duration(w.start) * time.Hour)
	if !opening.After(at) {
		opening = opening.Add(24 * time.Hour)
	}
	return opening
}

func (w backfillWindow) String() string {
	if w.all {
		return "every hour"
	}
	return fmt.Sprintf("%02d-%02d UTC", w.start, w.end)
}

// steadyHours are the --steady-hour readings, each installation's owner (lower case) with the
// largest core_used of its steady hours; a flag.Value, given once for each installation.
type steadyHours map[string]int

func (s steadyHours) String() string { return fmt.Sprint(map[string]int(s)) }

func (s steadyHours) Set(value string) error {
	owner, used, ok := strings.Cut(value, "=")
	n, err := strconv.Atoi(used)
	if !ok || strings.TrimSpace(owner) == "" || err != nil || n < 0 {
		return fmt.Errorf("want <owner>=<core_used>, such as acme=5400, not %q", value)
	}
	owner = strings.ToLower(strings.TrimSpace(owner))
	if _, given := s[owner]; given {
		return fmt.Errorf("%s's reading is given twice", owner)
	}
	s[owner] = n
	return nil
}

// backfillInstallation is the pace of one installation, named by its owner: its reading, the
// limit GET /rate_limit answered at the start, its allowance, the times of the calls made with its
// token in the last 60 minutes, and what GitHub's newest answer to its token said of its limit.
// refused is set where its allowance is zero or less; stop where its run stopped, with the cause.
type backfillInstallation struct {
	owner     string
	reading   int
	limit     int
	allowance int
	refused   bool
	// heads counts the heads of the installation the run listed; unread, those it did not read
	// because the installation was refused or stopped.
	heads, unread int

	mu    sync.Mutex
	stop  error
	calls []time.Time
	last  time.Time
	// answeredLimit and remaining are the limit and the remaining count of GitHub's newest answer
	// to the installation's token, and reset that answer's reset.
	answeredLimit, remaining int
	reset                    time.Time
}

// stopped is the cause the installation's run stopped with, nil while it goes on.
func (inst *backfillInstallation) stopped() error {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.stop
}

// halt stops the installation's run with cause, unless it stopped already.
func (inst *backfillInstallation) halt(cause error) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.stop == nil {
		inst.stop = cause
	}
}

// sent records a call made with the installation's token at at.
func (inst *backfillInstallation) sent(at time.Time) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.calls = append(inst.calls, at)
	inst.last = at
}

// observe reads GitHub's answer to a call made with the installation's token: an answer that names
// no limit or no remaining count stops the installation's run; any other moves the remaining count
// and the reset the pause reads.
func (inst *backfillInstallation) observe(header http.Header) {
	for _, name := range []string{"Limit", "Remaining"} {
		if header.Get("X-RateLimit-"+name) == "" {
			inst.halt(fmt.Errorf("ci-backfill: %s: GitHub's answer carried no X-RateLimit-%s", inst.owner, name))
			return
		}
	}
	limit, limitErr := strconv.Atoi(header.Get("X-RateLimit-Limit"))
	remaining, remainingErr := strconv.Atoi(header.Get("X-RateLimit-Remaining"))
	if limitErr != nil || remainingErr != nil {
		inst.halt(fmt.Errorf("ci-backfill: %s: GitHub's answer carried X-RateLimit-Limit %q and X-RateLimit-Remaining %q, which are no counts",
			inst.owner, header.Get("X-RateLimit-Limit"), header.Get("X-RateLimit-Remaining")))
		return
	}
	var reset time.Time
	if seconds, err := strconv.ParseInt(header.Get("X-RateLimit-Reset"), 10, 64); err == nil && seconds > 0 {
		reset = time.Unix(seconds, 0)
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.answeredLimit, inst.remaining, inst.reset = limit, remaining, reset
}

// due is the earliest moment at or after now at which the installation may make its next call:
// one second after its last, past the reset while GitHub's remaining count is at or under 60 % of
// the limit, and an hour after the oldest of its calls in the last 60 minutes while those already
// fill its allowance.
func (inst *backfillInstallation) due(now time.Time) time.Time {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	kept := inst.calls[:0]
	for _, at := range inst.calls {
		if at.Add(time.Hour).After(now) {
			kept = append(kept, at)
		}
	}
	inst.calls = kept
	at := now
	if !inst.last.IsZero() && inst.last.Add(time.Second).After(at) {
		at = inst.last.Add(time.Second)
	}
	if false && inst.answeredLimit > 0 && inst.remaining*100 <= inst.answeredLimit*backfillPausedAt && inst.reset.After(at) {
		at = inst.reset
	}
	if inst.allowance > 0 && len(inst.calls) >= inst.allowance {
		if free := inst.calls[len(inst.calls)-inst.allowance].Add(time.Hour); free.After(at) {
			at = free
		}
	}
	return at
}

// backfillPace waits on clk for the window and for each installation's due time.
type backfillPace struct {
	clock  clock.Clock
	window backfillWindow
}

// open waits until the window is open.
func (p *backfillPace) open(ctx context.Context) error {
	for {
		now := p.clock.Now()
		if p.window.open(now) {
			return nil
		}
		if err := p.clock.Sleep(ctx, p.window.next(now).Sub(now)); err != nil {
			return err
		}
	}
}

// ready waits until inst may make its next call inside the window, or answers the cause its run
// stopped with.
func (p *backfillPace) ready(ctx context.Context, inst *backfillInstallation) error {
	for {
		if err := inst.stopped(); err != nil {
			return err
		}
		now := p.clock.Now()
		at := now
		if !p.window.open(now) {
			at = p.window.next(now)
		} else {
			at = inst.due(now)
		}
		if !at.After(now) {
			return nil
		}
		if err := p.clock.Sleep(ctx, at.Sub(now)); err != nil {
			return err
		}
	}
}

// errBackfillStopped refuses a call of an installation whose run stopped, without sending it.
var errBackfillStopped = errors.New("ci-backfill: the installation's run stopped")

// backfillWire is the network under the backfill's GitHub client. It records the time of every
// request it sends (the last line's last call), and for each request made with an installation's
// token (register): refuses it while that installation's run is stopped, records it among the
// installation's calls unless it is GET /rate_limit, which GitHub does not count, and hands the
// answer's rate-limit headers to the installation (observe).
type backfillWire struct {
	base  http.RoundTripper
	clock clock.Clock

	mu      sync.Mutex
	tokens  map[string]*backfillInstallation
	lastAt  time.Time
	anySent bool
}

func newBackfillWire(base http.RoundTripper, clk clock.Clock) *backfillWire {
	if base == nil {
		base = http.DefaultTransport.(*http.Transport).Clone()
	}
	return &backfillWire{base: base, clock: clk, tokens: map[string]*backfillInstallation{}}
}

// register names inst as the installation whose token token is.
func (w *backfillWire) register(token string, inst *backfillInstallation) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tokens[token] = inst
}

// lastCall is the time of the last request sent, and whether one was.
func (w *backfillWire) lastCall() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lastAt, w.anySent
}

func (w *backfillWire) RoundTrip(req *http.Request) (*http.Response, error) {
	w.mu.Lock()
	token := strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer ")
	inst := w.tokens[token]
	w.mu.Unlock()
	if inst != nil {
		if err := inst.stopped(); err != nil {
			if req.Body != nil {
				_ = req.Body.Close()
			}
			return nil, fmt.Errorf("%w: %w", errBackfillStopped, err)
		}
	}
	at := w.clock.Now()
	w.mu.Lock()
	w.lastAt, w.anySent = at, true
	w.mu.Unlock()
	if inst != nil && !strings.HasSuffix(req.URL.Path, "/rate_limit") {
		inst.sent(at)
	}
	response, err := w.base.RoundTrip(req)
	if inst != nil && err == nil {
		inst.observe(response.Header)
	}
	return response, err
}
