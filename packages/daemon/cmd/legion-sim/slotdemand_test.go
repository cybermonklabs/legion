package main

import (
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The record has no binding or owed-start state. Its 48-hour span contains three turn hours
// and two slot hours, disjoint, leaving 43 conservative issue-hours, 21 in the first day.
// The simulated rule is deliberately non-binding: the record's warning must still be visible.
func TestLegionSimCommandsExposeConservativeRecordedSlotDemand(t *testing.T) {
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
	if _, _, err := window.Write(path, w); err != nil {
		t.Fatal(err)
	}

	for _, command := range []string{"score", "run"} {
		t.Run(command, func(t *testing.T) {
			args := []string{command, "--window", path}
			if command == "run" {
				args = append(args, "--admission", "legion-v22.14.1", "--merge", "recorded", "--priority", "rank", "--seed", "1")
			}
			text := runLegionSim(t, binary, args...)
			for _, fact := range []string{"R3 record unknown-binding issue-hours: 43", "R3 record first-day unknown-binding issue-hours: 21", "Assumption 33:", "binding and owed-start", "conservatively"} {
				if !strings.Contains(text, fact) {
					t.Errorf("%s hides %q:\n%s", command, fact, text)
				}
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
			if math.Abs(diagnostic.Hours-43) > 1e-9 || math.Abs(diagnostic.FirstDay.Hours-21) > 1e-9 || !strings.Contains(diagnostic.Warning, "conservatively") {
				t.Errorf("%s gives no meaningful whole-window/first-day exposure: %s", command, encoded)
			}
		})
	}

	models := filepath.Join(dir, "models.json")
	runLegionSim(t, binary, "fit", "--window", windowOne, "--window", windowTwo, "--out", models, "--commit", "abc1234")
	text := runLegionSim(t, binary, "forecast", "--window", path, "--models", models, "--seeds", "1", "--commit", "abc1234")
	for _, fact := range []string{"## R3: conservative recorded slot demand", "affects 43 issue-hours", "affects 21 issue-hours in the first day", "Assumption 33:", "not an R4 measurement"} {
		if !strings.Contains(text, fact) {
			t.Errorf("forecast hides %q:\n%s", fact, text)
		}
	}
	if strings.Contains(text, "| r3.") || strings.Contains(text, "| unknownBindingIssueHours") {
		t.Errorf("forecast made exposure an R4 row:\n%s", text)
	}
}
