package dispatchlauncher

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

const (
	saveIssue      = "DEMO-14"
	saveAttempt    = "418a58cb-d832-4fe7-806a-da3ef5244904"
	saveBinding    = "4924f69d-3de3-457a-b07a-2770fb52cd36"
	saveTeam       = "3af1e2f4-855d-4a2b-924d-775078b919e9"
	saveSession    = "2e63f560-e9cd-491e-93d2-2874b5b45591"
	saveToken      = "fixture-token-never-serialized"
	saveReportPath = "/api/v2/issues/DEMO-14/runs/418a58cb-d832-4fe7-806a-da3ef5244904/reports"
	saveWaitPath   = "/api/v2/issues/DEMO-14/workflow/waits/"
	saveReportJSON = "{\n  \"summary\":\"done\", \"launch\":2,\n  \"binding_id\":\"4924f69d-3de3-457a-b07a-2770fb52cd36\"\n}\n"
)

var saveTime = time.Date(2027, 1, 1, 1, 2, 3, 456000000, time.UTC)

type saveTimer struct {
	at time.Time
	ch chan time.Time
}

type saveClock struct {
	mu         sync.Mutex
	now        time.Time
	timers     []saveTimer
	registered chan time.Duration
}

func saveNewClock() *saveClock {
	return &saveClock{now: saveTime, registered: make(chan time.Duration, 8)}
}

func (c *saveClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *saveClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch := make(chan time.Time, 1)
	c.timers = append(c.timers, saveTimer{at: c.now.Add(d), ch: ch})
	c.registered <- d
	return ch
}

func (c *saveClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	c.timers = slices.DeleteFunc(c.timers, func(timer saveTimer) bool {
		if c.now.Before(timer.at) {
			return false
		}
		timer.ch <- c.now
		return true
	})
}

type saveDoer func(*http.Request) (*http.Response, error)

func (d saveDoer) Do(req *http.Request) (*http.Response, error) { return d(req) }

type saveTrace struct {
	mu      sync.Mutex
	entries []string
}

func (s *saveTrace) add(event string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, event)
}

func (s *saveTrace) check(t *testing.T, want ...string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Equal(s.entries, want) {
		t.Errorf("events %v, want %v", s.entries, want)
	}
}

func saveSetup(t *testing.T) (WriteOptions, *saveClock, *saveTrace) {
	t.Helper()
	dir := t.TempDir()
	task, err := json.Marshal(launcherwire.TaskStarted{
		Issue: saveIssue, Attempt: saveAttempt, Launch: 2, BindingID: saveBinding,
		TaskKey: "build", TeamRun: saveTeam, Session: saveSession, At: saveTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "task.json"), task, 0600); err != nil {
		t.Fatal(err)
	}
	clock, trace := saveNewClock(), new(saveTrace)
	return WriteOptions{SocketPath: "/path/to/launcher", SavedDir: dir, Clock: clock, DispatchURL: "http://dispatch.test",
		afterSync: func(f *os.File) {
			if f.Name() == dir {
				trace.add("dir-sync")
			} else {
				if strings.HasSuffix(f.Name(), ".json") {
					t.Errorf("file synced under its final name: %s", f.Name())
				}
				trace.add("file-sync")
			}
		},
	}, clock, trace
}

func saveResponse(status int, key, body string) *http.Response {
	h := make(http.Header)
	if key != "" {
		h.Set("Idempotency-Key", key)
	}
	return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
}

func saveReadAtSend(t *testing.T, trace *saveTrace, dir string, req *http.Request) (string, launcherwire.SavedRequest) {
	t.Helper()
	trace.add("http")
	key := req.Header.Get("Idempotency-Key")
	data, err := os.ReadFile(filepath.Join(dir, key+".json"))
	if err != nil {
		t.Errorf("at Do entry, final request %q is absent: %v", key, err)
		return key, nil
	}
	if strings.Contains(string(data), saveToken) || strings.Contains(strings.ToLower(string(data)), `"authorization"`) {
		t.Error("saved request contains credential")
	}
	request, err := launcherwire.DecodeSavedRequest(data)
	if err != nil {
		t.Errorf("at Do entry, saved request does not decode: %v", err)
	}
	return key, request
}

func saveReceive[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-t.Context().Done():
		t.Fatal("test context ended before operation completed")
		var zero T
		return zero
	}
}

type saveResult struct {
	result SendResult
	err    error
}

func saveRun(ctx context.Context, fn func(context.Context) (SendResult, error)) <-chan saveResult {
	done := make(chan saveResult, 1)
	go func() {
		result, err := fn(ctx)
		done <- saveResult{result, err}
	}()
	return done
}
