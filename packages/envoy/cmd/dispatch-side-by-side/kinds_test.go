package main

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func everyKind(route string, without ...sidebyside.Kind) []sidebyside.Request {
	var requests []sidebyside.Request
	for _, kind := range append(slices.Clone(sidebyside.DeclaredKinds), sidebyside.KindGuard) {
		if !slices.Contains(without, kind) {
			requests = append(requests, sidebyside.Request{World: "writes", Mount: route, Caller: "cookie", Kind: kind})
		}
	}
	return requests
}

func TestTheReportCountsTheRequestsByRouteAndKind(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{{Method: "GET", Pattern: "/api/v2/asks", Driven: true}, {Method: "POST", Pattern: "/api/v2/asks", Driven: true}}
	requests := append(everyKind("GET /api/v2/asks", sidebyside.KindPastLimit),
		sidebyside.Request{World: "reads", Mount: "GET /api/v2/asks", Caller: "none", Kind: sidebyside.KindCaller},
		sidebyside.Request{World: "reads", Mount: "GET /api/v2/asks", Caller: "cookie", Kind: sidebyside.KindSession, Detail: "again"},
		sidebyside.Request{World: "reads", Mount: "GET /api/v2/asks", Caller: "cookie", Kind: sidebyside.KindHeader, Detail: "Dispatch-Trees: 1"},
		sidebyside.Request{World: "writes", Mount: "POST /api/v2/asks", Caller: "cookie", Setup: 1, Kind: sidebyside.KindSession},
		sidebyside.Request{World: "writes", Mount: "POST /api/v2/asks", Caller: "cookie", Kind: sidebyside.KindCaller},
	)
	run := &runLog{Requests: requests, Changed: map[string]bool{},
		Unmade: []sidebyside.UnmadeFor{{Mount: "GET /api/v2/asks", Unmade: sidebyside.Unmade{Kind: sidebyside.KindPastLimit, Reason: "it takes no body"}}}}
	got := newReport(input, nil, run, scope{})
	count := func(route string, kind sidebyside.Kind) int {
		for _, sent := range got.RouteKinds {
			if sent.Route == route {
				return sent.Kinds[kind]
			}
		}
		return 0
	}
	if caller, session, setup := count("GET /api/v2/asks", sidebyside.KindCaller), count("GET /api/v2/asks", sidebyside.KindSession), count("POST /api/v2/asks", sidebyside.KindSession); caller != 1 || session != 2 || setup != 0 {
		t.Errorf("the read is counted %d as each caller and %d with ?session=, the write's Setup %d; want 1, 2 and 0", caller, session, setup)
	}
	at := slices.IndexFunc(got.Kinds, func(total kindTotal) bool { return total.Kind == sidebyside.KindSession })
	if at < 0 || got.Kinds[at] != (kindTotal{Kind: sidebyside.KindSession, Requests: 2, Setups: 1, Routes: 1}) {
		t.Errorf("the kinds are counted %+v, want ?session= sent twice to one route, with one Setup request", got.Kinds)
	}
	if exit, why := got.verdict(); exit != 0 {
		t.Errorf("a run in which each kind was sent or named exits %d: %s", exit, why)
	}
	summary := got.markdown()
	for _, named := range []string{"it takes no body", string(sidebyside.KindPastLimit), "GET /api/v2/asks (", "(Dispatch-Trees: 1)"} {
		if !strings.Contains(summary, named) {
			t.Errorf("the summary names no %q:\n%s", named, summary)
		}
	}
}

// The report counts what the base answered each route's own requests, by status class.
func TestTheReportCountsTheBasesAnswersByRouteAndStatusClass(t *testing.T) {
	t.Parallel()
	const asks = "GET /api/v2/asks"
	run := &runLog{Changed: map[string]bool{},
		Requests: []sidebyside.Request{{Mount: asks, Kind: sidebyside.KindCaller, Setup: 1}, {Mount: asks, Kind: sidebyside.KindCaller}, {Mount: asks, Kind: sidebyside.KindMix},
			{Mount: asks, State: &sidebyside.State{}}, {Mount: asks, Kind: sidebyside.KindUnknownKey}},
		Answered: []baseAnswer{{Status: 201}, {Status: 200}, {Status: 304}, {}, {Status: 400}}}
	got := newReport([]sidebyside.Mount{{Method: "GET", Pattern: "/api/v2/asks", Driven: true}}, nil, run, scope{})
	if len(got.RouteKinds) != 1 || classesSaid(got.RouteKinds[0].Answered) != "2xx 1, 3xx 1, 4xx 1" {
		t.Errorf("the routes are counted %+v, want one with 2xx 1, 3xx 1 and 4xx 1", got.RouteKinds)
	}
	if summary := got.markdown(); !strings.Contains(summary, asks+" (2xx 1, 3xx 1, 4xx 1): ") {
		t.Errorf("the summary does not give the route's answers by status class:\n%s", summary)
	}
}

// A route sent some generated requests and neither sent nor named another kind is a gap no reader
// would see, so the run fails and names it.
func TestAKindNeitherSentNorNamedFailsTheRun(t *testing.T) {
	t.Parallel()
	input := []sidebyside.Mount{{Method: "GET", Pattern: "/api/v2/asks", Driven: true}, {Method: "GET", Pattern: "/api/v2/issues", Driven: true}}
	run := &runLog{Changed: map[string]bool{}, Requests: append(everyKind("GET /api/v2/asks", sidebyside.KindMissingRecord),
		sidebyside.Request{World: "reads", Mount: "GET /api/v2/issues", Caller: "cookie", Kind: sidebyside.KindCaller})}
	got := newReport(input, nil, run, scope{})
	if exit, why := got.verdict(); exit != 2 || !strings.Contains(why, "neither sent nor named") {
		t.Errorf("the run exits %d: %s; want 2 for the kind neither sent nor named", exit, why)
	}
	if summary := got.markdown(); !strings.Contains(summary, "GET /api/v2/asks: "+string(sidebyside.KindMissingRecord)) {
		t.Errorf("the summary does not name the route and the kind:\n%s", summary)
	}
}

// A refusal a route declares and no request of the run got is named with its reason, by its code or
// by the shape of its body; one the base answered is not.
func TestADeclaredRefusalNoRequestGotIsNamed(t *testing.T) {
	t.Parallel()
	ask := sidebyside.Mount{Method: "PUT", Pattern: "/api/v2/asks/{id}/state", Driven: true, Refusals: []sidebyside.Refusal{
		{Status: 404, Code: "ASK_NOT_FOUND"}, {Status: 500, Code: "INTERNAL_ERROR"}, {Status: 409, Code: "ASK_CLOSED"},
		{Status: 409, Shape: "specFormError", Members: []string{"code", "texts"}}, {Status: 410, Shape: "artifactDeletedBody", Members: []string{"code", "deleted_at"}},
	}}
	run := &runLog{Changed: map[string]bool{},
		Requests: []sidebyside.Request{{Mount: ask.Name(), Kind: sidebyside.KindCaller}, {Mount: ask.Name(), Kind: sidebyside.KindCaller}, {Mount: ask.Name(), Kind: sidebyside.KindCaller},
			{Mount: "GET /api/v2/asks", Kind: sidebyside.KindCaller}},
		Answered: []baseAnswer{answeredBy(jsonAnswer(404, `{"code":"ASK_NOT_FOUND"}`)), answeredBy(jsonAnswer(410, `{"code":"ARTIFACT_DELETED","deleted_at":"x"}`)),
			answeredBy(jsonAnswer(409, `{"code":"ASK_ANSWERED"}`)), answeredBy(jsonAnswer(409, `{"code":"ASK_CLOSED"}`))}}
	got := newReport([]sidebyside.Mount{ask}, nil, run, scope{})
	named := map[string]string{}
	for _, missing := range got.Unrefused {
		named[missing.Refusal] = missing.Why
		if !slices.Equal(missing.Routes, []string{ask.Name()}) {
			t.Errorf("%s is named for the routes %q, want %s", missing.Refusal, missing.Routes, ask.Name())
		}
	}
	if len(named) != 3 || !strings.Contains(named["500 INTERNAL_ERROR"], "server fault") || named["409 ASK_CLOSED"] == "" || named["409 specFormError"] == "" {
		t.Errorf("the refusals no request got are %v, want INTERNAL_ERROR as a server fault, ASK_CLOSED and the specFormError body", named)
	}
	if summary := got.markdown(); !strings.Contains(summary, "409 ASK_CLOSED") {
		t.Errorf("the summary does not name the refusal:\n%s", summary)
	}
}

// A refusal the run holds no request for is a gap. One it does send a request for, and that the base
// answers otherwise, is named with that answer, and a server's fault by what it is.
func TestARefusalTheRunHoldsNoRequestForIsNamedAsAGap(t *testing.T) {
	t.Parallel()
	write := sidebyside.Mount{Method: "PATCH", Pattern: "/api/v2/comments/{id}", Driven: true, Refusals: []sidebyside.Refusal{
		{Status: 409, Code: "ISSUE_CLOSED"}, {Status: 400, Code: "LABELS_INPUT"}, {Status: 409, Code: "KEY_IN_FLIGHT"}, {Status: 403, Code: "SIGN_IN_REQUIRED"},
		{Status: 400, Code: "INVALID_LIMIT"}, {Status: 400, Code: "INVALID_QUERY"}, {Status: 400, Code: "NUL_CHARACTER"}, {Status: 400, Code: "INVALID_UTF8"},
	}}
	run := &runLog{Changed: map[string]bool{},
		Requests: []sidebyside.Request{{Mount: write.Name(), Kind: sidebyside.KindRefusal, Detail: sidebyside.StateClosedIssue, Caller: "cookie"},
			{Mount: write.Name(), Kind: sidebyside.KindCaller, Caller: "service-only"}, {Mount: write.Name(), Kind: sidebyside.KindWrongValue, Caller: "cookie"},
			{Mount: write.Name(), Kind: sidebyside.KindPathForm, Caller: "cookie"}},
		Answered: []baseAnswer{answeredBy(jsonAnswer(200, `{}`)), answeredBy(jsonAnswer(403, `{"code":"OAUTH_SCOPE_REQUIRED"}`)),
			answeredBy(jsonAnswer(204, ``)), answeredBy(jsonAnswer(404, `{"code":"COMMENT_NOT_FOUND"}`))}}
	got := newReport([]sidebyside.Mount{write}, nil, run, scope{})
	why := map[string]unrefused{}
	for _, missing := range got.Unrefused {
		why[missing.Refusal] = missing
	}
	for refusal, want := range map[string]unrefused{
		"409 ISSUE_CLOSED":     {Why: "answered 200"},
		"403 SIGN_IN_REQUIRED": {Why: "answered 403 OAUTH_SCOPE_REQUIRED"},
		"409 KEY_IN_FLIGHT":    {Why: "a race"},
		"400 INVALID_LIMIT":    {Why: "answered 204"},
		"400 INVALID_QUERY":    {Why: "answered 204"},
		"400 NUL_CHARACTER":    {Why: "answered 204 or 404 COMMENT_NOT_FOUND"},
		"400 INVALID_UTF8":     {Why: "answered 204 or 404 COMMENT_NOT_FOUND"},
		"400 LABELS_INPUT":     {Why: "holds no request", Gap: true},
	} {
		if named := why[refusal]; named.Gap != want.Gap || !strings.Contains(named.Why, want.Why) {
			t.Errorf("%s is named %+v, want %q and the gap %v", refusal, named, want.Why, want.Gap)
		}
	}
	summary := got.markdown()
	gaps, rest, split := strings.Cut(summary, "## Refusals a route declares and no request can get")
	if !split || !strings.Contains(gaps, "LABELS_INPUT") || strings.Contains(rest, "LABELS_INPUT") || !strings.Contains(rest, "KEY_IN_FLIGHT") {
		t.Errorf("the summary does not list the gap apart:\n%s", summary)
	}
}

// A recorded pad makes the body each side is sent, and a compressed answer is compared as what it
// holds, with its Content-Encoding.
func TestASideIsSentTheLongBodyAndItsCompressedAnswerIsRead(t *testing.T) {
	t.Parallel()
	served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Encoding", "gzip")
		packed := gzip.NewWriter(w)
		_, _ = packed.Write(bytes.ToUpper(body))
		_ = packed.Close()
	}))
	testcleanup.Add(t, served.Close)
	oneSide := newSide(comparison.Base)
	oneSide.servers = map[string]string{"": served.URL}
	got, err := oneSide.send(t.Context(), newClient(), sidebyside.Request{Method: http.MethodPost, Target: "/", Body: []byte(`{"a":1}`),
		Pad: &sidebyside.Pad{At: 1, Count: 3, Filler: " "}, Header: http.Header{"Accept-Encoding": {"gzip"}}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Body) != `{   "A":1}` || got.Header.Get("Content-Encoding") != "gzip" {
		t.Errorf("the side answered %q with the encoding %q, want the long body upper-cased, read, and gzip still named", got.Body, got.Header.Get("Content-Encoding"))
	}
}
