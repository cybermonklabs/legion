package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestRunSeedsATinyScaleUnderEachProfile(t *testing.T) {
	t.Parallel()
	for _, profile := range []struct {
		name string
		args []string
	}{
		{"default", nil},
		{expertPressProfile, []string{"--profile", expertPressProfile}},
	} {
		t.Run(profile.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			args := append([]string{"--database-url", databaseURLOf(t, database),
				"--scale", fmt.Sprint(minScale), "--no-migrate"}, profile.args...)
			var stdout, stderr bytes.Buffer
			if code := run(t.Context(), args, &stdout, &stderr); code != 0 {
				t.Fatalf("dispatch-seed at --scale %v, profile %s, exited %d: %s\n%s",
					minScale, profile.name, code, stderr.String(), stdout.String())
			}
		})
	}
}

func TestReportDistributionsReadsEveryFigureOfAnEmptyDatabase(t *testing.T) {
	t.Parallel()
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
