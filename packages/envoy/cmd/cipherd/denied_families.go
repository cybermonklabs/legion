package main

import (
	"context"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsgrant"
)

var deniedFamiliesInputs = func() ([]natsgrant.ProtectedFamily, []natsgrant.Builder) {
	return natsgrant.ProtectedFamilies(), natsgrant.Builders()
}

// recordDeniedFamilies logs the protected subject families this binary's grants refuse, at once and at
// every interval until ctx ends. A reader finds the list in the pod's log, since no answer of the
// broker names it: GET /healthz reaches callers on the internet through the edge. The repeat is what
// puts a record in the file that a log rotation starts.
func recordDeniedFamilies(ctx context.Context, clk clock.Clock, log *slog.Logger) {
	denied := natsgrant.DeniedFamilies(deniedFamiliesInputs())
	ticker := clock.NewTicker(clk, natsgrant.DeniedFamiliesRecordInterval, true)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			ticker.Took()
			writeDeniedFamilies(log, denied)
			ticker.Next()
		}
	}
}

func writeDeniedFamilies(log *slog.Logger, denied []string) {
	sorted := append([]string{}, denied...)
	slices.Sort(sorted)
	log.Info(natsgrant.DeniedFamiliesRecordMessage, natsgrant.DeniedFamiliesRecordKey, sorted)
}
