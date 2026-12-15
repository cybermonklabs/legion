package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/core/workflow/leancopy"
)

func TestStepAgreesWithLean_UnrelatedMootFault(t *testing.T) {
	requireLean(t)
	cases := stepCases()
	i := slices.IndexFunc(cases, func(c stepCase) bool { return c.name == "n3_failed_report_stops_and_opens_notice" })
	if i < 0 {
		t.Fatal("missing auditor failure case")
	}
	s := cases[i].start
	s.Tasks = slices.Clone(s.Tasks)
	s.Tasks[0].ID = "b"
	s.Tasks = append(s.Tasks, workflow.Task{ID: "a", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{{Phase: workflow.Merging, Role: workflow.Merger, Claim: "m"}}})
	s.Runs = slices.Clone(s.Runs)
	s.Runs[0].Task = "b"
	s.Owed = []workflow.Owed{{Effect: 9, Claim: "m", Task: "a", Place: 1, Role: workflow.Merger, Entry: 1}}
	s.LastEffect = 9
	s.PullRequest = workflow.PullRequest{State: workflow.PullRequestMerged, MergedIntoIssueBase: true}
	e := cases[i].events[0]
	e.Report.Task = "b"

	_, actual := workflow.Step(s, e)
	if len(actual) != 3 || actual[0].Kind != workflow.EffectStop || actual[0].Notice.Task != "b" ||
		actual[1].Kind != workflow.EffectOpen || actual[2].Kind != workflow.EffectEndStep ||
		slices.ContainsFunc(actual, func(f workflow.Effect) bool { return f.Kind == workflow.EffectMoot }) {
		t.Fatalf("unrelated report effects = %+v, want stop b, open, end b, and no moot", actual)
	}
	if d, err := compareWithLean(leancopy.Copy, goWorkflow, s, []workflow.Event{e}, nil); err != nil || d != nil {
		t.Fatalf("unchanged step and Lean disagree: %v %v", d, err)
	}

	subject := s.Issue + "/a/1/" + workflow.Merger + "/1"
	bad := func(s workflow.State, e workflow.Event) (workflow.State, []workflow.Effect) {
		next, effects := workflow.Step(s, e)
		effects = append(effects, workflow.Effect{ID: next.LastEffect + 1, Kind: workflow.EffectMoot,
			Moot: core.Moot{Kind: workflow.ObligationStep, Subject: subject,
				Episode: 9, By: core.EntrySuperseded}})
		return next, effects
	}
	_, faulted := bad(s, e)
	if len(faulted) != len(actual)+1 || faulted[len(faulted)-1].Moot.By != core.EntrySuperseded ||
		faulted[len(faulted)-1].Moot.Subject != subject {
		t.Fatalf("fault did not append the unrelated task's moot: %+v", faulted)
	}
	d, err := compareWithLean(leancopy.Copy, goCore{bad, workflow.Recorded}, s, []workflow.Event{e}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if d == nil || d.event != 0 || d.field != "effects[3]" {
		t.Fatalf("comparison of unrelated moot = %v, want mismatch at event 0 effects[3]", d)
	}
}
