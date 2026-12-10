package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/metrics/metricstest"
)

// dispatchNewSeriesNames are the series of docs/architecture.md's "Delivery and traffic series"
// that Dispatch's server serves: the acknowledgements its intakes send their durables and the
// give-ups among them.
var dispatchNewSeriesNames = []string{
	"envoy_service_durable_acknowledgements_total",
	"envoy_dispatch_intake_give_ups_total",
}

// Every new series of Dispatch's server takes each of its labels from a list in code that holds
// other, or keeps it whole where its row says so, and is served once (metricstest.CheckLabels), in
// the registry the server builds and serves on /metrics (dispatchMetrics).
func TestEveryNewDispatchSeriesTakesItsLabelsFromAListOrKeepsThemWhole(t *testing.T) {
	t.Parallel()
	met, _ := dispatchMetrics()
	rows := make([]metricstest.Row, 0, len(dispatchNewSeriesNames))
	for _, name := range dispatchNewSeriesNames {
		rows = append(rows, metricstest.Row{Name: name})
	}
	if err := metricstest.CheckLabels(met, rows...); err != nil {
		t.Fatalf("Dispatch's new series break the label inventory:\n%v", err)
	}
}
