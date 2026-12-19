package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryRouteResolvesItsViewer: every row of the table runs under the viewer of the request's
// own caller, which one layer of the chain routeHandler builds for every row, viewRequest, resolves
// once and attaches to the request store. Two walks serve each row once as a signed-in person, at
// its probe path (readOnlyProbePath), naming keys nobody holds.
//
// The first walk serves the mounted server, each row's own handler included, and counts the
// statements of access.VisibleProjectsSQL each request sends (isViewerResolve): the resolution is
// that one statement (access.Resolve, on the system store) and no other code of a request sends it,
// so every row must send it exactly once. The server's pools are traced (testServerOptions.tracer),
// and the walk lists each row that did not. A probe the mux routes to another row's mount serves
// that row, not its own, and fails the walk; so does a walk that served fewer rows than the server
// mounts, or none.
//
// The second walk builds each row's chain again (routeHandler) around a stand-in for its handler,
// as read_only_token_test.go walks the table, and holds each stand-in the chain reaches to the
// viewer the request store runs its statements under (store.ViewerFrom): the caller's. A layer may
// answer a row before its handler, such as a decoder refusing the probe's query, and that row is
// counted and holds nothing; a walk in which no handler ran fails.
func TestEveryRouteResolvesItsViewer(t *testing.T) {
	t.Parallel()
	const caller = "alice"
	recorder := &storetest.StatementRecorder{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: recorder})
	mux, ok := handler.(*http.ServeMux)
	if !ok {
		t.Fatalf("the test server's handler is a %T, want the *http.ServeMux register mounted the table on", handler)
	}
	routes := served.routes()
	mounted := len(served.routeIndex) + len(served.routeIndexV2)

	walked, before := 0, len(recorder.Statements())
	var unreached, missed []string
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), nil, caller)
		if _, pattern := mux.Handler(request); pattern != name {
			unreached = append(unreached, fmt.Sprintf("%s (its probe %s reaches %q)", name, request.URL.Path, pattern))
			continue
		}
		serveAnswer(t, handler, request)
		statements := recorder.Statements()
		resolved := 0
		for _, statement := range statements[before:] {
			if isViewerResolve(statement) {
				resolved++
			}
		}
		before = len(statements)
		if resolved != 1 {
			missed = append(missed, fmt.Sprintf("%s (%d)", name, resolved))
		}
		walked++
	}
	if len(unreached) > 0 {
		t.Errorf("%d rows' probes reach no mount of their own pattern, so the walk served them nothing:\n  %s",
			len(unreached), strings.Join(unreached, "\n  "))
	}
	if walked == 0 || walked != mounted {
		t.Errorf("served %d rows of the %d the server mounts (its route indexes): the walk serves every row once", walked, mounted)
	}
	if len(missed) > 0 {
		t.Errorf("%d of %d rows did not resolve their caller's viewer exactly once for one request (resolutions in brackets):\n  %s",
			len(missed), walked, strings.Join(missed, "\n  "))
	}

	person := model.CanonicalLogin(caller)
	ran, answered := 0, 0
	for index, route := range routes {
		name := route.Method + " " + route.Pattern
		stand := &handlerViewer{}
		route.Handler = stand.serve
		chain := http.NewServeMux()
		chain.HandleFunc(name, served.routeHandler(route))
		var body any
		if route.Method != http.MethodGet {
			body = json.RawMessage(routeProbeBody(route))
		}
		request := newDispatchRequest(t, route.Method, readOnlyProbePath(route.Pattern), body, caller)
		// A key of the row's own, so a keyed write reaches its handler rather than the replay of
		// another row's answer under one key.
		request.Header.Set(contracts.IdempotencyKeyHeader, "route-viewer-"+strconv.Itoa(index))
		response := serveAnswer(t, chain, request)
		kept, isModel := stand.viewer.(model.Viewer)
		switch {
		case stand.runs == 0:
			answered++
		case !stand.carried:
			t.Errorf("%s ran its handler under no viewer (answered %d), so the request store refuses every statement it sends (store.ErrNoViewer)",
				name, response.Code)
		case !isModel || kept.Person != person:
			t.Errorf("%s ran its handler under the viewer %#v, want its caller %q's model.Viewer", name, stand.viewer, person)
		default:
			ran++
		}
	}
	if ran == 0 {
		t.Errorf("no row of the %d ran its handler, so the walk held no handler to its caller's viewer", len(routes))
	}
	t.Logf("walked %d rows; %d ran their handler under %s's viewer, and a layer answered %d before it",
		walked, ran, person, answered)
}

// handlerViewer is a stand-in for a row's handler that keeps, from its last run, the viewer its
// request carries for the request store (store.ViewerFrom), and how many times it ran. The chain
// runs it on the goroutine serveAnswer serves on, before that goroutine sends the answer the walk
// receives, so the walk reads what it kept after it kept it.
type handlerViewer struct {
	runs    int
	viewer  store.Viewer
	carried bool
}

func (h *handlerViewer) serve(w http.ResponseWriter, r *http.Request) {
	h.runs++
	h.viewer, h.carried = store.ViewerFrom(r.Context())
	w.WriteHeader(http.StatusNoContent)
}
