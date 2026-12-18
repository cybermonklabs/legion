package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim"
)

// `legion-sim score --window <file>` reads the measures of the spec's R4 from a window's record
// with no simulation: it takes no rule and no seed, and prints each measure of the record's own
// scorecard.
func TestLegionSimScoreReadsTheMeasuresFromTheRecord(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	windowPath := filepath.Join("testdata", "window.json")

	text := runLegionSim(t, binary, "score", "--window", windowPath)
	for _, line := range []string{"source: record", "done: ", "inFlight.hours: ", "slotHours.inTurn: "} {
		if !strings.Contains(text, line) {
			t.Errorf("legion-sim score printed\n%s\nwant a line %q", text, line)
		}
	}

	var card sim.Scorecard
	if err := json.Unmarshal([]byte(runLegionSim(t, binary, "score", "--window", windowPath, "--json")), &card); err != nil {
		t.Fatalf("legion-sim score --json: %v", err)
	}
	if card.Source != "record" {
		t.Errorf("legion-sim score --json gives the source %q; want \"record\"", card.Source)
	}
	// Both issues of the window plan for two hours from 10:00 and neither reaches done, so the
	// record shows each of them in flight from 10:00 to the window's end at 20:00.
	measured := map[string]float64{}
	for _, each := range sim.MeasuresOf(card) {
		measured[each.Name] = each.Value
	}
	if measured["done"] != 0 || measured["inFlight.hours"] != 20 {
		t.Errorf("the record's scorecard gives done %g and inFlight.hours %g; want 0 and 20",
			measured["done"], measured["inFlight.hours"])
	}
}

// `legion-sim run --seeds 1-5` runs the window once a seed and prints each measure's mean, its
// 95% interval and its standard error over those seeds, beside what the run rested on. Its
// window's record closes each issue as its planning ends, since a run gives an issue's slot back
// and counts it done only at an exit its record shows (the change of e9c740e4); window.json,
// whose record shows no exit and which the record's scorecard above reads, would leave the
// first issue holding its slot to the window's end.
func TestLegionSimRunOverSeedsPrintsEachMeasuresMeanIntervalAndStandardError(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	args := []string{
		"run", "--window", filepath.Join("testdata", "closed-window.json"),
		"--admission", "main+cap=1", "--merge", "recorded", "--priority", "rank", "--seeds", "1-5",
	}

	text := runLegionSim(t, binary, args...)
	for _, line := range []string{"seeds: 1-5", "scenario: none", "slowdown: 1", "assumptions: 1,", "done: mean "} {
		if !strings.Contains(text, line) {
			t.Errorf("legion-sim run --seeds printed\n%s\nwant a line holding %q", text, line)
		}
	}

	var report sim.Report
	if err := json.Unmarshal([]byte(runLegionSim(t, binary, append(args, "--json")...)), &report); err != nil {
		t.Fatalf("legion-sim run --seeds --json: %v", err)
	}
	if !slices.Equal(report.Seeds, []uint64{1, 2, 3, 4, 5}) {
		t.Errorf("the run's JSON names the seeds %v; want 1 to 5", report.Seeds)
	}
	summaries := map[string]sim.Summary{}
	for _, summary := range report.Measures {
		summaries[summary.Measure] = summary
	}
	// The cap of one makes the second issue wait for the first's slot, so it works from 12:00
	// and the two issues are in flight for two hours each under every seed.
	for _, row := range []struct {
		measure string
		want    float64
	}{
		{"done", 2},
		{"inFlight.hours", 4},
	} {
		summary, ok := summaries[row.measure]
		if !ok {
			t.Fatalf("the run's JSON holds no measure %s", row.measure)
		}
		if summary.Mean != row.want || summary.Low != row.want || summary.High != row.want {
			t.Errorf("the measure %s is mean %g over %g to %g; want %g throughout",
				row.measure, summary.Mean, summary.Low, summary.High, row.want)
		}
		if summary.StandardError != 0 {
			t.Errorf("the measure %s takes one value over the seeds and its standard error is %g",
				row.measure, summary.StandardError)
		}
	}
}
