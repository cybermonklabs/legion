package main

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
)

func TestTheReportNamesWhatTheRunDidNotCover(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{
		{Method: "GET", Pattern: "/api/v2/asks", Driven: true},
		{Method: "POST", Pattern: "/api/v2/asks", Writes: true, Driven: true},
		{Method: "GET", Pattern: "/api/v2/hidden", Driven: false},
		{Method: "PUT", Pattern: "/api/v2/asks/{id}/hold", Writes: true, Driven: true},
	}
	run := &runLog{
		Requests: []sidebyside.Request{
			{World: "reads", Mount: "GET /api/v2/asks", Caller: "cookie"},
			{World: "reads", Mount: "GET /api/v2/asks", Caller: "none"},
			{World: "writes", Mount: "POST /api/v2/asks", Caller: "cookie", Writes: true},
		},
		Passed: []comparison.Passed{
			{Why: "the moment the answer was sent", LeftOut: true, Place: "header Date", Route: "GET /api/v2/asks", Count: 2},
			{Why: "the moment the answer was sent", LeftOut: true, Place: "header Date", Route: "POST /api/v2/asks", Count: 1},
			{Rule: "a generated id", Why: "it is random", Place: "table asks column id", Table: "asks", Route: "POST /api/v2/asks", Count: 1},
		},
		Changed: map[string]bool{"asks": true, "events": true, "duty_holds": true},
		Owed:    map[string]map[string]bool{"POST /api/v2/asks": {"search_items_queue": true}},
		Differences: []comparison.Difference{
			{Request: 2, Where: "table asks column words", Row: "id=1", Base: `"a"`, Head: `"b"`},
		},
		NotCovered: notCoveredByDesign,
	}
	got := newReport(input, []string{"asks", "duty_holds", "events", "issues", "projects"}, run, scope{})
	wantUnsent := []notCovered{
		{What: "GET /api/v2/hidden", Why: "no drive holds a request for it"},
		{What: "PUT /api/v2/asks/{id}/hold", Why: "the recorder built no request for it"},
	}
	if !slices.Equal(got.NotSent, wantUnsent) {
		t.Errorf("routes sent nothing: %+v, want %+v", got.NotSent, wantUnsent)
	}
	if want := []string{"issues", "projects"}; !slices.Equal(got.UnchangedTables, want) {
		t.Errorf("tables no request changed: %q, want %q", got.UnchangedTables, want)
	}
	wantSent := []routeCount{{Route: "GET /api/v2/asks", Requests: 2, Callers: 2}, {Route: "POST /api/v2/asks", Requests: 1, Callers: 1}}
	if !slices.Equal(got.Sent, wantSent) {
		t.Errorf("routes sent: %+v, want %+v", got.Sent, wantSent)
	}
	if want := []notCovered{{What: "POST /api/v2/asks", Why: "leaves work owed in search_items_queue after the settle"}}; !slices.Equal(got.Background, want) {
		t.Errorf("background work: %+v, want %+v", got.Background, want)
	}
	asks := []string{"GET /api/v2/asks", "POST /api/v2/asks"}
	wantPassed := []passedField{
		{Why: "the moment the answer was sent", LeftOut: true, Place: "header Date", Routes: asks, Count: 3},
		{Rule: "a generated id", Why: "it is random", Place: "table asks column id", Routes: asks[1:], Count: 1},
	}
	if !reflect.DeepEqual(got.Passed, wantPassed) {
		t.Errorf("fields let pass: %+v, want %+v", got.Passed, wantPassed)
	}
	if len(got.Differences) != 1 || got.Differences[0].Route != "POST /api/v2/asks" || got.Differences[0].Caller != "cookie" || got.Differences[0].Where != "table asks column words" {
		t.Errorf("differences: %+v, want the one difference charged to POST /api/v2/asks as cookie", got.Differences)
	}
	summary := got.markdown()
	for _, named := range []string{"GET /api/v2/hidden", "PUT /api/v2/asks/{id}/hold", "issues", "projects", "table asks column words",
		"header Date, 3 times: ", "table asks column id, 1 time: POST /api/v2/asks",
		"a trailer and the Transfer-Encoding are in none of them", "a lone Pragma: no-cache", "what the servers publish at their boot"} {
		if !strings.Contains(summary, named) {
			t.Errorf("the summary names no %q:\n%s", named, summary)
		}
	}
}

// A subject limits what the report names as not covered to its own routes and tables, and the
// fields of its own tables; a difference on any route is reported whole.
func TestASubjectLimitsWhatTheReportNamesAsNotCoveredButNotItsDifferences(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{
		{Method: "GET", Pattern: "/api/v2/asks", Driven: true},
		{Method: "POST", Pattern: "/api/v2/asks", Writes: true, Driven: true},
		{Method: "GET", Pattern: "/api/v2/issues", Driven: true},
	}
	run := &runLog{
		Requests: []sidebyside.Request{{World: "writes", Mount: "POST /api/v2/asks", Caller: "cookie", Writes: true}},
		Changed:  map[string]bool{},
		Passed: []comparison.Passed{
			{Why: "sent", LeftOut: true, Place: "header Date", Route: "GET /api/v2/issues", Count: 1},
			{Why: "sent", LeftOut: true, Place: "header Date", Route: "POST /api/v2/asks", Count: 1},
			{Why: "encoded", LeftOut: true, Place: "table doc_updates column update", Table: "doc_updates", Route: "POST /api/v2/asks", Count: 1},
		},
		Differences: []comparison.Difference{{Request: 0, Where: "table issues column title", Row: "key=A-1", Base: `"a"`, Head: `"b"`}},
	}
	of, err := readSubject(writeSubject(t, `{"name":"asks","routes":["ANY /api/v2/asks"],"tables":["asks"]}`), input)
	if err != nil {
		t.Fatal(err)
	}
	got := newReport(input, []string{"asks", "doc_updates", "issues"}, run, of)
	if want := []notCovered{{What: "GET /api/v2/asks", Why: "the recorder built no request for it"}}; !slices.Equal(got.NotSent, want) {
		t.Errorf("routes sent nothing: %+v, want only the subject's %+v", got.NotSent, want)
	}
	if want := []string{"asks"}; !slices.Equal(got.UnchangedTables, want) {
		t.Errorf("tables no request changed: %q, want only the subject's %q", got.UnchangedTables, want)
	}
	if want := []passedField{{Why: "sent", LeftOut: true, Place: "header Date", Routes: []string{"POST /api/v2/asks"}, Count: 1}}; !reflect.DeepEqual(got.Passed, want) {
		t.Errorf("fields let pass: %+v, want only those of the subject's routes and tables, %+v", got.Passed, want)
	}
	if len(got.Differences) != 1 || got.Differences[0].Where != "table issues column title" {
		t.Errorf("differences: %+v, want the difference in issues, a table outside the subject", got.Differences)
	}
	if summary := got.markdown(); !strings.Contains(summary, "Subject `asks`") {
		t.Errorf("the summary does not name its subject:\n%s", summary)
	}
}

// A rule that the run names with its requests judged each by what one request wrote, so the report names each
// use of it whatever the subject is, by the request's number in the whole run.
func TestARuleNamedByItsRequestsIsNamedWhateverTheSubject(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{{Method: "POST", Pattern: "/api/v2/asks", Writes: true, Driven: true}, {Method: "PATCH", Pattern: "/api/v2/issues/{key}", Writes: true, Driven: true}}
	const route, mark, batch = "PATCH /api/v2/issues/{key}", "which transaction clears the mark", "how many batches wrote a row"
	requests := []sidebyside.Request{{World: "writes", Mount: "POST /api/v2/asks", Caller: "cookie"}, {World: "writes", Mount: route, Caller: "cookie"}}
	first, second := newRunLog(nil), newRunLog(nil)
	first.Requests, second.Requests = requests, requests
	first.Passed = []comparison.Passed{
		{Rule: mark, Why: "marked", Place: "table doc_settlements_pending artifact_id=1", Table: "doc_settlements_pending", Route: route, ByRequest: true, Request: 1, Count: 1},
		{Rule: batch, Why: "queued", Place: "table search_items", Table: "search_items", Route: route, ByRequest: true, Request: 1, Count: 2},
		{Rule: "a generated id", Why: "random", Place: "table issues column id", Table: "issues", Route: route, Count: 1},
	}
	second.Passed = []comparison.Passed{{Rule: batch, Why: "queued", Place: "table search_items", Table: "search_items", Route: route, ByRequest: true, Request: 1, Count: 1}}
	of, err := readSubject(writeSubject(t, `{"name":"asks","routes":["ANY /api/v2/asks"],"tables":["asks"]}`), input)
	if err != nil {
		t.Fatal(err)
	}
	whole := joinRuns([]worldRun{{name: "one", log: first}, {name: "two", log: second}})
	got := newReport(input, []string{"asks"}, whole.log, of)
	want := []passedField{
		{Rule: batch, Why: "queued", Place: "table search_items", Routes: []string{route}, Requests: []int{1, 3}, Count: 3},
		{Rule: mark, Why: "marked", Place: "table doc_settlements_pending artifact_id=1", Routes: []string{route}, Requests: []int{1}, Count: 1},
	}
	if !reflect.DeepEqual(got.Passed, want) {
		t.Errorf("rules named: %+v, want %+v", got.Passed, want)
	}
	summary := got.markdown()
	for _, said := range []string{batch + ": queued.", mark + ": marked.", "table search_items, 3 times: " + route + "; at the requests 1, 3", "artifact_id=1, 1 time: " + route + "; at the requests 1\n"} {
		if !strings.Contains(summary, said) {
			t.Errorf("the summary does not say %q:\n%s", said, summary)
		}
	}
}

// A subject's route that names no mount, or a table the run does not have, is refused, as a
// mistyped one.
func TestASubjectThatNamesNothingIsRefused(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{{Method: "GET", Pattern: "/api/v2/asks", Driven: true}}
	for _, text := range []string{
		`{"name":"asks","routes":["GET /api/v2/askz"],"tables":["asks"]}`,
		`{"name":"asks","routes":["GET /api/v2/asks"],"tables":["askz"]}`,
		`{"name":"asks","routes":["GET /api/v2/asks"],"tables":["asks"],"other":1}`,
	} {
		of, err := readSubject(writeSubject(t, text), input)
		if err == nil {
			err = of.holds([]string{"asks", "issues"})
		}
		if err == nil {
			t.Errorf("the subject %s was read, want it refused", text)
		}
	}
}

// A report of a run that --route filtered says so at its top, so that it cannot pass for a record.
func TestAFilteredRunsReportSaysSoAtItsTop(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{{Method: "GET", Pattern: "/api/v2/asks", Driven: true}}
	run := &runLog{Changed: map[string]bool{}, Requests: []sidebyside.Request{{World: "reads", Mount: "GET /api/v2/asks", Caller: "cookie"}}}
	summary := newReport(input, nil, run, scope{filter: []string{"GET /api/v2/asks"}}).markdown()
	head, _, _ := strings.Cut(summary, "**No difference.**")
	if !strings.Contains(head, "--route") || !strings.Contains(head, "no record") {
		t.Errorf("the summary's top does not say that --route filtered the run:\n%s", summary)
	}
	if whole := newReport(input, nil, run, scope{}).markdown(); strings.Contains(whole, "no record") {
		t.Errorf("the summary of an unfiltered run says it is no record:\n%s", whole)
	}
}

func writeSubject(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "subject.json")
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestTheReportChargesABootDifferenceToItsWorldAndGivesTheRecordersReason(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{
		{Method: "GET", Pattern: "/api/v2/asks", Driven: true},
		{Method: "GET", Pattern: "/api/v2/broken", Driven: true},
	}
	run := &runLog{
		Requests: []sidebyside.Request{{World: "reads, test hooks off", Mount: "GET /api/v2/asks", Caller: "cookie"}},
		Changed:  map[string]bool{},
		Owed:     map[string]map[string]bool{},
		Unbuilt: []sidebyside.Unbuilt{
			{World: "reads", Mount: "GET /api/v2/broken", Reason: "its drive failed to build its request"},
			{World: "writes", Mount: "GET /api/v2/asks", Step: "one by its slug", Reason: "its tour step failed"},
			{World: "hooks", Mount: "GET /api/v2/asks", Reason: "its drive failed"},
		},
		Differences: []comparison.Difference{
			{Request: comparison.AtBoot, World: "writes, test hooks off", Where: "table issues column title", Base: `"a"`, Head: `"b"`},
			{Request: 1, World: "reads, test hooks off", Where: "table made_later", Base: "inserted", Head: comparison.Absent},
		},
	}
	got := newReport(input, nil, run, scope{})
	wantUnsent := []notCovered{
		{What: "GET /api/v2/asks", Why: "its drive failed (on hooks)"},
		{What: "GET /api/v2/asks step one by its slug", Why: "its tour step failed (on writes)"},
		{What: "GET /api/v2/broken", Why: "its drive failed to build its request (on reads)"},
	}
	if !slices.Equal(got.NotSent, wantUnsent) {
		t.Errorf("drives sent nothing: %+v, want %+v: a route sent by one drive still names the drive that failed", got.NotSent, wantUnsent)
	}
	if len(got.Differences) != 2 {
		t.Fatalf("differences: %+v, want two", got.Differences)
	}
	if boot := got.Differences[0]; boot.Route != "(the servers' boot)" || boot.World != "writes, test hooks off" {
		t.Errorf("the boot's difference: %+v, want it charged to the boot of its world", boot)
	}
	if end := got.Differences[1]; end.Route != "(after the last request)" || end.World != "reads, test hooks off" {
		t.Errorf("the end's difference: %+v, want it charged to the end of the run of its world", end)
	}
}

// One event the head leaves out shifts the number of every later event, so the differences of the
// requests after it outnumber the fault's own. The report leads with the first request that differs
// and all it names, then counts the differences by where they are, before the full list.
func TestTheReportLeadsWithTheFirstDifferenceAndCountsTheCascadeAfterIt(t *testing.T) {
	t.Parallel()
	const route = "PUT /api/v2/asks/{id}/followers/{session_id}"
	input := []sidebyside.Mount{{Method: "PUT", Pattern: "/api/v2/asks/{id}/followers/{session_id}", Writes: true, Driven: true}}
	run := &runLog{
		Requests: []sidebyside.Request{
			{World: "writes", Mount: route, Caller: "none", Writes: true},
			{World: "writes", Mount: route, Caller: "cookie", Writes: true, Method: "PUT", Target: "/api/v2/asks/a/followers/s"},
			{World: "writes", Mount: route, Caller: "iap", Setup: 1, Writes: true, Method: "POST", Target: "/api/v1/issues"},
			{World: "writes", Mount: route, Caller: "iap", Writes: true, Method: "PUT", Target: "/api/v2/asks/b/followers/s"},
		},
		Changed: map[string]bool{},
		Owed:    map[string]map[string]bool{},
		Differences: []comparison.Difference{
			{Request: 1, Where: "body /write_recipients/event_ids/0", Base: "57", Head: comparison.Absent},
			{Request: 1, Where: "event ask.follower_added #3 of issue T-1", Base: "written", Head: comparison.Absent},
			{Request: 1, Where: "table graph_tuples", Row: "seq=1457", Base: "inserted", Head: comparison.Absent},
			{Request: 2, Where: "published outbox /0/dedupe_key", Base: `"dispatch-58"`, Head: `"dispatch-57"`},
			{Request: 2, Where: "table graph_tuples column source_event", Row: "seq=1460", Base: "58", Head: "57"},
			{Request: 2, Where: "table graph_tuples column source_event", Row: "seq=1461", Base: "58", Head: "57"},
			{Request: 3, Where: "body /write_recipients/event_ids/0", Base: "59", Head: "58"},
			{Request: 3, Where: "event ask.follower_added #4 of issue T-2 column id", Base: "59", Head: "58"},
			{Request: 3, Where: "published outbox /1/dedupe_key", Base: `"dispatch-59"`, Head: `"dispatch-58"`},
			{Request: 3, Where: "table graph_tuples column source_event", Row: "seq=1470", Base: "59", Head: "58"},
		},
	}
	got := newReport(input, nil, run, scope{})
	var first []string
	for _, found := range got.First {
		first = append(first, found.Where)
	}
	if want := []string{"body /write_recipients/event_ids/0", "event ask.follower_added #3 of issue T-1", "table graph_tuples"}; !slices.Equal(first, want) {
		t.Errorf("the first difference names %q, want every difference of request 1: %q", first, want)
	}
	if len(got.First) > 0 && (got.First[0].Route != route || got.First[0].Caller != "cookie" || got.First[0].Request != 1) {
		t.Errorf("the first difference is charged to %+v, want request 1 of %s as cookie", got.First[0], route)
	}
	wantTally := []tallied{
		{Where: "body /write_recipients/event_ids/*", Differences: 2, First: 1, Last: 3},
		{Where: "event ask.follower_added", Differences: 1, First: 1, Last: 1},
		{Where: "table graph_tuples", Differences: 1, First: 1, Last: 1},
		{Where: "published outbox /*/dedupe_key", Differences: 2, First: 2, Last: 3},
		{Where: "table graph_tuples column source_event", Differences: 3, First: 2, Last: 3},
		{Where: "event ask.follower_added column id", Differences: 1, First: 3, Last: 3},
	}
	if !slices.Equal(got.Tally, wantTally) {
		t.Errorf("the differences counted by where they are:\n%+v\nwant\n%+v", got.Tally, wantTally)
	}
	if len(got.Differences) != len(run.Differences) {
		t.Errorf("the report lists %d differences, want all %d", len(got.Differences), len(run.Differences))
	}
	summary := got.markdown()
	firstAt := strings.Index(summary, "## The first difference")
	tallyAt := strings.Index(summary, "## Differences by where they are")
	listAt := strings.Index(summary, "## Every difference")
	if firstAt < 0 || tallyAt < firstAt || listAt < tallyAt {
		t.Fatalf("the summary does not lead with the first difference, then the count, then the list:\n%s", summary)
	}
	for _, want := range []string{
		"- event ask.follower_added #3 of issue T-1: base `written`, head `(absent)`",
		"- table graph_tuples column source_event: 3 differences, requests 2 to 3",
		"- event ask.follower_added: 1 difference, request 1",
	} {
		if !strings.Contains(summary[firstAt:listAt], want) {
			t.Errorf("the summary's head holds no line %q:\n%s", want, summary[:listAt])
		}
	}
	if listed := strings.Count(summary[listAt:], "\n- request "); listed != len(run.Differences) {
		t.Errorf("the full list holds %d lines, want %d:\n%s", listed, len(run.Differences), summary[listAt:])
	}
}

func TestTheReportNamesTheRuleThatAPathValuePassesBy(t *testing.T) {
	t.Parallel()
	const left, right = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c0", "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4"
	run := onePlainRequest()
	run.SetPathValues(left, right)
	found, err := run.Answers(jsonAnswer(404, `{"error":"no comment is `+left+`"}`), jsonAnswer(404, `{"error":"no comment is `+right+`"}`))
	if err != nil || len(found) != 0 {
		t.Fatalf("the two refusals differ in %+v, %v; want no difference", found, err)
	}
	summary := newReport(nil, nil, &runLog{Passed: run.Passed()}, scope{}).markdown()
	if _, rule, named := strings.Cut(summary, "- a path value in another form: "); !named || !strings.Contains(rule, "body /error, 1 time: ") {
		t.Errorf("the report does not name the rule and its place:\n%s", summary)
	}
}
