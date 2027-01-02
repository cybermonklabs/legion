//go:build testhooks

package main

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
	"github.com/sjawhar/envoy/internal/testwait"
)

var pathValue = regexp.MustCompile(`\{[^}]*\}`)

// answerCodeOf sends an address a request as a program does, or with the mark of a test. It reads the
// body of a refusal alone, since a stream of an old handler has no end.
func answerCodeOf(t *testing.T, process *dispatchProcess, method, path string, marked bool) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, process.url(path), strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = asUser(dispatchTestLogin)
	request.Header.Set("Content-Type", "application/json")
	if marked {
		request.Header.Set(testcall.Header, testcall.Value)
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	if response.StatusCode < http.StatusBadRequest {
		return fmt.Sprint(response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return strings.TrimSpace(fmt.Sprint(response.StatusCode, " ", errorCodeOf(string(body))))
}

// TestAnEndedRouteAnswersAProgramAsADeletedOne sends each ended route's address, in production's program
// and in the one that the tests run, what a program sends and what a test does. The other addresses of
// its row still answer a program in both.
func TestAnEndedRouteAnswersAProgramAsADeletedOne(t *testing.T) {
	t.Parallel()
	production := startProductionServer(t, nil)
	hooks := startDispatchProcess(t, storetest.Open(t).Pool.Config().ConnString())
	hooks.waitHealthy(t)
	ends := []string{"410 API_V1_ENDED", "410 API_ROUTE_ENDED"}
	absent := append([]string{"404 NO_ROUTE"}, ends...)
	served, ended := map[string]bool{}, 0
	composed := app.Build(app.Modules(), core.Deps{}).Routes
	for _, route := range composed {
		served[route.Key()] = !route.Route.Route.HasEnded()
	}
	for _, composed := range composed {
		route := composed.Route.Route
		if !route.HasEnded() {
			continue
		}
		ended++
		path := pathValue.ReplaceAllString(route.Pattern, "11111111-1111-4111-8111-111111111111")
		want := ends[0]
		if route.Version == core.ApiV2 {
			want = ends[1]
		}
		methods := []string{route.Method, http.MethodOptions}
		if route.Method == http.MethodGet {
			methods = append(methods, http.MethodHead)
		}
		for _, method := range methods {
			inProduction, inTests := answerCodeOf(t, production, method, path, false), answerCodeOf(t, hooks, method, path, false)
			if inProduction != inTests {
				t.Errorf("%s %s answers a program %q in production and %q in the tests' program", method, path, inProduction, inTests)
			}
			if method == route.Method && inProduction != want {
				t.Errorf("%s %s answers a program %q in production, want %q", method, path, inProduction, want)
			}
			if method == http.MethodHead && inProduction != fmt.Sprint(http.StatusGone) {
				t.Errorf("%s %s answers a program %q in production, want 410", method, path, inProduction)
			}
		}
		if answer := answerCodeOf(t, production, route.Method, path, true); answer != want {
			t.Errorf("%s %s with the mark of a test answers %q in production, want %q", route.Method, path, answer, want)
		}
		if answer := answerCodeOf(t, hooks, route.Method, path, true); slices.Contains(absent, answer) {
			t.Errorf("%s %s answers a test %q in the tests' program, want the answer of its old handler", route.Method, path, answer)
		}
		version, address, _ := strings.Cut(strings.TrimPrefix(path, "/api/"), "/")
		_, pattern, _ := strings.Cut(strings.TrimPrefix(route.Pattern, "/api/"), "/")
		for _, other := range []string{"v1", "v2", "internal"} {
			if other == version || !served[route.Method+" /api/"+other+"/"+pattern] {
				continue
			}
			for name, process := range map[string]*dispatchProcess{"production": production, "the tests' program": hooks} {
				if answer := answerCodeOf(t, process, route.Method, "/api/"+other+"/"+address, false); slices.Contains(absent, answer) {
					t.Errorf("%s /api/%s/%s answers %q in %s, want the answer of its handler", route.Method, other, address, answer, name)
				}
			}
		}
	}
	if ended == 0 {
		t.Error("no route has ended, so this test sent nothing")
	}
}
