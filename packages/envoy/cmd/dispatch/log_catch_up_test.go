package main

import (
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var logCatchUps atomic.Int64

const devSignInHost = "127.0.0.1"

func (p *dispatchProcess) awaitLinesQueuedSoFar(t *testing.T) {
	t.Helper()
	p.awaitLinesQueuedSoFarAt(t, devSignInHost)
}

func (p *dispatchProcess) awaitLinesQueuedSoFarAt(t *testing.T, host string) {
	t.Helper()
	page := "/issues/CATCHUP-" + strconv.FormatInt(logCatchUps.Add(1), 10)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, p.url("/api/csp-reports"),
		strings.NewReader(`{"csp-report":{"document-uri":"http://dispatch.test`+page+`","effective-directive":"img-src"}}`))
	if err != nil {
		t.Fatalf("build the CSP report: %v", err)
	}
	request.Header.Set("Content-Type", "application/csp-report")
	request.Host = host
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("POST /api/csp-reports: %v", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("POST /api/csp-reports answered %s %s, want 204", response.Status, body)
	}
	p.awaitLoggedLine(t, logLine("dispatch: CSP report", "page", page))
}

func requireNoDiagnosticDrops(t *testing.T, p *dispatchProcess) {
	t.Helper()
	series := diagnosticLinesMetric + `{outcome="` + accesslog.LineDropped + `"}`
	scraped := scrapeMetrics(t, p)
	if !strings.Contains(scraped, "\n"+series+" ") {
		t.Fatalf("GET /metrics has no %s sample:\n%s", series, metricLines(scraped, diagnosticLinesMetric))
	}
	if dropped := metricSample(t, scraped, series); dropped != 0 {
		t.Fatalf("the diagnostic queue dropped %v writes, so the log may lack a line written before the last one awaited", dropped)
	}
}
