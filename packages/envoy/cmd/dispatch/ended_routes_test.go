//go:build testhooks

package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
	"github.com/sjawhar/envoy/internal/testwait"
)

const pageUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/141.0.0.0 Safari/537.36"

var (
	byATest    = http.Header{testcall.Header: {testcall.Value}}
	byNoName   = http.Header{}
	byPrograms = map[string]http.Header{
		"a program without a name": byNoName,
		"the page's fetch":         {"User-Agent": {pageUserAgent}, "Accept": {"*/*"}, "Sec-Fetch-Dest": {"empty"}, "Sec-Fetch-Mode": {"cors"}, "Sec-Fetch-Site": {"same-origin"}},
		"a picture of the page":    {"User-Agent": {pageUserAgent}, "Accept": {"image/avif,image/webp,*/*;q=0.8"}, "Sec-Fetch-Dest": {"image"}, "Sec-Fetch-Mode": {"no-cors"}, "Sec-Fetch-Site": {"same-origin"}},
		"a download of the page":   {"User-Agent": {pageUserAgent}, "Accept": {"text/html,*/*;q=0.8"}, "Sec-Fetch-Dest": {"document"}, "Sec-Fetch-Mode": {"navigate"}, "Sec-Fetch-Site": {"same-origin"}},
		"the dispatch command":     {"User-Agent": {"dispatch/15.0.0 (@sjawhar/pi-envoy)"}},
		"a plugin":                 {"User-Agent": {"claude-envoy/15.0.0"}},
		"the daemon":               {"User-Agent": {"legion-daemon/(devel)"}},
		"the broker":               {"User-Agent": {"envoy-broker"}},
	}
	pathValue = regexp.MustCompile(`\{[^}]*\}`)
)

func endedAnswerOf(t *testing.T, process *dispatchProcess, method, path string, from http.Header) string {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, process.url(path), strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	request.Header = from.Clone()
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	request.Header.Set("Content-Type", "application/json")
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

// TestAnEndedRouteAnswersAProgramAsADeletedOne sends the address of each ended route, in production's
// program and in the one that the tests run, what each program sends and what a test does. The other
// addresses of its row still answer a program in both.
func TestAnEndedRouteAnswersAProgramAsADeletedOne(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	production := startProductionServer(t, nil)
	hooks := startDispatchProcess(t, storetest.Open(t).Pool.Config().ConnString())
	hooks.waitHealthy(t)
	gone := map[core.ApiVersion]string{core.ApiV1: "410 API_V1_ENDED", core.ApiV2: "410 API_ROUTE_ENDED"}
	unserved := []string{"404 NO_ROUTE", gone[core.ApiV1], gone[core.ApiV2]}
	filled := func(route core.ApiRoute) string {
		return pathValue.ReplaceAllString(route.Pattern, "11111111-1111-4111-8111-111111111111")
	}
	served, ended := map[core.RowAddress][]core.ApiRoute{}, []core.ApiRoute{}
	for _, composed := range app.Build(app.Modules(), core.Deps{}).Routes {
		if route := composed.Route.Route; route.HasEnded() {
			ended = append(ended, route)
		} else {
			served[route.RowAddress()] = append(served[route.RowAddress()], route)
		}
	}
	others, inBundles := 0, 0
	for _, route := range ended {
		path, want := filled(route), gone[route.Version]
		for program, from := range byPrograms {
			for name, process := range map[string]*dispatchProcess{"production": production, "the tests' program": hooks} {
				if answer := endedAnswerOf(t, process, route.Method, path, from); answer != want {
					t.Errorf("%s %s answers %s %q in %s, want %q", route.Method, path, program, answer, name, want)
				}
			}
		}
		if slices.Contains(graph.ReferenceReadRoutes, route.Method+" "+route.Pattern) {
			inBundles++
			for version, code := range gone {
				bundle := fmt.Sprintf("/api/v%d/reference-reads?%s", version, url.Values{"read": {path}}.Encode())
				for name, process := range map[string]*dispatchProcess{"production": production, "the tests' program": hooks} {
					if answer := endedAnswerOf(t, process, http.MethodGet, bundle, byPrograms["the page's fetch"]); answer != code {
						t.Errorf("GET %s answers the page %q in %s, want %q", bundle, answer, name, code)
					}
				}
			}
		}
		for _, method := range []string{http.MethodHead, http.MethodOptions} {
			inProduction, inTests := endedAnswerOf(t, production, method, path, byNoName), endedAnswerOf(t, hooks, method, path, byNoName)
			if inProduction != inTests {
				t.Errorf("%s %s answers a program %q in production and %q in the tests' program", method, path, inProduction, inTests)
			}
			if method == http.MethodHead && route.Method == http.MethodGet && inProduction != fmt.Sprint(http.StatusGone) {
				t.Errorf("%s %s answers a program %q in production, want 410", method, path, inProduction)
			}
		}
		if answer := endedAnswerOf(t, production, route.Method, path, byATest); answer != want {
			t.Errorf("%s %s answers a test %q in production, want %q", route.Method, path, answer, want)
		}
		if answer := endedAnswerOf(t, hooks, route.Method, path, byATest); slices.Contains(unserved, answer) {
			t.Errorf("%s %s answers a test %q in the tests' program, want the answer of its handler", route.Method, path, answer)
		}
		for _, other := range served[route.RowAddress()] {
			others++
			for name, process := range map[string]*dispatchProcess{"production": production, "the tests' program": hooks} {
				if answer := endedAnswerOf(t, process, other.Method, filled(other), byNoName); slices.Contains(unserved, answer) {
					t.Errorf("%s %s answers a program %q in %s, want the answer of its handler: %s %s alone has ended", other.Method, filled(other), answer, name, route.Method, path)
				}
			}
		}
	}
	if len(ended) == 0 || others == 0 || inBundles == 0 {
		t.Errorf("%d routes have ended, their rows have %d other addresses, and %d are single reads of GET /api/v2/reference-reads, so this test shows too little", len(ended), others, inBundles)
	}
}
