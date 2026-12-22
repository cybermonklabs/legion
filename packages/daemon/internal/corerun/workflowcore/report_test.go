package workflowcore_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// Every field of the completion fact reaches the core's report, each where the core reads it, and
// every field of the report is filled: a field either side gains fails here until the conversion
// carries it. The issue is the apply's subject, and the moment the route received the completion
// the source time of the report's event. The commit reaches it as the store keeps it.
func TestEveryFieldOfTheCompletionReachesTheReport(t *testing.T) {
	t.Parallel()
	fact := intake.HandoffComplete{Issue: issueKey, Role: claim.RoleTester, Claim: "tok-tester", Task: "a", Generation: 7, Serving: 6,
		ClaimHolds: "it holds no task", OwnClaim: true,
		Summary: "tested", Verdict: workflow.VerdictFail, Commit: "h1", GitHubUnread: true, HandoffRecord: "rec-test", HandoffVersion: 3,
		Report: `{"head":"h1"}`, Session: "ses-tester", PlanRating: &record.PlanRating{Rating: 4, Reason: "it fit"},
		ReturnTo: 2, Entry: 5, FailedTasks: []string{"b"}, Received: time.UnixMilli(1811840460000).UTC(),
		AttestationRead: &intake.AttestationRead{Task: "a", Position: 2, Entry: 5, Attempt: 1, Head: "h1", Inputs: map[string]string{"c": "h2", "b": "h0"}},
		Parts:           &intake.PartsRead{Head: "h1"}}
	// The issue is the apply's subject, and Received the source time of the report's event
	// (workflowcore.Completion), which the runner stores beside its runner time: neither is a field of
	// the report.
	reachesNoField := map[string]bool{"Issue": true, "Received": true}
	for _, field := range reflect.VisibleFields(reflect.TypeFor[intake.HandoffComplete]()) {
		if reflect.ValueOf(fact).FieldByIndex(field.Index).IsZero() {
			t.Fatalf("the fixture leaves the fact's %s empty, so this test cannot see whether it reaches the report", field.Name)
		}
	}
	want := workflow.Report{Key: "handoff:LEGION-208:7:7:7:tester:testing:a:1:5:h1:fail", Claim: "tok-tester", Role: "tester", Task: "a",
		Generation: 7, Serving: 6, ClaimHolds: "it holds no task", Entry: 5, Commit: "h1", Verdict: workflow.VerdictFail, Summary: "tested",
		ReturnTo: 2, FailedTasks: []string{"b"}, Body: `{"head":"h1"}`, Record: "rec-test", Version: 3,
		Session: "ses-tester", GitHubUnread: true, Rating: 4, Reason: "it fit", OwnClaim: true,
		Read: workflow.AttestationRead{Task: "a", Position: 2, Entry: 5, Attempt: 1, Head: "h1",
			Inputs: []workflow.Input{{Key: "b", Head: "h0"}, {Key: "c", Head: "h2"}}},
		Parts: &workflow.PartsRead{Head: "h1"}}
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
	unstored := fact
	unstored.Commit = "h\x001"
	if commit := workflowcore.ReportOf(want.Key, unstored).Commit; commit != storetext.Text(unstored.Commit) {
		t.Errorf("the report's commit of %q = %q, want the store's %q", unstored.Commit, commit, storetext.Text(unstored.Commit))
	}
}

func TestJoinedSubOwnerReportAdvancesWithoutACallerVerdict(t *testing.T) {
	t.Parallel()
	fact := intake.HandoffComplete{Role: claim.RoleSubOwner, Commit: "joined", Parts: &intake.PartsRead{Head: "joined"}}
	if got := workflowcore.ReportOf("joined", fact); got.Verdict != workflow.VerdictPass {
		t.Fatalf("a sub-owner's joined report becomes verdict %q, want pass", got.Verdict)
	}
	fact.Parts = nil
	if got := workflowcore.ReportOf("not joined", fact); got.Verdict != "" {
		t.Fatalf("a sub-owner report with no parts read becomes verdict %q, want an empty verdict", got.Verdict)
	}
}
