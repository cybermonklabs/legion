package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
)

const backfillShare = 40

const backfillPausedAt = 60

const backfillSpacingSetting = "DISPATCH_TEST_CI_BACKFILL_SPACING"

var _ = declareSettingGroup(settingGroup{
	Order: 121,
	Settings: []setting{
		{Name: backfillSpacingSetting, Default: "`1s`", Required: "no",
			Description: "How far apart `envoy-dispatch ci-backfill` sends the calls of each installation, in place of the one second a deployment's run keeps; a positive Go duration, for a load test whose GitHub fake answers a larger rate limit while the backfill runs, and never a real deployment. The run's other bounds stay: each installation's calls in any 60 minutes stay within 40 % of the limit GitHub answers less its `--steady-hour` reading, and a call waits for the reset while the remaining count is at or under 60 % of the limit. A value other than `1s` is said in the line `ci-backfill: DISPATCH_TEST_CI_BACKFILL_SPACING: each installation's calls go at least <spacing> apart, in place of 1s` before the run reads anything. Set only with `DISPATCH_TEST_HOOKS=1`: without it, or with a value that is no positive Go duration, the command exits 2 before it connects to anything."},
	},
})

type backfillWindow struct {
	start, end int
	all        bool
}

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

type backfillInstallation struct {
	owner         string
	reading       int
	limit         int
	allowance     int
	refused       bool
	heads, unread int

	mu                       sync.Mutex
	stop                     error
	calls                    []time.Time
	last                     time.Time
	answeredLimit, remaining int
	reset                    time.Time
}

func (inst *backfillInstallation) stopped() error {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	return inst.stop
}

func (inst *backfillInstallation) halt(cause error) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.stop == nil {
		inst.stop = cause
	}
}

func (inst *backfillInstallation) sent(at time.Time) {
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.calls = append(inst.calls, at)
	inst.last = at
}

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

func (inst *backfillInstallation) due(now time.Time, spacing time.Duration) time.Time {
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
	if !inst.last.IsZero() && inst.last.Add(spacing).After(at) {
		at = inst.last.Add(spacing)
	}
	if inst.answeredLimit > 0 && inst.remaining*100 <= inst.answeredLimit*backfillPausedAt && inst.reset.After(at) {
		at = inst.reset
	}
	if inst.allowance > 0 && len(inst.calls) >= inst.allowance {
		if free := inst.calls[len(inst.calls)-inst.allowance].Add(time.Hour); free.After(at) {
			at = free
		}
	}
	return at
}

type backfillPace struct {
	clock   clock.Clock
	window  backfillWindow
	spacing time.Duration
}

func newBackfillPace(env settingValues, clk clock.Clock, window backfillWindow, out io.Writer) (*backfillPace, error) {
	pace := &backfillPace{clock: clk, window: window, spacing: time.Second}
	if err := testHookDuration(env, backfillSpacingSetting, testHooksOn(env), &pace.spacing); err != nil {
		return nil, err
	}
	if pace.spacing != time.Second {
		_, _ = fmt.Fprintf(out, "ci-backfill: %s: each installation's calls go at least %s apart, in place of 1s\n", backfillSpacingSetting, pace.spacing)
	}
	return pace, nil
}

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
			at = inst.due(now, p.spacing)
		}
		if !at.After(now) {
			return nil
		}
		if err := p.clock.Sleep(ctx, at.Sub(now)); err != nil {
			return err
		}
	}
}

var errBackfillStopped = errors.New("ci-backfill: the installation's run stopped")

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

func (w *backfillWire) register(token string, inst *backfillInstallation) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tokens[token] = inst
}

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
