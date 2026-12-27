package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/natscred"
)

// Dispatch serves each series that an alert rule of packages/envoy/alerts reads from it, from its
// start, where it presents a service token to its hub.
func TestDispatchServesTheSeriesItsAlertsRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	_, natsURL := multiprocessNATS(t)
	dispatchSlots.reserve(t, 1)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		NATSURL: natsURL, SkipProvision: true, SigningKey: multiprocessSigningKey,
		Env: map[string]string{natscred.ServiceTokenFileEnvVar: writeFile(t, "nats-token", "example-service-token")},
	})
	process.waitHealthy(t)
	list := filepath.Join("testdata", "alert-series.txt")
	raw, err := os.ReadFile(list)
	if err != nil {
		t.Fatalf("read the series the alerts read: %v", err)
	}
	scraped := scrapeMetrics(t, process)
	for line := range strings.Lines(string(raw)) {
		if line = strings.TrimSpace(line); line != "" && !strings.Contains(scraped, "\n"+line+"\n") {
			t.Errorf("%s lists %q, which Dispatch's /metrics does not serve", list, line)
		}
	}
}
