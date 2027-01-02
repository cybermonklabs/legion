package humaserve_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type thingByID struct {
	ID string `path:"id"`
}

func declared[I any](policy routing.Policy, method, path string) routing.OperationFacts {
	return routing.Declare(routing.NewSet("things", routing.Policy{}), routing.Operation[I, thingOutput]{
		Huma:   huma.Operation{Method: method, Path: path, Description: "A thing."},
		Policy: policy,
	}).Facts()
}

func servedBefore(facts routing.OperationFacts) routing.OperationFacts {
	facts.ServedBefore = true
	return facts
}

// TestARouteStatesItsOperation builds the route of an operation at each version: where it is served,
// what it states of itself, who reads its request, and, at /api/v1, the /api/v2 route that succeeds it.
func TestARouteStatesItsOperation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		why       string
		facts     routing.OperationFacts
		version   core.ApiVersion
		pattern   string
		successor string
		reader    routing.Reader
	}{
		{"a read at /api/v1", servedBefore(scratchops.ReadPaint.Facts()), core.ApiV1, "/api/v1/scratch/paints/{name}", "GET /scratch/paints/{name}", routing.ReadByDecoder},
		{"a read at /api/v2", servedBefore(scratchops.ReadPaint.Facts()), core.ApiV2, "/api/v2/scratch/paints/{name}", " ", routing.ReadByDecoder},
		{"a write at a new address", scratchops.CreateTint.Facts(), core.ApiV2, "/api/v2/projects/{key}/scratch-tints", " ", routing.ReadByHuma},
		{"a read with its own reader", scratchops.ReadDrying.Facts(), core.ApiV2, "/api/v2/projects/{key}/scratch-drying", " ", routing.ReadByModule},
		{"a test hook at /api/v1", scratchops.StripPaints.Facts(), core.ApiV1, "/api/v1/scratch/_test/strip", "POST /_test/scratch/strip", routing.ReadByModule},
		{"a test hook at /api/v2", scratchops.StripPaints.Facts(), core.ApiV2, "/api/v2/_test/scratch/strip", " ", routing.ReadByModule},
	} {
		route, served := humaserve.RouteAt(test.facts, test.version)
		if !served || route.Version != test.version || route.Method != test.facts.Ref.Method || route.Pattern != test.pattern {
			t.Errorf("the route of %s is %s %s of version %d, served %t, want %s %s of version %d", test.why,
				route.Method, route.Pattern, route.Version, served, test.facts.Ref.Method, test.pattern, test.version)
		}
		if successor := route.Successor.Method + " " + route.Successor.Pattern; successor != test.successor {
			t.Errorf("the successor of %s is %q, want %q", test.why, successor, test.successor)
		}
		if undecoded := route.Policy().Undecoded; undecoded != (test.reader == routing.ReadByModule) || route.HumaReads != (test.reader == routing.ReadByHuma) {
			t.Errorf("the route of %s is undecoded: %t, and read by Huma: %t, want the reader %d", test.why, undecoded, route.HumaReads, test.reader)
		}
		if shape := route.ShapeForAPI(); shape.Status != test.facts.Answers.Status || !reflect.DeepEqual(shape.Response, test.facts.Answers.Response) ||
			!reflect.DeepEqual(shape.Params, test.facts.Query) || route.Description != test.facts.Huma.Description {
			t.Errorf("the route of %s states %+v and describes it as %q, want what its operation states", test.why, shape, route.Description)
		}
	}
	if route, served := humaserve.RouteAt(declared[struct{}](routing.Policy{Versions: routing.OnlyV2}, http.MethodGet, "/things"), core.ApiV1); served {
		t.Errorf("an operation of /api/v2 alone has the /api/v1 route %s %s", route.Method, route.Pattern)
	}
	computation, _ := humaserve.RouteAt(declared[struct{}](routing.Policy{Kind: routing.KindComputation}, http.MethodPost, "/things/count"), core.ApiV2)
	write, _ := humaserve.RouteAt(declared[struct{}](routing.Policy{}, http.MethodPost, "/things"), core.ApiV2)
	if core.ReportsWriteRecipients(computation) || !core.ReportsWriteRecipients(write) {
		t.Errorf("a computation reports a write's recipients: %t, and a write: %t, want the write alone",
			core.ReportsWriteRecipients(computation), core.ReportsWriteRecipients(write))
	}
}

// TestAnInternalRouteKeepsItsOperationsAddress builds the route of an operation at its internal address:
// a route of /api/v2 that has no successor and keeps the operation's own address, and an operation that
// states none has none.
func TestAnInternalRouteKeepsItsOperationsAddress(t *testing.T) {
	t.Parallel()
	facts := scratchops.LabelPaint.Facts()
	route, served := humaserve.InternalRouteOf(facts)
	if !served || route.Version != core.ApiV2 || route.Method != http.MethodPut || route.Pattern != "/api/internal/scratch/labels/{key}" || route.Successor != (core.Successor{}) {
		t.Errorf("the internal route is %s %s of version %d, served %t, with the successor %+v, want PUT /api/internal/scratch/labels/{key} of version 2 with none",
			route.Method, route.Pattern, route.Version, served, route.Successor)
	}
	if own, want := route.RowAddress(), (core.RowAddress{Method: http.MethodPost, Pattern: "/projects/{key}/scratch-labels"}); own != want {
		t.Errorf("the internal route keeps the address %+v of its operation, want %+v", own, want)
	}
	if method, pattern := route.KeyedAddress(); method != http.MethodPost || pattern != "/api/v2/projects/{key}/scratch-labels" {
		t.Errorf("a keyed write at the internal address covers %s %s, want the public address", method, pattern)
	}
	if read := humaserve.Stamped(facts, route).Route(); !reflect.DeepEqual(read, route) {
		t.Errorf("the stamped operation gives the route\n%+v\nwant\n%+v", read, route)
	}
	for why, none := range map[string]routing.OperationFacts{
		"states no internal address": scratchops.CreatePaint.Facts(),
		"is served there alone": declared(routing.Policy{
			Versions: routing.OnlyInternal, Internal: routing.InternalAddress{Programs: []routing.Program{routing.Worker}},
		}, http.MethodGet, "/things"),
	} {
		if route, served := humaserve.InternalRouteOf(none); served {
			t.Errorf("an operation that %s has the internal route %s %s", why, route.Method, route.Pattern)
		}
	}
}

func TestTheHooksARouteReads(t *testing.T) {
	t.Parallel()
	inProject := routing.Policy{Scope: routing.ScopeProject}
	for _, test := range []struct {
		why    string
		policy routing.Policy
		method string
		hidden bool
		want   routing.HookNeeds
	}{
		{"a write to a project", inProject, http.MethodPost, false, routing.HookNeeds{Project: true}},
		{"a read under a project", inProject, http.MethodGet, false, routing.HookNeeds{}},
		{"a write to no project", routing.Policy{Scope: routing.ScopeNoWrite}, http.MethodPost, false, routing.HookNeeds{}},
		{"a read of a document that may be hidden", routing.Policy{}, http.MethodGet, true, routing.HookNeeds{DocumentOwner: true}},
		{"a path with an ID prefix", routing.Policy{IDs: &routing.IDRoute{Kind: "ask"}}, http.MethodGet, false, routing.HookNeeds{ID: true}},
		{"a path with a block's ID prefix", routing.Policy{IDs: &routing.IDRoute{Blocks: true}}, http.MethodGet, false, routing.HookNeeds{ID: true}},
		{"a path whose ID is no prefix", routing.Policy{IDs: &routing.IDRoute{Reason: "a thing has a whole ID"}}, http.MethodGet, false, routing.HookNeeds{}},
	} {
		route, _ := humaserve.RouteAt(declared[thingByID](test.policy, test.method, "/things/{id}"), core.ApiV2)
		if got := humaserve.NeedsOf(route, test.hidden); got != test.want {
			t.Errorf("%s needs the hooks %+v, want %+v", test.why, got, test.want)
		}
	}
}

// TestAStampedOperationKeepsWhatTheServerDecided stamps on an operation what the server's other
// routes decide for its route, and reads the same route back from it.
func TestAStampedOperationKeepsWhatTheServerDecided(t *testing.T) {
	t.Parallel()
	facts := declared[thingByID](routing.Policy{Scope: routing.ScopeNoWrite}, http.MethodPost, "/things/{id}/state")
	stamped, _ := humaserve.RouteAt(facts, core.ApiV2)
	stamped.Description += " An approve-only token may approve it."
	stamped.ApproveOnly, stamped.ApproveApprovalAsks, stamped.ApproveStates = true, true, []string{"approved"}
	stamped.Delegation, stamped.DelegationState = routing.DelegationResolve, "resolved"
	if read := humaserve.Stamped(facts, stamped).Route(); !reflect.DeepEqual(read, stamped) {
		t.Errorf("the stamped operation gives the route\n%+v\nwant\n%+v", read, stamped)
	}
	if facts.Huma.Description != "A thing." || facts.Policy.ApproveOnly {
		t.Errorf("stamping changed the operation it was given: %q, approve-only %t", facts.Huma.Description, facts.Policy.ApproveOnly)
	}
}

type namingWriter struct {
	*httptest.ResponseRecorder
	status int
	body   string
}

func (w *namingWriter) WriteJSON(status int, body any) {
	w.status, w.body = status, fmt.Sprintf("%s", body)
}

// TestATypedWriteIsHandedOverWhole writes the answers that Huma writes, a status and then its bytes,
// through the handler of a route. The layer that adds a write's recipients is given the JSON of a
// typed write whole; it is given nothing of an answer that names no recipients, whose status and
// bytes pass it. An answer that Huma could not encode is handed over with no bytes, which that layer
// refuses.
func TestATypedWriteIsHandedOverWhole(t *testing.T) {
	t.Parallel()
	inParts := func(contentType string, status int, parts ...string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			if contentType != "" {
				w.Header().Set("Content-Type", contentType)
			}
			w.WriteHeader(status)
			for _, part := range parts {
				_, _ = io.WriteString(w, part)
			}
		}
	}
	for _, test := range []struct {
		why    string
		facts  routing.OperationFacts
		answer http.HandlerFunc
		status int
		body   string
		handed bool
	}{
		{"a typed write", scratchops.CreatePaint.Facts(), inParts("application/json", http.StatusCreated, `{"name":`, `"red"}`), http.StatusCreated, `{"name":"red"}`, true},
		{"a typed write whose answer did not encode", scratchops.CreatePaint.Facts(), inParts("application/json", http.StatusCreated), http.StatusCreated, "", true},
		{"a typed write of bytes", scratchops.CreatePaint.Facts(), inParts("text/plain", http.StatusCreated, "red ", "paint"), http.StatusCreated, "red paint", false},
		{"a typed write that answers no body", scratchops.CreatePaint.Facts(), inParts("", http.StatusNoContent), http.StatusNoContent, "", false},
		{"a generated write", scratchops.CreateVarnish.Facts(), inParts("application/json", http.StatusCreated, `{"name":"red"}`), http.StatusCreated, `{"name":"red"}`, false},
		{"a typed read", scratchops.ReadPaint.Facts(), inParts("application/json", http.StatusOK, `{"name":"red"}`), http.StatusOK, `{"name":"red"}`, false},
	} {
		route, _ := humaserve.RouteAt(test.facts, core.ApiV2)
		w := &namingWriter{ResponseRecorder: httptest.NewRecorder()}
		humaserve.Handler(route, test.facts, test.answer)(w, httptest.NewRequest(route.Method, "/api/v2/things", nil))
		status, body, passed := w.Code, w.Body.String(), w.Body.Len()
		if test.handed {
			status, body = w.status, w.body
		}
		if status != test.status || body != test.body || test.handed != (w.status != 0) || test.handed && passed != 0 {
			t.Errorf("%s: the layer was handed %d %q, and %d %q passed it, want %d %q, handed over: %t", test.why,
				w.status, w.body, w.Code, w.Body, test.status, test.body, test.handed)
		}
	}
}
