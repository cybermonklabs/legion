//go:build unix

package natscallout

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

// At the deployed slot count, a stalled scrape must not prevent requests from finishing.
// More than concurrentDecisions refusals would fill every slot if each kept its slot while
// recording its decision.
//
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
