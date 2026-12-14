package workflowcore_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Every field of the completion fact reaches the core's report, each where the core reads it, and
// every field of the report is filled: a field either side gains fails here until the conversion
// carries it. The issue is the apply's subject, and the attestation read has no field in this core.
func TestEveryFieldOfTheCompletionReachesTheReport(t *testing.T) {
	t.Parallel()
	fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RoleTester, Claim: "tok-tester", Task: "a", Generation: 7,
		Summary: "tested", Verdict: workflow.VerdictFail, Commit: "h1", GitHubUnread: true, HandoffRecord: "rec-test", HandoffVersion: 3,
		Report: `{"head":"h1"}`, Session: "ses-tester", PlanRating: &record.PlanRating{Rating: 4, Reason: "it fit"}, MustRate: true,
		ReturnTo: 2, Entry: 5, FailedTasks: []string{"b"},
		AttestationRead: &intake.AttestationRead{Task: "a", Position: 2, Entry: 5, Attempt: 1, Head: "h1", Inputs: map[string]string{"b": "h0"}}}
	reachesNoField := map[string]bool{"Issue": true, "AttestationRead": true}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[intake.HandoffComplete]()) {
		if reflect.ValueOf(fact).FieldByIndex(field.Index).IsZero() {
			t.Fatalf("the fixture leaves the fact's %s empty, so this test cannot see whether it reaches the report", field.Name)
		}
	}
	want := workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:a:1:5:h1:fail", Claim: "tok-tester", Role: "tester", Task: "a",
		Generation: 7, Serving: 7, Entry: 5, Commit: "h1", Verdict: workflow.VerdictFail, Summary: "tested", ReturnTo: 2, FailedTasks: []string{"b"},
		Body: `{"head":"h1"}`, Write: workflow.WriteWritten, Record: "rec-test", Version: 3, Session: "ses-tester", GitHubUnread: true,
		Rating: 4, Reason: "it fit", MustRate: true}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[workflow.Report]()) {
		if reflect.ValueOf(want).FieldByIndex(field.Index).IsZero() {
			t.Fatalf("the report wanted leaves %s empty, so this test cannot see whether the conversion fills it", field.Name)
		}
	}
	got := workflowcore.ReportOf(want.Key, fact)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the report of the completion = %+v, want %+v", got, want)
	}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[intake.HandoffComplete]()) {
		if reachesNoField[field.Name] {
			continue
		}
		without := fact
		reflect.ValueOf(&without).Elem().FieldByIndex(field.Index).SetZero()
		if reflect.DeepEqual(workflowcore.ReportOf(want.Key, without), got) {
			t.Errorf("the fact's %s reaches no field of the report: the report is the same without it", field.Name)
		}
	}
}
