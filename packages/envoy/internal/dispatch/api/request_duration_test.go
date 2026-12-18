package api

import (
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// slowWrite is how long each write of the slow writer takes on the server's clock: the boundary
// between a response timed to its first byte (less than it) and one timed to the end of its last
// write (at least it).
const slowWrite = time.Second

// slowWriter is a response writer whose every Write and Flush takes slowWrite on clock, as a
// slow client's does, the time passing before the bytes go.
type slowWriter struct {
	*httptest.ResponseRecorder
	clock *clocktest.Fake
}

func (w *slowWriter) Write(body []byte) (int, error) {
	w.clock.Advance(slowWrite)
	return w.ResponseRecorder.Write(body)
}

func (w *slowWriter) Flush() {
	w.clock.Advance(slowWrite)
	w.ResponseRecorder.Flush()
}

// durationRig is a test server on a held clock (the wall clock plus what the slow writer adds)
// under the request series, as cmd/dispatch mounts it (accesslog.Observed), with a file store, a
// document socket and a real listener for the websockets.
type durationRig struct {
	handler  http.Handler
	observed http.Handler
	registry *metrics.Registry
	clock    *clocktest.Fake
	url      string
}

func newDurationRig(t *testing.T) durationRig {
	t.Helper()
	clock := clocktest.Held()
	registry := metrics.New()
	handler, _, _ := newTestServer(t, testServerOptions{clock: clock, files: filestest.NewMemory(), documentSocket: true})
	methods := []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}
	observed := accesslog.Observed(accesslog.NewObserver(registry, methods), handler)
	server := httptest.NewServer(observed)
	t.Cleanup(server.Close)
	return durationRig{handler: handler, observed: observed, registry: registry, clock: clock, url: server.URL}
}

// series is the count and sum of route's series of the request histogram under code.
func (rig durationRig) series(t *testing.T, route, code string) (int64, float64) {
	return durationSample(t, string(rig.registry.Text(accesslog.RequestDurationMetric)), accesslog.RequestDurationMetric,
		`{method="GET",route="`+route+`",code="`+code+`"}`)
}

// durationSample reads one histogram's count and sum from the registry's text. An unobserved
// label set has no lines and reads as zero for both.
func durationSample(t *testing.T, text, name, labels string) (int64, float64) {
	t.Helper()
	var count int64
	var sum float64
	for line := range strings.SplitSeq(text, "\n") {
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			continue
		}
		var err error
		switch line[:cut] {
		case name + "_count" + labels:
			count, err = strconv.ParseInt(line[cut+1:], 10, 64)
		case name + "_sum" + labels:
			sum, err = strconv.ParseFloat(line[cut+1:], 64)
		}
		if err != nil {
			t.Fatalf("invalid histogram sample %q: %v", line, err)
		}
	}
	return count, sum
}

// timed serves GET target as login through the slow writer and answers the one observation it
// added under route and code, failing t unless it added exactly one.
func (rig durationRig) timed(t *testing.T, route, code, target, login string) float64 {
	t.Helper()
	count, sum := rig.series(t, route, code)
	response := &slowWriter{ResponseRecorder: httptest.NewRecorder(), clock: rig.clock}
	rig.observed.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, target, nil, login))
	after, total := rig.series(t, route, code)
	if after != count+1 {
		t.Fatalf("GET %s answered %d %.200s and added %d observations under %s %s, want 1", target, response.Code, response.Body.String(), after-count, route, code)
	}
	return total - sum
}

// requireTimedAtItsLastWrite fails unless GET target is observed at the end of its last write: at
// least slowWrite, which its write took.
func (rig durationRig) requireTimedAtItsLastWrite(t *testing.T, route, code, target, login string) {
	t.Helper()
	if took := rig.timed(t, route, code, target, login); took < slowWrite.Seconds() {
		t.Errorf("GET %s, a reply, was observed at %g s, before its write of %s ended", target, took, slowWrite)
	}
}

// requireTimedAtItsFirstByte fails unless GET target is observed at its first byte: before the
// write of it, which takes slowWrite, ended.
func (rig durationRig) requireTimedAtItsFirstByte(t *testing.T, route, code, target, login string) {
	t.Helper()
	if took := rig.timed(t, route, code, target, login); took >= slowWrite.Seconds() {
		t.Errorf("GET %s, a response that streams, was observed at %g s, past its first write of %s", target, took, slowWrite)
	}
}

// One pattern answers both kinds, and the response decides: a document version's JSON is a reply,
// timed to the end of its last write, and a file version's bytes stream, timed to their first
// byte, a file stored as application/json too, since every file version is an attachment. All
// three are observed under the one route label, GET /api/v1/artifacts/{id}/versions/{number}.
func TestAVersionRouteTimesItsJSONAtTheLastWriteAndItsFileAtTheFirstByte(t *testing.T) {
	t.Parallel()
	rig := newDurationRig(t)
	owner := "/api/v1/issues/" + fileIssue(t, rig.handler)
	const route = "/api/v1/artifacts/{id}/versions/{number}"
	document := uploadVersions(t, rig.handler, owner, "notes.md", "text/markdown", []byte("# Notes\n\nA document."))
	file := uploadVersions(t, rig.handler, owner, "picture.png", "image/png", []byte("\x89PNG not really"))
	jsonFile := uploadVersions(t, rig.handler, owner, "data.json", "application/json", []byte(`{"stored":"as a file"}`))
	rig.requireTimedAtItsLastWrite(t, route, "2xx", "/api/v1/artifacts/"+document.ID+"/versions/1", "alice")
	rig.requireTimedAtItsFirstByte(t, route, "2xx", "/api/v1/artifacts/"+file.ID+"/versions/1", "alice")
	rig.requireTimedAtItsFirstByte(t, route, "2xx", "/api/v1/artifacts/"+jsonFile.ID+"/versions/1", "alice")
}

// prioritiesRouteForms are the four forms of the priorities read as a client requests them, each
// with the api and form labels of the series that times it (accesslog.PrioritiesRequestDurationMetric).
var prioritiesRouteForms = []struct{ Target, API, Form string }{
	{Target: "/api/v1/priorities", API: "v1", Form: "full"},
	{Target: "/api/v1/priorities?summary=true", API: "v1", Form: "summary"},
	{Target: "/api/v2/priorities?limit=200&include=fault_issues", API: "v2", Form: "full"},
	{Target: "/api/v2/priorities?limit=0", API: "v2", Form: "summary"},
}

// TestThePrioritiesRoutesRecordEachForm holds that each priorities read adds one observation
// to only its own form, with the same duration as its route's request series.
func TestThePrioritiesRoutesRecordEachForm(t *testing.T) {
	t.Parallel()
	rig := newDurationRig(t)
	const metric = accesslog.PrioritiesRequestDurationMetric
	for i, request := range prioritiesRouteForms {
		t.Run(request.API+"/"+request.Form, func(t *testing.T) {
			before := string(rig.registry.Text(metric))
			route := "/api/" + request.API + "/priorities"
			took := rig.timed(t, route, "2xx", request.Target, "alice")
			after := string(rig.registry.Text(metric))
			for j, series := range prioritiesRouteForms {
				labels := `{api="` + series.API + `",form="` + series.Form + `",code="2xx"}`
				beforeCount, beforeSum := durationSample(t, before, metric, labels)
				afterCount, afterSum := durationSample(t, after, metric, labels)
				var wantCount int64
				var wantSum float64
				if i == j {
					wantCount, wantSum = 1, took
				}
				// Subtracting the accumulated route sum can round by a fraction of a nanosecond.
				if count, sum := afterCount-beforeCount, afterSum-beforeSum; count != wantCount || math.Abs(sum-wantSum) > 1e-9 {
					t.Errorf("%s: added %d observations with sum %g s, want %d with sum %g s", labels, count, sum, wantCount, wantSum)
				}
			}
		})
	}
	t.Run("another route", func(t *testing.T) {
		before := string(rig.registry.Text(metric))
		const route = "/api/v1/whoami"
		rig.timed(t, route, "2xx", route, "alice")
		if after := string(rig.registry.Text(metric)); after != before {
			t.Fatalf("GET %s changed the priorities series:\nbefore:\n%s\nafter:\n%s", route, before, after)
		}
	})
}

// streamingCase drives one route that can stream through both kinds of its answers.
type streamingCase func(t *testing.T, rig durationRig, route string)

// Every mounted route whose handler can answer with a non-JSON body or a hijack - each row of the
// table whose shape answers a type other than JSON, and the two websockets - is driven through a
// reply and a response that streams, each observed at its own boundary: the reply at the end of
// its last write, the stream at its first byte, an upgrade at its 101 while its socket is still
// open. The list is read from api.DeclaredRoutes and the table's shapes, so a route that comes to
// stream without a case here fails by name, as does a case for a route that no longer streams.
func TestEveryRouteThatCanStreamIsTimedByItsResponse(t *testing.T) {
	t.Parallel()
	table := map[string]bool{}
	streaming := map[string]bool{}
	for _, route := range (&server{}).routes() {
		name := route.Method + " " + route.Pattern
		table[name] = true
		if slices.ContainsFunc(route.shape().OpaqueContentTypes, func(contentType string) bool { return contentType != "application/json" }) {
			streaming[name] = true
		}
	}
	for _, mounted := range DeclaredRoutes() {
		if name := mounted.Method + " " + mounted.Pattern; !table[name] && strings.HasPrefix(mounted.Pattern, "/ws/") {
			streaming[name] = true
		}
	}
	versions := func(owner func(t *testing.T, rig durationRig) string, version func(owner string, artifact model.Artifact) string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			where := owner(t, rig)
			document := uploadVersions(t, rig.handler, where, "notes.md", "text/markdown", []byte("# Notes"))
			file := uploadVersions(t, rig.handler, where, "picture.png", "image/png", []byte("\x89PNG not really"))
			rig.requireTimedAtItsLastWrite(t, route, "2xx", version(where, document), "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", version(where, file), "alice")
		}
	}
	byID := func(prefix string) func(string, model.Artifact) string {
		return func(_ string, artifact model.Artifact) string { return prefix + artifact.ID + "/versions/1" }
	}
	bySlug := func(owner string, artifact model.Artifact) string {
		return owner + "/artifacts/" + artifact.Slug + "/versions/1"
	}
	issueOwner := func(t *testing.T, rig durationRig) string { return "/api/v1/issues/" + fileIssue(t, rig.handler) }
	going := func(prefix string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			seedGoingProject(t, rig.handler, "GOS")
			asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests", map[string]any{"words": "pelicans", "project": "GOS"}, "alice")
			if asked.Code != http.StatusCreated {
				t.Fatalf("ask: %d %s", asked.Code, asked.Body.String())
			}
			run := decodeBody[askedRun](t, asked)
			rig.requireTimedAtItsLastWrite(t, route, "4xx", prefix+"00000000-0000-4000-8000-000000000000/stream", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", prefix+run.ID+"/stream", "alice")
		}
	}
	upgrade := func(target func(t *testing.T, rig durationRig) string) streamingCase {
		return func(t *testing.T, rig durationRig, route string) {
			url := "ws" + strings.TrimPrefix(rig.url, "http") + target(t, rig)
			refusedBefore, _ := rig.series(t, route, "4xx")
			if conn, _, err := gws.DefaultDialer.Dial(url, nil); err == nil {
				_ = conn.Close()
				t.Fatalf("an upgrade of %s with no caller was accepted", route)
			}
			testwait.Until(t, "the refused upgrade of "+route+" to be observed as a reply", func() (int64, bool) {
				refused, _ := rig.series(t, route, "4xx")
				return refused, refused == refusedBefore+1
			})
			conn, _, err := gws.DefaultDialer.Dial(url, http.Header{"X-Dispatch-User": {"alice"}})
			if err != nil {
				t.Fatalf("upgrade %s as alice: %v", route, err)
			}
			defer func() { _ = conn.Close() }()
			testwait.Until(t, "the upgrade of "+route+" to be observed at its 101 while its socket is open", func() (int64, bool) {
				upgraded, _ := rig.series(t, route, "1xx")
				return upgraded, upgraded == 1
			})
		}
	}
	cases := map[string]streamingCase{
		"GET /api/v1/artifacts/{id}/versions/{number}":                versions(issueOwner, byID("/api/v1/artifacts/")),
		"GET /api/v2/artifacts/{id}/versions/{number}":                versions(issueOwner, byID("/api/v2/artifacts/")),
		"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": versions(issueOwner, bySlug),
		"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": versions(func(t *testing.T, rig durationRig) string {
			fileIssue(t, rig.handler)
			return "/api/v1/projects/FILES"
		}, bySlug),
		"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}": func(t *testing.T, rig durationRig, route string) {
			owner := "/api/v1/agents/" + agentSession
			file := uploadVersions(t, rig.handler, owner, "picture.png", "image/png", []byte("\x89PNG not really"))
			rig.requireTimedAtItsLastWrite(t, route, "4xx", owner+"/artifacts/"+file.Slug+"/versions/9", "alice")
			rig.requireTimedAtItsFirstByte(t, route, "2xx", bySlug(owner, file), "alice")
		},
		"GET /api/v1/going/requests/{id}/stream": going("/api/v1/going/requests/"),
		"GET /api/v2/going-requests/{id}/stream": going("/api/v2/going-requests/"),
		"GET /ws/live":                           upgrade(func(*testing.T, durationRig) string { return "/ws/live" }),
		"GET /ws/doc/{room}": upgrade(func(t *testing.T, rig durationRig) string {
			document := uploadVersions(t, rig.handler, "/api/v1/issues/"+fileIssue(t, rig.handler), "notes.md", "text/markdown", []byte("# Notes"))
			return "/ws/doc/" + document.ID + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
		}),
	}
	if listed, read := slices.Sorted(maps.Keys(cases)), slices.Sorted(maps.Keys(streaming)); !slices.Equal(listed, read) {
		t.Fatalf("the routes that can stream are %q, and this test drives %q: each needs its case here", read, listed)
	}
	for _, name := range slices.Sorted(maps.Keys(cases)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, route, _ := strings.Cut(name, " ")
			cases[name](t, newDurationRig(t), route)
		})
	}
}
