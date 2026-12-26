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
