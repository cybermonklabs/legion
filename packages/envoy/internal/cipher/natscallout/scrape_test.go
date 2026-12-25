//go:build unix

package natscallout

import (
	"bytes"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateServedSeries = flag.Bool("update", false, "write testdata/served-series.txt from the callout's /metrics")

type stalledScrape struct {
	*writeGate
	name   string
	header http.Header
}

func (s *stalledScrape) Header() http.Header { return s.header }

func (s *stalledScrape) WriteHeader(int) {}

func (s *stalledScrape) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte(s.name+"{")) {
		s.hold()
	}
	return len(p), nil
}

func stallScrape(t *testing.T, server *testnats.Server, url string, registry *metrics.Registry) {
	t.Helper()
	requireRefusedAtOnce(t, server, url, "first", noCredentialReason)
	const decisionSeries = "broker_nats_callout_decisions_total"
	testwait.Until(t, "the first refusal recorded in the decision counter", func() (string, bool) {
		text := scrape(t, registry)
		return text, strings.Contains(text, decisionSeries+"{")
	})
	stalled := &stalledScrape{writeGate: newWriteGate(), name: decisionSeries, header: http.Header{}}
	stalled.releaseAtCleanup(t)
	go registry.Handler().ServeHTTP(stalled, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	stalled.awaitHeld(t, "the decision counter's series in the scrape")
}

//nolint:paralleltest // the hub must read each refusal and the live admission within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestAStalledScrapeHoldsNoneOfTheDeployedSlots(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	live := newSession(t, "ses_live", 15*time.Minute)
	registry := metrics.New()
	service := startService(t, url, keys, Deps{Introspect: introspector(live), Metrics: NewMetrics(registry)}, Decide)
	stallScrape(t, server, url, registry)

	for i := range concurrentDecisions + 6 {
		requireRefusedAtOnce(t, server, url, fmt.Sprintf("#%d", i+1), noCredentialReason)
	}
	requireLiveAdmittedAtOnce(t, url, live, "refusals recording behind the stopped scrape")
	requireHoldsNothing(t, service)
}

// Before any request, the registry a broker starts with (NewMetrics) answers
// cipher_callout_iat_offset_exceeded_total at 0, as one series with no labels, so a rule over its
// rate sees the first count as an increase.
func TestAFreshBrokerAnswersTheIatCounterAtZero(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	NewMetrics(registry)
	var series []string
	for line := range strings.Lines(scrape(t, registry)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "cipher_callout_iat_offset_exceeded_total") {
			series = append(series, line)
		}
	}
	require.Equal(t, []string{"cipher_callout_iat_offset_exceeded_total 0"}, series)
}

// The callout's /metrics answers exactly the series of testdata/served-series.txt, which the
// alert rules' series test reads: each # TYPE line, sorted. -update writes the file again.
func TestTheCalloutServesEverySeriesOfItsList(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	NewMetrics(registry)
	var served []string
	for line := range strings.Lines(scrape(t, registry)) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "# TYPE ") {
			served = append(served, line)
		}
	}
	slices.Sort(served)
	require.NotEmpty(t, served, "/metrics answered no # TYPE line")
	path := filepath.Join("testdata", "served-series.txt")
	if *updateServedSeries {
		require.NoError(t, os.WriteFile(path, []byte(strings.Join(served, "\n")+"\n"), 0o644))
		return
	}
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var listed []string
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" {
			listed = append(listed, line)
		}
	}
	require.Equal(t, listed, served, "/metrics differs from %s (go test -run '^TestTheCalloutServesEverySeriesOfItsList$' ./internal/cipher/natscallout -update writes it again)", path)
}
