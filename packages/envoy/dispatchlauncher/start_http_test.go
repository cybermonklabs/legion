package dispatchlauncher

import (
	"cmp"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	startSession   = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"
	startAttemptA  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	startAttemptB  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	startPath      = "/api/internal/agents/dddddddd-dddd-4ddd-8ddd-dddddddddddd/task"
	startBaseURL   = "https://dispatch.example"
	startTaskBody  = `{"issue":"TASK-12","task_key":"build","attempt":"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa","launch":1,"binding_id":"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","team_run":"cccccccc-cccc-4ccc-8ccc-cccccccccccc","text":"Build the widget.\n","read_at":"2027-01-01T15:00:00Z"}`
	startNotReady  = `{"code":"NO_TASK_READY","error":"no task is ready for this session"}`
	startForbidden = `{"code":"RUN_REPORT_FORBIDDEN","error":"The session credential cannot read this task."}`
)

type startTimer struct {
	at time.Time
	ch chan time.Time
}

type startClock struct {
	mu        sync.Mutex
	now       time.Time
	timers    []startTimer
	scheduled chan time.Duration
}

func startNewClock(t *testing.T) *startClock {
	t.Helper()
	return &startClock{now: startTime(t, "2027-01-01T16:00:00Z"), scheduled: make(chan time.Duration, 20)}
}

func (c *startClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *startClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	if d <= 0 {
		ch <- c.now
	} else {
		c.timers = append(c.timers, startTimer{at: c.now.Add(d), ch: ch})
	}
	c.scheduled <- d
	return ch
}

func (c *startClock) startAdvance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	var remaining []startTimer
	for _, timer := range c.timers {
		if timer.at.After(c.now) {
			remaining = append(remaining, timer)
		} else {
			timer.ch <- c.now
		}
	}
	c.timers = remaining
}

type startReply struct {
	status int
	body   string
	err    error
	check  func(*http.Request) startReply
	reader io.ReadCloser
}

type startCall struct {
	method  string
	path    string
	query   string
	headers http.Header
	body    bool
	at      time.Time
}

type startDoer struct {
	t        *testing.T
	clock    *startClock
	launcher *startLauncher
	path     string
	script   []startReply
	calls    []startCall
}

func (d *startDoer) Do(req *http.Request) (*http.Response, error) {
	req.Header.Set("Authorization", "Bearer worker-fixture")
	req.Header.Set("User-Agent", "dispatch/fixture task start")
	d.calls = append(d.calls, startCall{req.Method, req.URL.EscapedPath(), req.URL.RawQuery, req.Header.Clone(), req.Body != nil, d.clock.Now()})
	if got := d.launcher.startRequests(); len(got) != 1 {
		d.t.Errorf("HTTP started after %d socket requests, want exactly one: %q", len(got), got)
	}
	index := len(d.calls) - 1
	if index >= len(d.script) {
		d.t.Errorf("unexpected HTTP request %d: %s %s", index+1, req.Method, req.URL)
		return &http.Response{StatusCode: http.StatusTeapot, Body: http.NoBody}, nil
	}
	step := d.script[index]
	if step.check != nil {
		step = step.check(req)
	}
	if step.err != nil {
		return nil, step.err
	}
	body := step.reader
	if body == nil {
		body = io.NopCloser(strings.NewReader(step.body))
	}
	return &http.Response{StatusCode: step.status, Body: body}, nil
}

func (d *startDoer) startAssert(t *testing.T, count int, query string) {
	t.Helper()
	path := cmp.Or(d.path, startPath)
	if len(d.calls) != count {
		t.Errorf("HTTP received %d calls, want %d: %#v", len(d.calls), count, d.calls)
	}
	for i, call := range d.calls {
		if call.method != "GET" || call.path != path || call.query != query || call.body {
			t.Errorf("HTTP call %d = %s %s?%s body=%t, want GET %s?%s with no body", i+1, call.method, call.path, call.query, call.body, path, query)
		}
		if call.headers.Get("Authorization") != "Bearer worker-fixture" || call.headers.Get("User-Agent") != "dispatch/fixture task start" || call.headers.Get("Idempotency-Key") != "" {
			t.Errorf("HTTP call %d headers = %v, want worker credential and command user agent", i+1, call.headers)
		}
	}
}

type startOutcome struct {
	result TaskStartResult
	err    error
}

func startAsync(ctx context.Context, d *startDoer) <-chan startOutcome {
	done := make(chan startOutcome, 1)
	go func() {
		result, err := TaskStart(ctx, d.launcher.Socket, "", startBaseURL, d, d.clock)
		done <- startOutcome{result, err}
	}()
	return done
}

func startAwaitTimer(t *testing.T, clock *startClock, done <-chan startOutcome, want time.Duration) {
	t.Helper()
	select {
	case actual := <-clock.scheduled:
		if actual != want {
			t.Fatalf("timer scheduled for %s, want %s", actual, want)
		}
	case outcome := <-done:
		t.Fatalf("task start ended before the %s timer: %#v, %v", want, outcome.result, outcome.err)
	}
}
