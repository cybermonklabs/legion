package api

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestEveryRouteResolvesItsViewer (plan D3, R3): every route of the table runs under the viewer of
// the request's own caller, which one layer of the chain register builds for every row, withViewer,
// resolves once. The server is mounted on a recording mux, which keeps every pattern register
// mounts, and each row of the table among them is served one request, GET and writes alike, as a
// signed-in person, naming keys nobody holds and carrying an empty body. withViewer runs before
// the id prefixes are resolved and before any handler's own refusal, and its resolution is one
// statement, access.VisibleProjectsSQL, on the system store it resolves on (access.Resolve), which
// no other code of a request sends: the server's system store is traced, and the statements of
// that resolution each request sends must be exactly one; the test lists each route where they
// were not. The two websockets mounted beside the table resolve their viewer at the upgrade (plan
// D11) and are no row of it.
func TestEveryRouteResolvesItsViewer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, rlsOwner)
	recorder := &storetest.StatementRecorder{}
	s := newRLSServer(t, database, rlsServerConfig{system: storetest.TracedStore(t, database, recorder)})
	rows := map[string]bool{}
	for _, route := range s.served.routes() {
		rows[route.Method+" "+route.Pattern] = true
	}
	served := 0
	var missed []string
	for _, pattern := range s.mux.mounted() {
		if !rows[pattern] {
			continue
		}
		method, path, _ := strings.Cut(pattern, " ")
		request := withPerson(httptest.NewRequest(method, routeProbePath(path), nil), rlsOwner)
		before := len(recorder.Statements())
		s.serve(t, request)
		if resolved := viewerResolutions(recorder.Statements()[before:]); resolved != 1 {
			missed = append(missed, fmt.Sprintf("%s (%d)", pattern, resolved))
		}
		served++
	}
	if served != len(rows) {
		t.Errorf("served %d rows of the %d the table holds: the recording mux holds a mount of each", served, len(rows))
	}
	if len(missed) > 0 {
		t.Errorf("%d of %d routes did not resolve their viewer exactly once for one request (resolutions in brackets):\n  %s",
			len(missed), served, strings.Join(missed, "\n  "))
	}
}

// viewerResolutions counts the viewer resolutions among statements: each is one statement of
// access.VisibleProjectsSQL (access.Resolve).
func viewerResolutions(statements []string) int {
	count := 0
	for _, statement := range statements {
		if statement == access.VisibleProjectsSQL() {
			count++
		}
	}
	return count
}
