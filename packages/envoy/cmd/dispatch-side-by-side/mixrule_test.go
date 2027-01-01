package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside/comparison"
)

func mixedRun(answers map[string][]comparison.Answer) (*runLog, []sidebyside.Mount, *planned) {
	run := &runLog{Changed: map[string]bool{}}
	given := &planned{plan: sidebyside.Plan{Mix: "mixsum"}, sum: "plansum"}
	var input []sidebyside.Mount
	for route, got := range answers {
		method, pattern, _ := strings.Cut(route, " ")
		input = append(input, sidebyside.Mount{Method: method, Pattern: pattern, Driven: true})
		given.plan.Routes = append(given.plan.Routes, sidebyside.PlanRoute{Method: method, Pattern: pattern, Statuses: map[string]int{"2xx": 9, "4xx": 1}})
		for _, each := range got {
			run.Requests = append(run.Requests, sidebyside.Request{World: "reads", Mount: route, Kind: sidebyside.KindMix, Caller: "cookie"})
			run.Answered = append(run.Answered, answeredBy(each))
		}
	}
	return run, input, given
}

func reportOf(run *runLog, input []sidebyside.Mount, given *planned, exempt map[string]exemption) report {
	r := newReport(input, nil, run, scope{})
	r.mixReport = newMixReport(input, run, given, exempt)
	return r
}

// A route production answered 2xx and whose planned requests all missed reached no handler, or none
// that the run can tell, so two sides that agree there show nothing.
func TestAMixedRouteThatNoRequestReachesFailsTheRun(t *testing.T) {
	t.Parallel()
	ok, missing := jsonAnswer(200, `{}`), jsonAnswer(404, `{"code":"ISSUE_NOT_FOUND"}`)
	run, input, given := mixedRun(map[string][]comparison.Answer{
		"GET /api/v1/issues/{key}":        {missing, missing},
		"GET /api/v1/issues/{key}/events": {missing, ok},
	})
	got := reportOf(run, input, given, nil)
	if exit, why := got.verdict(); exit != 2 || !strings.Contains(why, "mix") {
		t.Errorf("the run exits %d: %s; want 2 for the route of the mix it did not reach", exit, why)
	}
	if len(got.Unreached) != 1 || got.Unreached[0].What != "GET /api/v1/issues/{key}" || !strings.Contains(got.Unreached[0].Why, "4xx 2") {
		t.Errorf("the routes not reached are %+v, want GET /api/v1/issues/{key} with its two 4xx", got.Unreached)
	}
	summary := got.markdown()
	for _, named := range []string{"mixsum", "plansum", "| GET /api/v1/issues/{key}/events | 2xx 1, 4xx 1 |"} {
		if !strings.Contains(summary, named) {
			t.Errorf("the summary names no %q:\n%s", named, summary)
		}
	}
}

// An exempt route shows by its named answer that its handler ran: where none of its requests got
// that answer, it was not reached either.
func TestAnExemptRouteIsHeldToTheAnswerItNames(t *testing.T) {
	t.Parallel()
	const route = "POST /api/v2/forward"
	exempt := map[string]exemption{route: {Status: 400, Code: "INVALID_QUERY", Why: "the mix records no query"}}
	refused, unauthorized := jsonAnswer(400, `{"code":"INVALID_QUERY"}`), jsonAnswer(401, `{"code":"NO_IDENTITY"}`)
	run, input, given := mixedRun(map[string][]comparison.Answer{route: {refused, unauthorized}})
	got := reportOf(run, input, given, exempt)
	if exit, why := got.verdict(); exit != 0 || got.Routes[0].Shown != 1 {
		t.Errorf("an exempt route whose handler answered one request exits %d: %s, with %d of its answers, want 0 and 1", exit, why, got.Routes[0].Shown)
	}
	run, input, given = mixedRun(map[string][]comparison.Answer{route: {unauthorized, unauthorized}})
	got = reportOf(run, input, given, exempt)
	if exit, _ := got.verdict(); exit != 2 || len(got.Unreached) != 1 || !strings.Contains(got.Unreached[0].Why, "INVALID_QUERY") {
		t.Errorf("an exempt route whose requests all got 401 exits %d and names %+v, want 2 and the answer it lacks", exit, got.Unreached)
	}
}

func TestASocketOfTheMixThatNeverOpensFailsTheRun(t *testing.T) {
	t.Parallel()
	const socket = "GET /ws/doc/{room}"
	opened, missing := comparison.Answer{Status: http.StatusSwitchingProtocols}, jsonAnswer(404, `{"code":"NOT_FOUND"}`)
	refused := opened
	refused.Refused = "websocket: bad handshake"
	for _, of := range []struct {
		name    string
		answers []comparison.Answer
		exit    int
		said    string
	}{
		{"never opened", []comparison.Answer{missing, missing}, 2, "holds 1xx answers of it, and the base answered none of its 2 planned requests so: 4xx 2"},
		{"opened once", []comparison.Answer{missing, opened}, 0, ""},
		{"the client never took", []comparison.Answer{missing, refused}, 2, "so: 4xx 1, refused 1xx 1"},
	} {
		run, input, given := mixedRun(map[string][]comparison.Answer{socket: of.answers})
		given.plan.Routes[0].Statuses = map[string]int{"1xx": 9}
		got := reportOf(run, input, given, nil)
		if exit, why := got.verdict(); exit != of.exit || (len(got.Unreached) == 1) != (of.exit == 2) ||
			of.exit == 2 && !strings.Contains(got.Unreached[0].Why, of.said) {
			t.Errorf("a socket of the mix that %s exits %d: %s, and the routes not reached are %+v; want %d and %q", of.name, exit, why, got.Unreached, of.exit, of.said)
		}
	}
}

func TestAnExemptionByARefusedCredentialIsRefusedAtTheStart(t *testing.T) {
	t.Parallel()
	for _, of := range []exemption{
		{Status: http.StatusUnauthorized, Code: "NO_IDENTITY", Why: "why"}, {Status: http.StatusForbidden, Code: "PROJECT_SCOPE", Why: "why"},
		{Status: http.StatusNotFound, Why: "why"}, {Status: http.StatusNotFound, Code: "NOT_FOUND"}, {Status: http.StatusOK, Code: "OK", Why: "why"},
	} {
		if err := checkExempt(map[string]exemption{"GET /api/v1/issues": of}); err == nil {
			t.Errorf("the exemption %+v is taken, want it refused", of)
		}
	}
	if err := checkExempt(map[string]exemption{"GET /api/v1/issues": {Status: 404, Code: "GITHUB_PATH_REFUSED", Why: "why"}}); err != nil {
		t.Errorf("an exemption by the handler's own refusal is refused: %v", err)
	}
	if err := checkExempt(mixExempt); err != nil {
		t.Errorf("the program's own list is refused: %v", err)
	}
}

// The report says what of the mix the run sent nothing, and which of its routes the mix does not hold.
func TestTheReportNamesWhatTheMixAndTheRunDoNotShare(t *testing.T) {
	t.Parallel()
	run, input, given := mixedRun(map[string][]comparison.Answer{"GET /api/v1/issues": {jsonAnswer(200, `[]`)}})
	given.plan.Mixed, given.plan.LeftOut = 5, sidebyside.LeftOut{Routes: 3, Answers: 70, PathValues: 12, CallerKinds: 2, QueryForms: 4}
	given.plan.Routes = append(given.plan.Routes, sidebyside.PlanRoute{Method: "GET", Pattern: "/api/github/rest/"},
		sidebyside.PlanRoute{Method: "GET", Pattern: "/api/v2/moved-away"})
	input = append(input, sidebyside.Mount{Method: "GET", Pattern: "/api/v2/lenses", Driven: true}, sidebyside.Mount{Method: "POST", Pattern: "/api/v1/_test/x", Hook: true})
	got := reportOf(run, input, given, nil)
	if len(got.Elsewhere) != 2 || got.Elsewhere[0].What != "GET /api/github/rest/" || got.Elsewhere[1].What != "GET /api/v2/moved-away" ||
		got.Elsewhere[0].Why == "" || got.Elsewhere[1].Why == "" {
		t.Errorf("the mix's routes sent nothing are %+v, want GET /api/github/rest/ and the route no server of the run serves, each with its reason", got.Elsewhere)
	}
	if !slices.Equal(got.Unmixed, []string{"GET /api/v2/lenses"}) {
		t.Errorf("the routes the mix does not hold are %q, want GET /api/v2/lenses", got.Unmixed)
	}
	summary := got.markdown()
	for _, named := range []string{"3 of the mix's 5 routes", "1 of them served here", "3 routes", "70 answers", "12 path values", "2 caller kinds", "4 query forms"} {
		if !strings.Contains(summary, named) {
			t.Errorf("the summary does not say %q of what the plan leaves out:\n%s", named, summary)
		}
	}
}
