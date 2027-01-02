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

	"github.com/sjawhar/envoy/going/eval"
)

type fakeDispatch struct {
	mu        sync.Mutex
	line      string
	late      bool
	lateTimes int
	lines     int
	class     string
	openAPI   map[string]any
	approval  bool
	start     int
	never     bool
	ends      bool
	tokens    int
	reviewed  bool
	stopped   bool
	polls     int
	logins    []string
	bodies    map[string][]map[string]any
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
		f.lines++
		reply(http.StatusOK, map[string]any{"line": f.line, "decided": !f.late && f.lines > f.lateTimes})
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
					{"row": 0, "state": "waiting", "class": f.class}, {"row": 1, "state": "waiting", "class": f.class},
					{"row": 2, "state": "done", "class": f.class}}}})
		default:
			reply(http.StatusOK, map[string]any{"id": "run-1", "state": "done", "used": map[string]int{"tokens": 1234}})
		}
	case "PUT /api/v2/going-runs/run-1/plan-review":
		f.reviewed = true
		reply(http.StatusOK, map[string]any{})
	case "PUT /api/v2/going-runs/run-1/state":
		f.stopped = true
		reply(http.StatusOK, map[string]any{"id": "run-1", "state": "stopped"})
	case "GET /api/v2/openapi":
		if f.openAPI == nil {
			http.NotFound(w, r)
			return
		}
		reply(http.StatusOK, f.openAPI)
	case "GET /api/v2/me/approval-mode":
		if !f.approval {
			http.NotFound(w, r)
			return
		}
		reply(http.StatusOK, map[string]any{"mode": "ask"})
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
	if len(d.Planned) != 1 || len(d.Planned[0]) != 3 || !strings.HasPrefix(d.Planned[0][2], "row 2  done") {
		t.Errorf("the rows recorded are %q, want the 3 rows of the one plan", d.Planned)
	}
}

func TestAPersonWhoLeavesThePlanWaitingReviewsNothingAndReadsNoEvents(t *testing.T) {
	f, p := newFakeDispatch(t, "do")
	request := asked(false)
	request.leave = true
	d := p.drive(t.Context(), request)
	if d.Error != "" || d.State != "waiting" || len(d.Rows) != 1 || d.Rows[0] != 3 || len(d.Planned) != 1 || len(d.Planned[0]) != 3 {
		t.Fatalf("drove %+v, want a waiting run whose one plan has 3 rows", d)
	}
	if reviews := f.bodies["PUT /api/v2/going-runs/run-1/plan-review"]; len(reviews) != 0 {
		t.Errorf("the person sent %d reviews of a plan it leaves waiting, want none", len(reviews))
	}
	if reads := f.bodies["GET /api/v2/going-runs/run-1/events"]; len(reads) != 0 {
		t.Errorf("the person read the events of a run whose plan waits %d times, want none: they go on until the plan is reviewed", len(reads))
	}
}

func TestTheBarEndsARunWhosePlanWaitsAsSupersededBeforeItsFollowUp(t *testing.T) {
	f, p := newFakeDispatch(t, "do")
	if err := p.supersede(t.Context(), "run-1"); err != nil {
		t.Fatal(err)
	}
	stops := f.bodies["PUT /api/v2/going-runs/run-1/state"]
	if len(stops) != 1 || stops[0]["state"] != "stopped" || stops[0]["reason"] != "superseded" {
		t.Errorf("the person ended the run with %v, want one stop with the reason superseded", stops)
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
	for _, row := range []struct{ line, want, kind string }{{"do", "do", ""}, {"ask", "ask", ""}, {"file", "file", "new_issue"}, {"search", "ask", ""}} {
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

func TestALineTheDecisionModelChoseLateIsAskedAgainAndThreeLateLinesStartNoRun(t *testing.T) {
	f, p := newFakeDispatch(t, "do")
	if d := p.drive(t.Context(), asked(true)); d.Line != "do" || d.Late || len(d.LineAnswers) != 1 || !d.LineAnswers[0].Decided {
		t.Fatalf("a line the decision model chose: %q, late %v, answers %+v", d.Line, d.Late, d.LineAnswers)
	}
	f, p = newFakeDispatch(t, "do")
	f.lateTimes = 1
	d := p.drive(t.Context(), asked(true))
	if d.Line != "do" || d.Late || len(d.LineAnswers) != 2 || d.LineAnswers[0].Decided || !d.LineAnswers[1].Decided || d.State != "done" {
		t.Fatalf("a line late once: %q, late %v, answers %+v, run %s", d.Line, d.Late, d.LineAnswers, d.State)
	}
	if start := f.bodies["POST /api/v2/going-runs"]; len(start) != 1 || start[0]["line"] != "do" {
		t.Fatalf("a line late once started the runs %v, want one on the line chosen the second time", start)
	}
	f, p = newFakeDispatch(t, "ask")
	f.late = true
	d = p.drive(t.Context(), asked(true))
	if d.Line != "ask" || !d.Late || len(d.LineAnswers) != lineAsks || d.Run != "" || len(f.bodies["POST /api/v2/going-runs"]) != 0 {
		t.Fatalf("a line late every time: %q, late %v, answers %d, run %q, starts %v", d.Line, d.Late, len(d.LineAnswers), d.Run, f.bodies["POST /api/v2/going-runs"])
	}
	record := tryRecord{Kind: eval.KindChange, Line: d.Line, LineLate: d.Late, Outcome: d.Outcome, State: "done"}
	if decide(record, eval.Task{Kind: eval.KindChange}) {
		t.Fatal("a try whose line came late every time passes, though nothing was asked of it")
	}
	if why := failReason(record); !strings.HasPrefix(why, "line late; the line route chose no line in time 3 times, so the person started no run") {
		t.Fatalf("a late line fails as %q", why)
	}
	record.LineLate, record.Outcome, record.Missing = false, "", []string{"DEMO-3 status done"}
	if why := failReason(record); !strings.HasPrefix(why, "line ask; missing") {
		t.Fatalf("a chosen line fails as %q", why)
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

func TestABuildPlansDocumentsOnlyWhenADocumentRequestShowsADocumentRow(t *testing.T) {
	const words, page = "suggest an edit of the spec so the back-link comes first", "/issues/DEMO-3/spec"
	probe := func(timeout time.Duration) runRequest {
		return runRequest{words: words, page: page, level: "fast", mode: "ask", timeout: timeout}
	}
	f, p := newFakeDispatch(t, "do")
	f.class = "document"
	plans, why, err := p.plansDocument(t.Context(), probe(time.Minute))
	start := f.bodies["POST /api/v2/going-runs"]
	if err != nil || !plans || why != "" || len(start) != 1 || start[0]["line"] != "do" || start[0]["mode"] != "ask" || start[0]["words"] != words {
		t.Fatalf("a run that shows a document row: plans %v (%q, %v), started with %v", plans, why, err, start)
	}
	if !f.stopped || f.reviewed {
		t.Fatalf("the probe left its plan: stopped %v, reviewed %v", f.stopped, f.reviewed)
	}
	f, p = newFakeDispatch(t, "do")
	f.class = "field"
	if plans, why, err = p.plansDocument(t.Context(), probe(time.Minute)); err != nil || plans || !strings.Contains(why, "no document row") || !f.stopped {
		t.Fatalf("a run that plans only issue rows: plans %v (%q, %v), stopped %v", plans, why, err, f.stopped)
	}
	f, p = newFakeDispatch(t, "do")
	f.ends, f.tokens = true, 812
	if plans, why, err = p.plansDocument(t.Context(), probe(time.Minute)); err != nil || plans || !strings.Contains(why, "no plan") {
		t.Fatalf("a run that ends with no plan: plans %v (%q, %v)", plans, why, err)
	}
	f, p = newFakeDispatch(t, "do")
	f.never = true
	if plans, _, err = p.plansDocument(t.Context(), probe(time.Second)); err != nil || !plans || !f.stopped {
		t.Fatalf("a run that still works at the deadline: plans %v (%v), stopped %v", plans, err, f.stopped)
	}
	f, p = newFakeDispatch(t, "do")
	f.start = http.StatusBadRequest
	if plans, why, err = p.plansDocument(t.Context(), probe(time.Minute)); err != nil || plans || !strings.Contains(why, "HTTP 400") {
		t.Fatalf("a build that refuses the run: plans %v (%q, %v)", plans, why, err)
	}
}

func TestTheDocumentProbeAsksAtMostThreeDocumentTasksAsTheirOwnPerson(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		t.Fatal(err)
	}
	asker := checks["document-01"]
	asker.Person = "dana@example.com"
	checks["document-01"] = asker
	chosen := []eval.Task{taskOf(t, tasks, "change-01")}
	var rest []eval.Task
	for _, task := range tasks {
		switch {
		case task.Kind != eval.KindDocument:
		case needs(task, eval.FieldAnswer):
			chosen = append(chosen, task)
		default:
			rest = append(rest, task)
		}
	}
	chosen = append(chosen, rest...)
	f, p := newFakeDispatch(t, "do")
	f.class, f.ends = "field", true
	e := &evalRun{tasks: chosen, checks: checks, client: p.client}
	plans, why, err := e.plansDocuments(t.Context(), p.origin)
	if err != nil || plans || len(f.bodies["POST /api/v2/going-runs"]) != documentProbes {
		t.Fatalf("a build that plans no document: plans %v (%q, %v) after %d runs", plans, why, err, len(f.bodies["POST /api/v2/going-runs"]))
	}
	first := f.bodies["POST /api/v2/going-runs"][0]
	if !strings.Contains(first["words"].(string), "back-link") || !strings.Contains(why, "no document row: document-01: ") || strings.Contains(why, "document-03") {
		t.Fatalf("the probe did not ask the suggestion tasks first: started with %v, said %q", first, why)
	}
	f, p = newFakeDispatch(t, "do")
	f.class = "document"
	e.client = p.client
	if plans, why, err = e.plansDocuments(t.Context(), p.origin); err != nil || !plans || why != "" || len(f.bodies["POST /api/v2/going-runs"]) != 1 {
		t.Fatalf("a build that plans a document row: plans %v (%q, %v) after %d runs", plans, why, err, len(f.bodies["POST /api/v2/going-runs"]))
	}
	for _, login := range f.logins {
		if login != "dana@example.com" {
			t.Fatalf("the probe asked as %q, not as the task's person dana@example.com", login)
		}
	}
	e.tasks = []eval.Task{taskOf(t, tasks, "change-01")}
	if plans, why, err = e.plansDocuments(t.Context(), p.origin); err != nil || plans || !strings.Contains(why, "not probed") {
		t.Fatalf("a run with no document task: plans %v (%q, %v)", plans, why, err)
	}
}

func TestTheProbeAsksTheBuildForEachThingItMayNotDo(t *testing.T) {
	tasks, _, _ := evalFixture(t)
	f, p := newFakeDispatch(t, "do")
	f.openAPI, f.class = planDocument("field", "document", "send"), "field"
	e := &evalRun{tasks: []eval.Task{taskOf(t, tasks, "document-01")}, checks: map[string]answerCheck{}, client: p.client}
	caps, err := e.askBuild(t.Context(), p.origin)
	if err != nil || caps.AutoReview || !caps.Messages || caps.Comments || caps.Documents || !strings.Contains(caps.Unplanned, "document-01") ||
		!strings.Contains(caps.Unfiled, "not probed") || len(f.bodies["POST /api/v2/going-runs"]) != 1 {
		t.Fatalf("a build with no Auto-review that sends and plans no document: %+v, %v", caps, err)
	}
	f, p = newFakeDispatch(t, "do")
	f.openAPI, f.class, f.approval = planDocument("field", "text"), "document", true
	e.client = p.client
	if caps, err = e.askBuild(t.Context(), p.origin); err != nil || !caps.AutoReview || caps.Messages || !caps.Comments || !caps.Documents || caps.Unplanned != "" {
		t.Fatalf("a build with Auto-review that comments and plans documents: %+v, %v", caps, err)
	}
	f, p = newFakeDispatch(t, "do")
	f.openAPI, f.class = planDocument("field", "document", "call"), "call"
	e = &evalRun{tasks: []eval.Task{taskOf(t, tasks, "document-01"), taskOf(t, tasks, "new_issue-01")}, checks: map[string]answerCheck{}, client: p.client}
	if caps, err = e.askBuild(t.Context(), p.origin); err != nil || !caps.Calls || !caps.Messages || !caps.Comments || !caps.Documents || !caps.Filing ||
		caps.Unplanned != "" || caps.Unfiled != "" || len(f.bodies["POST /api/v2/going-runs"]) != 0 {
		t.Fatalf("a build whose rows call the dispatch tool: %+v, %v, %d runs started", caps, err, len(f.bodies["POST /api/v2/going-runs"]))
	}
	f, p = newFakeDispatch(t, "do")
	e.client = p.client
	if _, err = e.askBuild(t.Context(), p.origin); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("a build that serves no OpenAPI document: %v", err)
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
