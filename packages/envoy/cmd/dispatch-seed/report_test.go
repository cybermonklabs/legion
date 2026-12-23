package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// TestReportDistributionsReadsEveryFigureOfAnEmptyDatabase holds reportDistributions, under each
// profile, to printing a line with a value after its label for every figure distributionReadings
// lists, on a migrated database that holds no row: there every aggregate meets no row and every
// reading that groups answers no row, which a small --scale meets figure by figure.
//
// Negative control: with max(children) concatenated into the children-per-parent figure without
// orNone, each profile's report fails on `children per parent: can't scan into dest[0]: cannot
// scan NULL into *string`; with a reading that answers no row printed as its label alone, the
// readings that group, issues per project the first, have no line with a value.
func TestReportDistributionsReadsEveryFigureOfAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	// The readings only select, so every profile reads the one database; its cleanup is the
	// parent's, which runs once the parallel subtests end.
	database := storetest.Open(t)
	form, err := versions.ReadForm(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the version form of the database: %v", err)
	}
	for _, profile := range []struct {
		name  string
		sizes sizes
	}{
		{"default", newSizes(minScale)},
		{expertPressProfile, newExpertPressSizes(minScale)},
	} {
		t.Run(profile.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			r := seedRun{database: database, sizes: profile.sizes, out: &out, form: form}
			if err := r.reportDistributions(t.Context()); err != nil {
				t.Fatalf("reportDistributions on an empty database: %v", err)
			}
			lines := strings.Split(out.String(), "\n")
			var missing []string
			for _, figure := range r.distributionReadings() {
				if !slices.ContainsFunc(lines, func(line string) bool {
					value, found := strings.CutPrefix(line, "  "+figure.label+" ")
					return found && strings.TrimSpace(value) != ""
				}) {
					missing = append(missing, figure.label)
				}
			}
			if len(missing) > 0 {
				t.Errorf("no line reads a value for %q:\n%s", missing, out.String())
			}
		})
	}
}
