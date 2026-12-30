package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDispatch struct {
	mu       sync.Mutex
	line     string
	start    int
	never    bool
	ends     bool
	tokens   int
	reviewed bool
	stopped  bool
	polls    int
	logins   []string
	bodies   map[string][]map[string]any
}

func (f *fakeDispatch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logins = append(f.logins, r.Header.Get(personHeader))
	var body map[string]any
	if data, _ := io.ReadAll(r.Body); len(data) > 0 {
		_ = json.Unmarshal(data, &body)
	}
	key := r.Method + " " + r.URL.Path
	f.bodies[key] = append(f.bodies[key], body)
	reply := func(status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	switch key {
	case "POST /api/v2/going-lines":
		reply(http.StatusOK, map[string]any{"line": f.line, "decided": true})
	case "POST /api/v2/going-runs":
		reply(f.start, map[string]any{"id": "run-1", "state": "queued"})
	case "GET /api/v2/going-runs/run-1":
		f.polls++
		switch {
		case f.stopped:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "stopped"})
		case f.ends:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "done", "used": map[string]int{"tokens": f.tokens}})
		case f.never || f.polls == 1:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "working"})
		case !f.reviewed:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "waiting", "plan": map[string]any{
				"run": "run-1", "plan": 1, "state": "waiting", "version": "v1", "rows": []map[string]any{
					{"row": 0, "state": "waiting"}, {"row": 1, "state": "waiting"}, {"row": 2, "state": "done"}}}})
		default:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "done", "used": map[string]int{"tokens": 1234}})
		}
	case "PUT /api/v2/going-runs/run-1/plan-review":
		f.reviewed = true
		reply(http.StatusOK, map[string]any{})
	case "PUT /api/v2/going-runs/run-1/state":
		f.stopped = true
		reply(http.StatusOK, map[string]any{"id": "run-1", "state": "stopped"})
	case "GET /api/v2/going-runs/run-1/events":
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: reply\ndata: {\"text\":\"first\"}\n\nevent: block\ndata: {\"kind\":\"table\"}\n\n"+
			"event: reply\ndata: {\"text\":\"The answer.\"}\n\nevent: end\ndata: {\"state\":\"done\"}\n\n")
	default:
		http.NotFound(w, r)
	}
}

func newFakeDispatch(t *testing.T, line string) (*fakeDispatch, person) {
	t.Helper()
	f := &fakeDispatch{line: line, start: http.StatusCreated, bodies: map[string][]map[string]any{}}
	server := httptest.NewServer(f)
	t.Cleanup(server.Close)
	return f, person{origin: server.URL, login: "chen@example.com", client: server.Client()}
}

func asked(approve bool) runRequest {
	return runRequest{words: "close DEMO-3", page: "/issues/DEMO-3", level: "fast", mode: "ask", approve: approve, timeout: time.Minute}
}

func TestThePersonApprovesEveryWaitingRowOfThePlanItWasShown(t *testing.T) {
	f, p := newFakeDispatch(t, "do")
	d := p.drive(t.Context(), asked(true))
	if d.Error != "" || d.State != "done" || d.Answer != "The answer." || len(d.Blocks) != 1 || d.Tokens != 1234 {
		t.Fatalf("drove %+v, want a done run with its last reply, its block and its tokens", d)
	}
	reviews := f.bodies["PUT /api/v2/going-runs/run-1/plan-review"]
	if len(reviews) != 1 {
		t.Fatalf("the person sent %d reviews, want 1", len(reviews))
	}
	review, _ := json.Marshal(reviews[0])
	if want := `{"decision":"approve","plan":1,"rows":[{"row":0,"tick":true},{"row":1,"tick":true}],"version":"v1"}`; string(review) != want {
		t.Fatalf("the review was %s, want %s", review, want)
	}
	for _, login := range f.logins {
		if login != "chen@example.com" {
			t.Fatalf("a call named %q, want every call as chen@example.com", login)
		}
	}
	if len(d.Reviews) != 1 || !strings.HasPrefix(d.Reviews[0], "approve plan 1") {
		t.Errorf("the reviews recorded are %v", d.Reviews)
	}
}

func TestThePersonRejectsAPlanTheTaskDoesNotWant(t *testing.T) {
	f, p := newFakeDispatch(t, "do")
	p.drive(t.Context(), asked(false))
	review, _ := json.Marshal(f.bodies["PUT /api/v2/going-runs/run-1/plan-review"][0])
	if want := `{"decision":"reject","plan":1,"version":"v1"}`; string(review) != want {
		t.Fatalf("the review was %s, want %s", review, want)
	}
}

func TestThePersonStartsTheRunOnTheLineOnTop(t *testing.T) {
	for _, row := range []struct{ line, want, kind string }{{"do", "do", ""}, {"ask", "ask", ""}, {"file", "file", "new_issue"}, {"search", "", ""}} {
		f, p := newFakeDispatch(t, row.line)
		request := asked(true)
		request.level = "standard"
		d := p.drive(t.Context(), request)
		start := f.bodies["POST /api/v2/going-runs"][0]
		line, _ := start["line"].(string)
		if line != row.want || d.Line != row.line {
			t.Errorf("on the line %s the run started with line %q (recorded %q), want %q", row.line, line, d.Line, row.want)
		}
		kind, _ := start["kind"].(string)
		level := map[bool]string{true: "fast", false: "standard"}[row.kind != ""]
		if kind != row.kind || start["level"] != level {
			t.Errorf("on the line %s the run started as kind %q at level %v, want kind %q at level %s", row.line, kind, start["level"], row.kind, level)
		}
		context, _ := start["context"].(map[string]any)
		if start["words"] != "close DEMO-3" || start["mode"] != "ask" || context["issue"] != "DEMO-3" {
			t.Errorf("the run started with %v", start)
		}
	}
}

func TestABuildFilesOnlyWhenANewIssueRunGoesPastItsFirstReply(t *testing.T) {
	f, p := newFakeDispatch(t, "file")
	files, why, err := p.files(t.Context(), "file a bug: the export times out", "/projects/DEMO", time.Minute)
	start := f.bodies["POST /api/v2/going-runs"]
	if err != nil || !files || why != "" || len(start) != 1 || start[0]["kind"] != "new_issue" || start[0]["line"] != "file" {
		t.Fatalf("a run that shows a plan: files %v (%q, %v), started with %v", files, why, err, start)
	}
	f, p = newFakeDispatch(t, "file")
	f.ends = true
	files, why, err = p.files(t.Context(), "file a bug: the export times out", "/projects/DEMO", time.Minute)
	if err != nil || files || !strings.Contains(why, "no plan") {
		t.Fatalf("a run that ends at once with no plan: files %v (%q, %v)", files, why, err)
	}
	f, p = newFakeDispatch(t, "file")
	f.ends, f.tokens = true, 812
	if files, why, err = p.files(t.Context(), "file a bug: the export times out", "/projects/DEMO", time.Minute); err != nil || !files {
		t.Fatalf("a run that called a model and ended with no plan: files %v (%q, %v)", files, why, err)
	}
	f, p = newFakeDispatch(t, "file")
	f.never = true
	files, _, err = p.files(t.Context(), "file a bug: the export times out", "/projects/DEMO", time.Second)
	if err != nil || !files || !f.stopped {
		t.Fatalf("a run that still works at the deadline: files %v (%v), stopped %v", files, err, f.stopped)
	}
	f, p = newFakeDispatch(t, "file")
	f.start = http.StatusBadRequest
	if files, why, err = p.files(t.Context(), "file a bug", "/projects/DEMO", time.Minute); err != nil || files || !strings.Contains(why, "HTTP 400") {
		t.Fatalf("a build that refuses a new-issue run: files %v (%q, %v)", files, why, err)
	}
}

func TestARunThatNeverEndsIsStoppedAndFails(t *testing.T) {
	f, p := newFakeDispatch(t, "ask")
	f.never = true
	request := asked(true)
	request.timeout = time.Second
	d := p.drive(t.Context(), request)
	if d.Error != "" || !strings.Contains(d.Outcome, "did not end within 1s") || d.State != "stopped" || !f.stopped {
		t.Fatalf("drove %+v (stopped %v), want the run stopped with its outcome", d, f.stopped)
	}
}

func TestARunTheServerWouldNotStartHasNoResult(t *testing.T) {
	f, p := newFakeDispatch(t, "ask")
	f.start = http.StatusServiceUnavailable
	if d := p.drive(t.Context(), asked(true)); !strings.Contains(d.Error, "start the run: HTTP 503") {
		t.Fatalf("drove %+v, want no result naming the refused start", d)
	}
}
