package sim

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The reader applied a leave at 09:30, then could not decide whether the 09:45 todo opened the
// next run. The undecided re-entry is incomplete input: the leave must not settle the issue as
// out of the workflow from then on.
func TestAnUndecidedReentryAfterARecordedLeaveRefusesTheRun(t *testing.T) {
	t.Parallel()
	root := fixtureIssue(t, "ACME-1", "09:00")
	root.Timeline.Entries = entered(t, root.Key, "09:00")
	root.Status = append(root.Status, window.StatusAt{At: at(t, "09:30"), Status: "backlog"},
		window.StatusAt{At: at(t, "09:45"), Status: "todo"})
	root.Timeline.Leaves = []window.Leave{{At: at(t, "09:30"), Status: "backlog", Source: "dispatch"}}
	root.Timeline.Workflow = []window.WorkflowSpan{{From: at(t, "09:45"), Generation: 1,
		State: window.WorkflowUnknown, Field: window.WorkflowReentryField}}
	valid := fixtureIssue(t, "ACME-2", "10:00", work(t, phase.Planning, "10:00", "10:30"))
	_, err := Run(fixtureWindow(t, 2, root, valid), Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Slowdown: 2})
	if err == nil || !strings.Contains(err.Error(), window.WorkflowReentryField) {
		t.Errorf("an undecided re-entry after a recorded leave read as settled: %v", err)
	}
}

// A root with design work before the reach (a carried gate registration), then a person's
// backlog under no release record: the exit is undecided. The run must read the root's state as
// unknown from the exit, never as out of the workflow, whatever earlier unknown span stands. A
// slowdown other than 1 reads the recorded flight population, which needs that state, so the run
// refuses with the re-entry field; a run that needs no such judgement withholds the readings it
// decides in its scorecard, naming the field.
func TestAnUndecidedExitAfterCarriedDesignWorkIsNoSettledLeave(t *testing.T) {
	t.Parallel()
	manifest := raw.RawManifest{
		Format: raw.RawFormat, Project: "ACME", From: at(t, "10:00"), To: at(t, "12:00"),
		Before: window.Duration(at(t, "10:00").Sub(at(t, "09:00"))),
		Parts: []raw.RawPart{{Start: at(t, "09:00"), Release: "legion-v20.42.5",
			Rule: "legion-v20.42.5", Commit: strings.Repeat("a", 40)}},
		Files: map[string]string{},
	}
	event := func(key string, seq int, clock, status string) string {
		return `{"id":` + strconv.Itoa(seq) + `,"seq":` + strconv.Itoa(seq) + `,"issue_key":"` + key + `","project":"ACME","type":"issue.updated",` +
			`"actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T` + clock + `Z","payload":{"key":"` + key + `","project":"ACME",` +
			`"status":"` + status + `","rank":"a0","priority":1,"labels":["legion"],"parent":"","blocked_by":[],"changed":["status"]}}` + "\n"
	}
	phase := func(clock, from, to, trigger string) string {
		return `{"time":"2001-03-05T` + clock + `Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-2","tree":"ACME-2",` +
			`"from":"` + from + `","to":"` + to + `","trigger":"` + trigger + `","status":"in_progress"}` + "\n"
	}
	w := buildNativeHandoverFixture(t, manifest, map[string]string{
		raw.RawLogFile: `{"time":"2001-03-05T09:00:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":2}` + "\n" +
			phase("10:00:00", "admitted", "planning", "gate_opened") + phase("10:30:00", "planning", "implementing", "planner_completed"),
		raw.RawCarriedGatesFile: `{"sourceSha256":"` + strings.Repeat("a", 64) + `","line":{"time":"2001-03-05T07:10:00Z","level":"INFO",` +
			`"msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,` +
			`"step":"spec","gated_steps":["spec"]}}` + "\n",
		raw.RawEventsDir + "/ACME-1.jsonl": event("ACME-1", 1, "07:00:00", "todo") + event("ACME-1", 2, "07:30:00", "backlog"),
		raw.RawEventsDir + "/ACME-2.jsonl": event("ACME-2", 1, "09:50:00", "todo"),
	})
	options := Options{Admission: "test-cap+cap=2", Merge: "recorded", Priority: "test-arrival", Slowdown: 2}
	if _, err := Run(w, options); err == nil || !strings.Contains(err.Error(), window.WorkflowReentryField) {
		t.Errorf("the slowed run read the undecided exit as a settled leave: %v; workflow %+v", err, w.Issues["ACME-1"].Timeline.Workflow)
	}
	options.Slowdown = 1
	result, err := Run(w, options)
	if err != nil {
		t.Fatalf("the run at the recorded speed refused: %v", err)
	}
	if !slices.ContainsFunc(result.Scorecard.Incomplete, func(gap ProjectionGap) bool {
		return gap.Input.Subject == "ACME-1" && strings.Contains(gap.Input.Detail, window.WorkflowReentryField)
	}) {
		t.Errorf("the run read the undecided exit as a settled leave: incomplete %+v; workflow %+v",
			result.Scorecard.Incomplete, w.Issues["ACME-1"].Timeline.Workflow)
	}
}
