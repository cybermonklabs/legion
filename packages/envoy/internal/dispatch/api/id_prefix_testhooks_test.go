//go:build testhooks

package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"bytes"
	"encoding/json"
	"net/http/httptest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// A route's ID names the 404 that route answers for an id of its kind it does not hold - a route
// file's declaration states it, and a routeRow its IDs column - and the prefix layer answers a
// prefix that names none with that code, copied there by hand (resolvePathValue). This drives
// every resolving route of both versions with a whole uuid nothing carries - which the layer
// leaves as written (mentions.IsIDPrefix), so the answer is the handler's own - and holds what the
// handler writes to what the table claims, the {block_id} of the block routes with a document
// that exists and a block id nothing carries. A /api/v1 route is sent a probe of its own; a /api/v2
// route is sent the request of the route tour's step of it that sends that wildcard missing
// (tourStep.Missing), its first step where none does, which its decoder reads. A route whose code
// is wrong fails by its own name. The route that answers no 404 for an id it does not hold
// (NoNotFound) is held to that: its answer is anything but a 404.
func TestEveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T) {
	t.Parallel()
	// Every route the table mounts, the test hooks' one that takes a document id included.
	handler, database := newTestHandlerWithTestHooks(t)
	issue := createInteractionIssue(t, handler, "TEST", "Unknown ids", "# Spec\n\nA passage.")
	unknown := chosenID("e0000009", 7)
	fill := func(pattern, id, blockID string) string {
		path := strings.ReplaceAll(pattern, "/issues/{key}", "/issues/"+issue.Key)
		path = strings.ReplaceAll(path, "{id}", id)
		path = strings.ReplaceAll(path, "{block_id}", blockID)
		path = strings.ReplaceAll(path, "{session_id}", "s1")
		path = strings.ReplaceAll(path, "{number}", "1")
		return strings.ReplaceAll(path, "{attempt}", "1")
	}
	for _, route := range (&server{deps: Deps{TestHooks: TestHooks{Enabled: true}}}).routes() {
		name := route.Method + " " + route.Pattern
		// Each /api/v2 route is driven by the route tour, below.
		if route.Version != apiV1 || route.IDs == nil || !route.IDs.resolves() {
			continue
		}
		entry := *route.IDs
		t.Run(name, func(t *testing.T) {
			probe := unknownIDRouteProbes[name]
			// Each wildcard the row resolves, with every other value naming something that
			// exists: the {id} against a document that is there for the {block_id}'s probe.
			type idProbe struct {
				what, path string
				want       apicode.Code
				none       bool
			}
			probes := []idProbe{}
			if entry.Kind != "" {
				probes = append(probes, idProbe{"an id", fill(route.Pattern, unknown, "b1"), entry.NotFound, entry.NoNotFound})
			}
			if entry.Blocks {
				probes = append(probes, idProbe{"a block id", fill(route.Pattern, issue.PrimaryArtifactID, unknown), entry.BlockNotFound, false})
			}
			for _, each := range probes {
				if probe.at != nil {
					probe.body = probe.at(t, database.Pool)
				}
				answer := unknownIDRouteRequest(t, handler, route.Method, each.path, probe, routeProbeBody(route))
				if each.none {
					if answer.Code == http.StatusNotFound {
						t.Fatalf("%s answers 404 %s for %s nothing carries; its ID says it answers none: %s",
							name, decodeBody[refusedAnswer](t, answer).Code, each.what, answer.Body.String())
					}
					continue
				}
				if answer.Code != http.StatusNotFound {
					t.Fatalf("%s answers %d for %s nothing carries, not the 404 its ID names (%s): %s",
						name, answer.Code, each.what, each.want.V1Name(), answer.Body.String())
				}
				if code := decodeBody[refusedAnswer](t, answer).Code; code != each.want.V1Name() {
					t.Fatalf("%s answers 404 %q for %s nothing carries; its ID names %q, which is what a prefix nothing carries gets",
						name, code, each.what, each.want.V1Name())
				}
			}
		})
	}

	t.Run("/api/v2", func(t *testing.T) {
		tour := newRouteTour(t)
		steps := tourSteps()
		stepOf := func(name, param string) (tourStep, bool) {
			var first *tourStep
			for index, step := range steps {
				if step.route() != name {
					continue
				}
				if slices.ContainsFunc(step.Missing, func(missing tourMissing) bool { return missing.Param == param }) {
					return step, true
				}
				if first == nil {
					first = &steps[index]
				}
			}
			if first == nil {
				return tourStep{}, false
			}
			return *first, true
		}
		driven := 0
		for _, name := range slices.Sorted(maps.Keys(tour.routes)) {
			route := tour.routes[name]
			if route.IDs == nil || !route.IDs.resolves() {
				continue
			}
			driven++
			t.Run(name, func(t *testing.T) {
				type idProbe struct {
					param string
					want  apicode.Code
					none  bool
				}
				var probes []idProbe
				if route.IDs.Kind != "" {
					probes = append(probes, idProbe{"id", route.IDs.NotFound, route.IDs.NoNotFound})
				}
				if route.IDs.Blocks {
					probes = append(probes, idProbe{"block_id", route.IDs.BlockNotFound, false})
				}
				for _, probe := range probes {
					step, stepped := stepOf(name, probe.param)
					if !stepped {
						t.Fatalf("no step of the route tour calls %s, so its {%s} is sent missing nowhere", name, probe.param)
					}
					request := step.Setup(t, tour)
					request.Path = maps.Clone(request.Path)
					request.Path[probe.param] = unknown
					answer := tour.send(t, route, request, "")
					code, _ := refusalOf(t, answer)
					if probe.none {
						if answer.Code == http.StatusNotFound {
							t.Fatalf("%s answers 404 %s for a {%s} nothing carries; its IDs say it answers none: %s",
								name, code, probe.param, answer.Body.String())
						}
						continue
					}
					if answer.Code != http.StatusNotFound || code != probe.want.Name() {
						t.Fatalf("%s answers %d %s for a {%s} nothing carries, not the 404 %s its IDs name: %s",
							name, answer.Code, code, probe.param, probe.want.Name(), answer.Body.String())
					}
				}
			})
		}
		if driven == 0 {
			t.Fatal("no /api/v2 route the tour walks resolves an id, so none was driven")
		}
	})
}

// unknownIDRouteProbe is what one resolving route needs beyond its path to reach its read of
// the id: the body it refuses a request without, and whether the route is an agent's alone, so
// a person's cookie is turned away before the row is read. The body is written here rather than
// drawn from routeProbeBody because what this test needs is the opposite of that one's probe: a
// request complete in everything but the id it names. A body that holds a time is at's instead,
// built before each request from the database the handler serves from: a time computed when the
// package starts can be past by the time a long, loaded package run reaches this test, and a
// route that judges the time against the database's now() judges it on that clock, not the test
// process's.
type unknownIDRouteProbe struct {
	body   any
	at     func(t *testing.T, database queryer) any
	bearer bool
}

// unknownIDRouteProbes is each resolving route whose default probe - routeProbeBody as a cookie
// caller - is refused before the route reads the id, with what it takes to reach that read.
// Every other row is driven with that default, and no row is left out of the test.
var unknownIDRouteProbes = map[string]unknownIDRouteProbe{
	"PATCH /api/v1/asks/{id}": {body: map[string]any{"question": "Which way?"}},
	// The hand-on reads who it hands the ask to before it reads the ask (the pool refuses a
	// second connection under the transaction), so its probe names a person who has signed in.
	"PUT /api/v1/asks/{id}/asked-of": {body: map[string]any{"asked_of": "alice"}},
	// The agree mark refuses a body that names no answer before it reads the ask.
	"PUT /api/v1/asks/{id}/agreement": {body: map[string]any{"answer_event_id": 1, "agreed": true}},
	"POST /api/v1/asks/{id}/resolve":  {body: map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	// The route judges a snooze against the database's now() (putAskSnooze), so the snooze is set
	// past the run on that clock.
	"PUT /api/v1/me/asks/{id}/snooze": {at: func(t *testing.T, database queryer) any {
		return map[string]any{"snoozed_until": databaseNow(t, database).Add(pastTheRun).UTC().Format(time.RFC3339)}
	}},
	"PATCH /api/v1/comments/{id}":                            {body: map[string]any{"body": "A remark."}},
	"POST /api/v1/comments/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/comments/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"PATCH /api/v1/messages/{id}":                            {body: map[string]any{"body": "A corrected message."}},
	"POST /api/v1/messages/{id}/deliveries":                  {body: map[string]any{"actor": sessionActor(), "delivery": "btw"}},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {bearer: true},
	"POST /api/v1/messages/{id}/reply":                       {body: map[string]any{"actor": sessionActor(), "attempt": 1, "body": "A reply."}, bearer: true},
	"POST /api/v1/artifacts/{id}/rebuild":                    {body: map[string]any{}},
	"PATCH /api/v1/artifacts/{id}":                           {body: map[string]any{"name": "Launch notes"}},
	"POST /api/v1/artifacts/{id}/versions":                   {body: map[string]any{"summary": "A named version"}},
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     {body: map[string]any{"text_sha256": strings.Repeat("0", 64)}},
	"PUT /api/v1/me/documents/{id}/read":                     {body: map[string]any{"version": 1}},
}

// unknownIDRouteRequest sends one probe of a resolving route: a cookie caller, or the agent
// bearer the three routes a person may not call need (routes_table_test's "bearer" credential).
func unknownIDRouteRequest(t *testing.T, handler http.Handler, method, path string, probe unknownIDRouteProbe, fallback string) *httptest.ResponseRecorder {
	t.Helper()
	if !probe.bearer {
		if probe.body != nil {
			return dispatchRequest(t, handler, method, path, probe.body, "alice")
		}
		return dispatchRequest(t, handler, method, path, json.RawMessage(fallback), "alice")
	}
	encoded := []byte(fallback)
	if probe.body != nil {
		var err error
		if encoded, err = json.Marshal(probe.body); err != nil {
			t.Fatalf("encode the probe of %s %s: %v", method, path, err)
		}
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}
