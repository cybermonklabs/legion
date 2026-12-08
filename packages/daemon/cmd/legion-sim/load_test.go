package main

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/fit"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This drives the real run --models command, not a stand-in for its option
// wiring. All production symbols used by the regression predate modeled load
// admission. One fitted hour runs from 09:00 to 10:00. At 100 fitted tokens
// per issue-minute, the limit of 100 holds the second arrival at 09:30 until
// 10:01, when the first empty whole minute becomes readable. At rate 50 the
// second issue starts at 09:30. A zero-rate model must not replay held-out
// kills or token counts. No periodic tick supplies these release passes.
func TestLegionSimRunUsesFittedLoadInsteadOfHeldOutTokensAndKills(t *testing.T) {
	t.Parallel()
	binary := buildLegionSim(t)
	dir := t.TempDir()
	windowPath, modelsPath := filepath.Join(dir, "held.json.gz"), filepath.Join(dir, "models.json")
	at := func(clock string) time.Time {
		t.Helper()
		moment, err := time.Parse(time.RFC3339, "2001-03-07T"+clock+":00Z")
		if err != nil {
			t.Fatal(err)
		}
		return moment
	}
	issue := func(key, arrival, done string) *window.Issue {
		return &window.Issue{Key: key, Project: "ACME",
			Status: []window.StatusAt{{At: at(arrival), Status: "todo"}},
			Labels: []window.LabelsAt{{At: at(arrival), Labels: []string{"legion"}}},
			Timeline: window.IssueTimeline{
				Segments: []window.WorkSegment{{Phase: string(phase.Planning), Start: at(arrival), End: at(done), EndedBy: "move"}},
				Leaves:   []window.Leave{{At: at(done), Status: "done"}},
			},
		}
	}
	w := window.Window{Format: window.Format, Project: "ACME", From: at("08:00"), To: at("14:00"),
		Caps:   []window.CapAt{{At: at("08:00"), Cap: 2}},
		Issues: map[string]*window.Issue{"ACME-1": issue("ACME-1", "09:00", "10:00"), "ACME-2": issue("ACME-2", "09:30", "10:30")},
		Signals: window.SignalSeries{Recorded: map[string][]window.Span{
			signals.Provider: {{From: at("08:00"), To: at("14:00")}},
			signals.Kills:    {{From: at("08:00"), To: at("14:00")}},
		}},
	}
	limit := int64(100)
	for minute := w.From; minute.Before(w.To); minute = minute.Add(time.Minute) {
		w.Signals.Provider = append(w.Signals.Provider, window.ProviderMinute{Minute: minute, Limit: &limit})
	}
	models := fit.Models{Segments: []fit.Segments{{Phase: phase.Planning, Outcomes: []fit.Outcome{{
		Outcome: "planner_completed", Lengths: []sim.Duration{sim.Duration(time.Hour)},
	}}}}}
	models.Load.Tokens = 100
	run := func(modeled bool) sim.Report {
		t.Helper()
		if _, _, err := window.Write(windowPath, w); err != nil {
			t.Fatal(err)
		}
		args := []string{"run", "--window", windowPath,
			"--admission", "main+cap=2+signals=ceiling+limit.provider=1+limit.kills=1",
			"--merge", "recorded", "--priority", "rank", "--seed", "1", "--json"}
		if modeled {
			if _, _, err := fit.WriteModels(modelsPath, models); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--models", modelsPath)
		}
		var report sim.Report
		if err := json.Unmarshal([]byte(runLegionSim(t, binary, args...)), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	before := run(true)
	if got := before.Issues["ACME-2"].FirstStart; !got.Equal(at("10:01")) {
		t.Errorf("run --models starts ACME-2 at %s; want 10:01 from fitted flight", got)
	}
	for i := range w.Signals.Provider {
		w.Signals.Provider[i].Uncached = 10000
	}
	w.Signals.Kills = []window.GuardKill{{At: at("09:20")}, {At: at("10:15")}}
	after := run(true)
	if !reflect.DeepEqual(before.Issues, after.Issues) || !reflect.DeepEqual(before.Measures, after.Measures) {
		t.Error("run --models changed simulated work after only held-out tokens and kill moments changed")
	}
	models.Load.Tokens = 50
	if got := run(true).Issues["ACME-2"].FirstStart; !got.Equal(at("09:30")) {
		t.Errorf("at fitted token rate 50 ACME-2 starts at %s; want 09:30", got)
	}
	models.Load.Tokens = 0
	if got := run(true).Issues["ACME-2"].FirstStart; !got.Equal(at("09:30")) {
		t.Errorf("a zero-rate model starts ACME-2 at %s; want 09:30, not held-out signal replay", got)
	}
	// Removing --models restores recorded replay. Every held-out minute
	// exceeds the project limit, so neither issue starts inside the window.
	replay := run(false)
	if !replay.Issues["ACME-1"].FirstStart.IsZero() || !replay.Issues["ACME-2"].FirstStart.IsZero() {
		t.Errorf("recorded signal replay ignored the held-out provider counts: %+v", replay.Issues)
	}
	models.Load.Kills = 3600
	if got := run(true).Issues["ACME-2"].FirstStart; !got.After(at("10:59")) || got.After(at("11:00")) {
		t.Errorf("at 3600 fitted kills per issue-hour ACME-2 starts at %s; want (10:59, 11:00]", got)
	}
}
