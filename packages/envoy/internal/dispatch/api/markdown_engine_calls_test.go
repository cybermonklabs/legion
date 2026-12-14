package api

import (
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/metrics"
)

// scrapedEngineCalls is envoy_dispatch_markdown_engine_calls as registry serves it on /metrics.
func scrapedEngineCalls(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	for _, line := range strings.Split(string(registry.Text(markdownEngineCallsMetric)), "\n") {
		if value, ok := strings.CutPrefix(line, markdownEngineCallsMetric+" "); ok {
			calls, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the scraped sample %q is no count: %v", line, err)
			}
			return calls
		}
	}
	t.Fatalf("/metrics holds no sample of %s:\n%s", markdownEngineCallsMetric, registry.Text(markdownEngineCallsMetric))
	return 0
}

// TestTheEngineCallMetricRisesByTheCallsARequestMakes: a Markdown round trip through the API
// raises the scraped count by the calls the process's engine took for it, at least one, and a
// request whose path calls no engine (GET /api/v1/whoami) leaves it where it was.
func TestTheEngineCallMetricRisesByTheCallsARequestMakes(t *testing.T) {
	// Not parallel: the engine is the process's, so a parallel test's call would move both counts.
	registry := metrics.New()
	handler, _, _ := newTestServer(t, testServerOptions{metrics: registry})
	engine, err := mdengine.Shared()
	if err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	send := func(method, target string, body any) (scraped, taken int64) {
		t.Helper()
		before, calls := scrapedEngineCalls(t, registry), engine.Calls()
		if response := dispatchRequest(t, handler, method, target, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s %s: status=%d body=%s", method, target, response.Code, response.Body.String())
		}
		return scrapedEngineCalls(t, registry) - before, int64(engine.Calls() - calls)
	}
	scraped, taken := send(http.MethodPost, "/api/v1/markdown/round-trip",
		map[string]string{"markdown": "A **round trip** with `code` and [a link](https://example.test).\n"})
	if taken == 0 || scraped != taken {
		t.Errorf("the round trip raised the metric by %d and the engine took %d calls, want the same count, at least 1", scraped, taken)
	}
	if scraped, taken := send(http.MethodGet, "/api/v1/whoami", nil); scraped != 0 || taken != 0 {
		t.Errorf("whoami raised the metric by %d and the engine took %d calls, want none", scraped, taken)
	}
}

func TestRoundTripsShareTheEngineWorkWithinEachRequest(t *testing.T) {
	// Not parallel: the engine's call count belongs to the process.
	handler := newTestHandler(t)
	engine, err := mdengine.Shared()
	if err != nil {
		t.Fatal(err)
	}
	for _, surface := range []string{"inline", "file"} {
		for _, newDocument := range []bool{false, true} {
			t.Run(surface+"/"+strconv.FormatBool(newDocument), func(t *testing.T) {
				// Distinct text keeps another row's read from paying for this request.
				markdown := "# Rendering " + surface + strconv.FormatBool(newDocument) + "\n\nRead **the guide** beside dispatch://CAP-1.\n"
				target := "/api/v1/markdown/round-trip"
				body := map[string]any{"markdown": markdown, "new_document": newDocument}
				if surface == "file" {
					target = "/api/v1/markdown/file-round-trip"
					body = map[string]any{"file": base64.StdEncoding.EncodeToString([]byte(markdown)), "new_document": newDocument}
				}
				before := engine.Calls()
				response := dispatchRequest(t, handler, http.MethodPost, target, body, "alice")
				calls := engine.Calls() - before
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				if got := decodeBody[markdownRoundTripResponse](t, response).Markdown; got != markdown {
					t.Fatalf("round trip = %q, want %q", got, markdown)
				}
				want := uint64(3)
				if newDocument {
					want = 2
				}
				if calls != want {
					t.Errorf("engine calls=%d, want %d", calls, want)
				}
				t.Logf("engine calls=%d", calls)
			})
		}
	}
}
