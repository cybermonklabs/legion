package fit

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestUnknownStartednessDoesNotBecomeAFittedLoadDenominator(t *testing.T) {
	t.Parallel()
	training := fixture(t, "one", "2001-03-05", 0)
	training.W.Issues["ACME-99"] = &window.Issue{
		Key: "ACME-99", Project: training.W.Project,
		Timeline: window.IssueTimeline{Workflow: []window.WorkflowSpan{{
			From: training.W.From, To: training.W.To, Generation: 1,
			State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow",
		}}},
	}
	models := Fit([]Window{training}, "source-head")
	if len(models.Load.Incomplete) == 0 {
		t.Fatal("a fit silently treated unknown flight as zero issue-hours")
	}
	encoded, err := json.Marshal(models.Load)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"tokens":null`) || !strings.Contains(string(encoded), `"issueHours":null`) {
		t.Errorf("unavailable load rates were emitted as numeric parameters: %s", encoded)
	}
	for _, parameter := range models.Manifest.Parameters {
		if parameter.Model == modelLoad {
			t.Errorf("the fit advertised a complete load parameter: %+v", parameter)
		}
	}
	held := fixture(t, "three", "2001-03-07", 0)
	forecast, err := Forecast(Options{Window: held, Models: models, Seeds: []uint64{1}})
	if err != nil {
		t.Fatal(err)
	}
	if len(forecast.Incomplete) == 0 {
		t.Fatal("forecast discarded its fit's missing source interval")
	}
	for _, rate := range forecast.Signals {
		if rate.Signal == "provider" || rate.Signal == "kills" {
			t.Errorf("unknown fit produced a conforming numeric rate: %+v", rate)
		}
	}
}

func TestForecastRowsDoNotRestoreUnavailableBracketedWaits(t *testing.T) {
	t.Parallel()
	models := fitted(t)
	clean := forecastOf(t, fixture(t, "three", "2001-03-07", 10), models, []uint64{1, 2})
	if !slices.ContainsFunc(clean.Rows, func(row Row) bool { return row.Measure == "waits[blocker_done].count" }) ||
		!slices.ContainsFunc(clean.Rows, func(row Row) bool { return row.Measure == "waits[blocker_done].hours" }) {
		t.Fatalf("clean held-out forecast omitted known bracketed wait rows: %+v", clean.Rows)
	}

	held := fixture(t, "three", "2001-03-07", 10)
	held.W.Issues["ACME-99"] = &window.Issue{
		Key:       "ACME-99",
		Project:   held.W.Project,
		BlockedBy: []window.BlockLink{{Blocker: "ACME-1", From: at(t, "2001-03-07", "10:00")}},
		Timeline: window.IssueTimeline{
			Entries: []window.Entry{{At: at(t, "2001-03-07", "09:00"), Tree: "ACME-99", Generation: 1}},
			Workflow: []window.WorkflowSpan{{
				From: at(t, "2001-03-07", "10:00"), To: at(t, "2001-03-07", "12:00"), Generation: 1,
				State: window.WorkflowUnknown, Field: "lifecycle.OpenUnderWorkflow", Phase: string(phase.Admitted),
			}},
			Waits: []window.Wait{{
				Kind: window.WaitLink, Start: at(t, "2001-03-07", "10:00"), End: at(t, "2001-03-07", "11:00"),
				EndedBy: window.EndedByBlockerDone, On: []string{"ACME-1"},
			}},
		},
	}

	card := sim.Score(held.W)
	encoded, err := json.Marshal(card)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["waits"]) != "null" {
		t.Fatalf("recorded scorecard did not encode unavailable waits as null: %s", fields["waits"])
	}
	for _, measured := range sim.MeasuresOf(card) {
		if strings.HasPrefix(measured.Name, "waits[") {
			t.Errorf("recorded MeasuresOf emitted unavailable wait %s=%g", measured.Name, measured.Value)
		}
	}

	got := forecastOf(t, held, models, []uint64{1, 2})
	if len(got.Incomplete) == 0 {
		t.Fatal("forecast dropped incomplete input metadata for unknown waits")
	}
	present := map[string]bool{}
	for _, row := range got.Rows {
		if strings.HasPrefix(row.Measure, "waits[") {
			t.Errorf("forecast restored unavailable bracketed wait row %+v", row)
		}
		present[row.Measure] = true
	}
	for _, miss := range got.Largest {
		if strings.HasPrefix(miss.Measure, "waits[") {
			t.Errorf("forecast ranked unavailable bracketed wait in largest errors: %+v", miss)
		}
	}
	for _, keep := range []string{
		"done", "workLeft", "slotHours.inTurn", "slotHours.noTurn", "queue[" + fixtureRepo + "].rebuiltGroups",
	} {
		if !present[keep] {
			t.Errorf("forecast dropped independently established row %q", keep)
		}
	}
}
