package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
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
		Changed: map[string]bool{"asks": true, "events": true, "duty_holds": true},
		Owed:    map[string]map[string]bool{"POST /api/v2/asks": {"search_items_queue": true}},
		Differences: []difference{
			{Request: 2, Where: "table asks column words", Row: "id=1", Base: `"a"`, Head: `"b"`},
		},
	}
	got := newReport(input, []string{"asks", "duty_holds", "events", "issues", "projects"}, run)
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
	leftOut := map[string]bool{}
	for _, field := range got.LeftOut {
		leftOut[field.What] = field.Why != ""
	}
	for _, what := range []string{"header Date", "header Traceparent", "header Etag", "table duty_holds"} {
		if !leftOut[what] {
			t.Errorf("the fields left out name no %q with its reason: %+v", what, got.LeftOut)
		}
	}
	if len(got.Differences) != 1 || got.Differences[0].Route != "POST /api/v2/asks" || got.Differences[0].Caller != "cookie" || got.Differences[0].Where != "table asks column words" {
		t.Errorf("differences: %+v, want the one difference charged to POST /api/v2/asks as cookie", got.Differences)
	}
	summary := got.markdown()
	for _, named := range []string{"GET /api/v2/hidden", "PUT /api/v2/asks/{id}/hold", "issues", "projects", "table asks column words", "header Date"} {
		if !strings.Contains(summary, named) {
			t.Errorf("the summary names no %q:\n%s", named, summary)
		}
	}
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
		Unbuilt:  map[string]string{"GET /api/v2/broken": "its drive failed to build its request"},
		Differences: []difference{
			{Request: atBoot, World: "writes, test hooks off", Where: "table issues column title", Base: `"a"`, Head: `"b"`},
			{Request: 1, World: "reads, test hooks off", Where: "table made_later", Base: "inserted", Head: absent},
		},
	}
	got := newReport(input, nil, run)
	if want := []notCovered{{What: "GET /api/v2/broken", Why: "its drive failed to build its request"}}; !slices.Equal(got.NotSent, want) {
		t.Errorf("routes sent nothing: %+v, want %+v", got.NotSent, want)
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
