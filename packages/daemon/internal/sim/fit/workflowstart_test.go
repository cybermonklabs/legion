package fit

import (
	"encoding/json"
	"strings"
	"testing"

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
