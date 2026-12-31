package daemon

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The release before left task a at its review, step 2, with a counted start but no commit it started
// at, and the boot found that review after the rest of the issue was imported: it is a continuation of
// the import. The import gave the implementer's pass before the review the head its phase row handed
// off. Dispatch continues the review only when its launch starts at the commit of each input it attests
// (ContinueImport refuses it as stale otherwise), so the continuation reads the retained source as the
// import did and starts the review at that head.
func TestTaskWorkflowImportContinuesALeftReviewAtThePassItAttests(t *testing.T) {
	t.Parallel()
	const (
		issue       = "TRC0C4D9-1"
		importID    = "4a7c2e91-6b3d-4f58-a0e2-9d1c7b5f3e86"
		planID      = "c1e85f3a-27d9-4b6e-8f04-5a3d9c2b7e61"
		team        = "7e2b9d4f-3a61-4c85-b9f0-2d8e6a1c5f37"
		implemented = "9d6a3f1c-5e82-4b07-a4c9-1f7e3b8d2a50"
		pending     = "3b8e1d7a-9c24-4f6b-8e53-0a2f6d9c4b18"
		implementer = "legion-trc0c4d9-trc0c4d9-1-implementer"
		reviewer    = "legion-trc0c4d9-trc0c4d9-1-reviewer"
		session     = "ses_reviewer_trc0c4d9-1"
		head        = "7777777777777777777777777777777777777777"
	)
	stage := store.TaskWorkflowImportStage{ID: importID, Generation: 1, Imported: true, PendingRun: pending, Tasks: json.RawMessage(`[
		{"id":"a","role":"implementer","type":"implementation","generation":1,"legacy_task":"a","legacy_place":1},
		{"id":"converted-review","role":"reviewer","type":"review","generation":1,"legacy_task":"a","legacy_place":2,
		 "needs":["a"],"attests":["a"]}
	]`), Legacy: json.RawMessage(fmt.Sprintf(`{
		"tasks":[{"task":"a","generation":1,"state":"running","running_kind":"step","position":2,"step_wait":"","plan_version":1}],
		"phases":[
			{"role":"implementer","claim":%q,"entry":0,"step_task":"a","step_place":1,"completed_at":"2026-12-27T22:00:00Z",
			 "handoff_commit":%q},
			{"role":"reviewer","claim":%q,"entry":1,"step_task":"a","step_place":2,"entry_raised_at":"2026-12-27T23:00:00Z"}],
		"claims":[{"token":%q,"role":"reviewer","session":%q,"generation":1,"state":"launching","serving_generation":1,"served_entry":1}],
		"runs":[{"task":"a","kind":"step","place":1,"starts":1,"generation":1,"run":"ended","claim":%q,"role":"implementer",
			"started_at":"2026-12-27T21:00:00Z",
			"record":{"id":%q,"type":"implementation","session":"ses_implementer_trc0c4d9-1","result":"passed","ended_at":"2026-12-27T22:00:00Z"}},
			{"task":"a","kind":"step","place":2,"starts":1,"generation":1,"entry":1,"run":"open","claim":%q,"role":"reviewer",
			"started_at":"2026-12-27T23:00:00Z","record":{"id":%q,"type":"review","session":%q}}]
	}`, implementer, head, reviewer, reviewer, session, implementer, implemented, reviewer, pending, session))}
	original := dispatch.TaskWorkflowImport{ID: importID, TeamRun: team, Plan: &dispatch.TaskImportPlan{
		WorkflowPlan: dispatch.WorkflowPlan{ID: planID, Generation: 1, Source: "default"},
		Tasks: []dispatch.TaskImportPlanTask{
			{WorkflowTask: dispatch.WorkflowTask{ID: "a", Role: "implementer", Type: "implementation", Needs: []string{}}},
			{WorkflowTask: dispatch.WorkflowTask{ID: "converted-review", Role: "reviewer", Type: "review", Needs: []string{"a"}, Attests: []string{"a"}}},
		},
	}, Attempts: []dispatch.TaskImportAttempt{{ID: implemented, Task: "a", TeamRun: team, Current: true, Decision: "pass",
		Report: &report.Receipt{Issue: issue, Run: implemented, Facts: report.Facts{Verdict: "pass", Commit: head}}}}}
	var source legacyTaskWorkflow
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		t.Fatal(err)
	}
	next, err := source.continuation(issue, team, stage, original, nil)
	if err != nil {
		t.Fatalf("continue the review %s of %s: %v", pending, issue, err)
	}
	if len(next.Attempt.Launches) != 1 || next.Attempt.Launches[0].Placement == nil {
		t.Fatalf("the continued review %s has the launches %+v, want one placed launch", pending, next.Attempt.Launches)
	}
	revision := next.Attempt.Launches[0].Placement.Revision
	attested := 0
	for _, input := range next.Attempt.Inputs {
		if !input.Attests {
			continue
		}
		attested++
		prior := findImportAttempt(original.Attempts, input.Attempt)
		if prior == nil || prior.Report == nil || prior.Report.Facts.Commit != revision {
			t.Fatalf("the continued review %s attests %s, whose imported report is %+v, but its launch starts at %q: Dispatch refuses a "+
				"continuation whose attested input reports another commit than the launch's revision (ContinueImport, ErrTaskStale), "+
				"so the review the release before left never goes on", pending, input.Attempt, prior, revision)
		}
	}
	if attested != 1 {
		t.Fatalf("the continued review %s has the inputs %+v, want the implementer's pass %s as the one input it attests",
			pending, next.Attempt.Inputs, implemented)
	}
}
