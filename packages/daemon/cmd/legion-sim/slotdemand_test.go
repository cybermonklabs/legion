package main

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/fit"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The 48-hour record has 43 slotless pod-hours, 21 in its first day. Those are definite
// runnable-work demand under live main, not unknown approval-binding exposure. The explicit
// historical simulated rule remains independent of the rule that reads the record.
func TestLegionSimCommandsKeepDemandWithoutBindingUncertainty(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "binding-window.json.gz")
	clock := func(day, hour int) time.Time { return time.Date(2001, time.March, day, hour, 0, 0, 0, time.UTC) }
	from, to := clock(5, 8), clock(7, 8)
	w := window.Window{
		Format: window.Format, Project: "ACME", From: from, To: to,
		Before: window.Duration(time.Hour), After: window.Duration(time.Hour),
		TickInterval: window.Duration(12 * time.Hour),
		Caps:         []window.CapAt{{At: clock(5, 0), Cap: 1}},
		Parts:        []window.Part{{From: from, To: to, Release: "fixture", Commit: strings.Repeat("0", 40), Rule: "main"}},
		Issues: map[string]*window.Issue{
			"ACME-1": {
				Key: "ACME-1", Project: "ACME",
				Status: []window.StatusAt{{At: clock(5, 6), Status: "todo"}},
				Labels: []window.LabelsAt{{At: clock(5, 6), Labels: []string{"legion"}}},
				Timeline: window.IssueTimeline{
					Entries:  []window.Entry{{At: clock(5, 7), Tree: "ACME-1", Generation: 1}},
					Segments: []window.WorkSegment{{Phase: "merging", Start: clock(5, 7), End: clock(7, 9), EndedBy: "move"}},
					Turns: []window.Turn{
						{Start: clock(5, 9), End: clock(5, 10)},
						{Start: clock(6, 9), End: clock(6, 11)},
					},
					Slots:  []window.SlotSpan{{Start: clock(5, 12), End: clock(5, 14)}},
					Pods:   []window.PodSpan{{Start: clock(5, 7), End: clock(7, 9), Released: true}},
					Leaves: []window.Leave{{At: clock(7, 9), Status: "done"}},
				},
			},
		},
	}
	sum, _, err := window.Write(path, w)
	if err != nil {
		t.Fatal(err)
	}

	for _, command := range []string{"score", "run"} {
		t.Run(command, func(t *testing.T) {
			args := []string{command, "--window", path}
			if command == "run" {
				args = append(args, "--admission", "legion-v22.14.1", "--merge", "recorded", "--priority", "rank", "--seed", "1")
			}
			encoded := runLegionSim(t, binary, append(args, "--json")...)
			var output map[string]json.RawMessage
			if err := json.Unmarshal([]byte(encoded), &output); err != nil {
				t.Fatal(err)
			}
			var diagnostic struct {
				Hours    float64 `json:"unknownBindingIssueHours"`
				Warning  string  `json:"warning"`
				FirstDay struct {
					Hours float64 `json:"unknownBindingIssueHours"`
				} `json:"firstDay"`
			}
			field := "recordedR3"
			if command == "score" {
				field = "r3"
			}
			if err := json.Unmarshal(output[field], &diagnostic); err != nil {
				t.Fatalf("%s has no R3 diagnostic: %v\n%s", command, err, encoded)
			}
			if command == "score" {
				var card sim.Scorecard
				if err := json.Unmarshal([]byte(encoded), &card); err != nil {
					t.Fatal(err)
				}
				if card.WaitingPodHours == nil || math.Abs(*card.WaitingPodHours-43) > 1e-9 ||
					card.FirstDay == nil || card.FirstDay.WaitingPodHours == nil ||
					math.Abs(*card.FirstDay.WaitingPodHours-21) > 1e-9 {
					t.Fatalf("recorded demand lost its whole-window/first-day integral: %+v", card)
				}
			}
			if command == "score" {
				var day struct {
					R3 struct {
						Hours float64 `json:"unknownBindingIssueHours"`
					} `json:"r3"`
				}
				if err := json.Unmarshal(output["firstDay"], &day); err != nil {
					t.Fatal(err)
				}
				diagnostic.FirstDay.Hours = day.R3.Hours
			}
			if diagnostic.Hours != 0 || diagnostic.FirstDay.Hours != 0 || diagnostic.Warning != "" {
				t.Errorf("%s attributes approval-binding uncertainty to a live-main record: %s", command, encoded)
			}
		})
	}

	models := filepath.Join(dir, "models.json")
	runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo, "--out", models, "--commit", "abc1234")
	loaded, err := fit.ReadModels(models)
	if err != nil {
		t.Fatal(err)
	}
	forecast, err := fit.Forecast(fit.Options{Window: fit.Window{Name: filepath.Base(path), SHA256: sum, W: w},
		Models: loaded, Seeds: []uint64{1}, Commit: "abc1234"})
	if err != nil {
		t.Fatal(err)
	}
	if !forecast.From.Equal(from) || !forecast.To.Equal(to) || forecast.RecordedR3.UnknownBindingIssueHours != 0 ||
		forecast.RecordedR3.FirstDay == nil || forecast.RecordedR3.FirstDay.UnknownBindingIssueHours != 0 ||
		forecast.RecordedR3.Warning != "" {
		t.Fatalf("forecast changed the time boundary or introduced binding uncertainty: %+v", forecast.RecordedR3)
	}
	for _, row := range forecast.Rows {
		if strings.Contains(row.Measure, "unknownBinding") || strings.HasPrefix(row.Measure, "r3.") {
			t.Errorf("forecast made exposure an R4 row: %+v", row)
		}
	}
}
