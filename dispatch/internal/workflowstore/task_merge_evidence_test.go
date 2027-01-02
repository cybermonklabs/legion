package workflowstore

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// TestEachMissingEvidenceConstructorRequiresItsKindsIDs builds each kind with its constructor,
// once with every ID and once without each ID its kind requires. Without one, the constructor
// gives the invalid_evidence item that names what it lacks, never an item of the kind.
//
// Red control: checkedEvidence returns each item as it is (rc12-no-evidence-validation.patch);
// every row without an ID then keeps its kind.
func TestEachMissingEvidenceConstructorRequiresItsKindsIDs(t *testing.T) {
	const task, input, slug, expected, found = "task-key", "input-key", "input", "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, row := range []struct {
		name    string
		item    MissingEvidence
		kind    string
		invalid string
	}{
		{name: "binding without a task", item: NewMissingBinding(""), kind: MissingPullRequestBinding},
		{name: "binding", item: NewMissingBinding(task), kind: MissingPullRequestBinding},
		{name: "delivery head", item: NewMissingDeliveryHead(task, expected, found), kind: MissingDeliveryHead},
		{name: "delivery head without its found revision", item: NewMissingDeliveryHead(task, expected, ""), kind: MissingInvalidEvidence,
			invalid: "task_delivery_head lacks Found"},
		{name: "delivery head without a task or revisions", item: NewMissingDeliveryHead("", "", ""), kind: MissingInvalidEvidence,
			invalid: "task_delivery_head lacks Task, Expected, Found"},
		{name: "task check without a report", item: NewMissingTaskCheck(task, slug, expected, ""), kind: MissingTaskCheck},
		{name: "task check without a task", item: NewMissingTaskCheck("", slug, expected, found), kind: MissingInvalidEvidence,
			invalid: "task_check lacks Task"},
		{name: "independent pass", item: NewMissingIndependentPass(task, input, slug, expected, ""), kind: MissingIndependentPass},
		{name: "independent pass without its input", item: NewMissingIndependentPass(task, "", slug, expected, found), kind: MissingInvalidEvidence,
			invalid: "independent_pass lacks Input"},
		{name: "joined input", item: NewMissingJoinedInput(task, input, slug, expected, found), kind: MissingJoinedInput},
		{name: "empty joined input", item: NewMissingJoinedInput("", "", "", "", ""), kind: MissingInvalidEvidence,
			invalid: "joined_input lacks Task, Input, Slug"},
		{name: "joined merge content", item: NewMissingJoinedMergeContent(task, expected, found), kind: MissingJoinedMergeContent},
		{name: "joined merge content without its joined head", item: NewMissingJoinedMergeContent(task, expected, ""), kind: MissingInvalidEvidence,
			invalid: "joined_merge_content lacks Found"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.item.Kind != row.kind || row.item.Invalid != row.invalid {
				t.Fatalf("the item is %+v; want kind %s with Invalid %q", row.item, row.kind, row.invalid)
			}
			if row.kind == MissingInvalidEvidence && row.item.FailingName() != MissingInvalidEvidence {
				t.Fatalf("the invalid item's Failing word is %q; want %s", row.item.FailingName(), MissingInvalidEvidence)
			}
		})
	}
}

// TestValidMissingEvidenceStandsInForAnUnknownKindAndAnItemWithoutItsIDs passes a list with an
// item of a kind that is not declared and an empty joined_input item between two valid items.
// The list keeps its order and length; each invalid item becomes its invalid_evidence item.
//
// Red control: checkedEvidence returns each item as it is (rc12-no-evidence-validation.patch);
// the list comes back unchanged.
func TestValidMissingEvidenceStandsInForAnUnknownKindAndAnItemWithoutItsIDs(t *testing.T) {
	check := MissingEvidence{Kind: MissingTaskCheck, Task: "review-key", Slug: "review", Expected: "1111111111111111111111111111111111111111"}
	binding := MissingEvidence{Kind: MissingPullRequestBinding}
	got := ValidMissingEvidence([]MissingEvidence{check, {Kind: "unsigned_review", Task: "review-key"}, {Kind: MissingJoinedInput}, binding})
	want := []MissingEvidence{
		check,
		{Kind: MissingInvalidEvidence, Task: "review-key", Invalid: `the kind "unsigned_review" is not declared`},
		{Kind: MissingInvalidEvidence, Invalid: "joined_input lacks Task, Input, Slug"},
		binding,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the valid list is %+v; want %+v", got, want)
	}
	if names := FailingNames(got); !slices.Equal(names, []string{"task_check:review", MissingInvalidEvidence, MissingInvalidEvidence, MissingPullRequestBinding}) {
		t.Fatalf("the Failing view is %v", names)
	}
	if ValidMissingEvidence(nil) != nil {
		t.Fatal("an empty decision gained items")
	}
}

func TestAnAttesterCannotPassAChangeContainingTheirEarlierWork(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		recorded    []string
		selected    []string
		independent bool
		imported    bool
	}{
		{name: "earlier writer became a checker in the plan", selected: []string{"unrelated"}},
		{name: "the imported author returns under a short native key", selected: []string{"unrelated"}, imported: true},
		{name: "earlier check became a writer in the plan", recorded: []string{"unrelated"}, independent: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			const agent = "agent-b"
			earlier := TaskAttempt{ID: "earlier", TaskKey: "default/dependency", Definition: report.AttemptPlanTask(
				PlanTask{ID: "dependency", Role: "repo-builder", Merges: new(false), Attests: test.recorded}),
				RoleType: "implementation",
				Report:   &report.Receipt{Launch: 1, Session: "session-earlier"},
				Launches: []AttemptLaunch{{Number: 1, Agent: agent, Session: "session-earlier", RoleType: "implementation"}}}
			source := TaskAttempt{ID: "source", TaskKey: "a", Definition: report.AttemptPlanTask(PlanTask{Role: "implementer"}),
				Inputs: []AttemptInput{{Attempt: earlier.ID}}, Report: &report.Receipt{Launch: 1, Session: "session-a"},
				Launches: []AttemptLaunch{{Number: 1, Agent: "agent-a", Session: "session-a"}}}
			check := TaskAttempt{ID: "check", TaskKey: "b", Definition: report.AttemptPlanTask(PlanTask{Role: "implementer", Attests: []string{"a"}}),
				Report:   &report.Receipt{Launch: 1, Session: "session-b"},
				Launches: []AttemptLaunch{{Number: 1, Agent: agent, Session: "session-b"}}}
			w := TaskWorkflow{
				Plan:      &Plan{Tasks: []PlanTask{{ID: "dependency", Role: "repo-builder", Merges: new(false), Attests: test.selected}}},
				Attempts:  []TaskAttempt{earlier, source, check},
				byAttempt: map[string]taskAttemptState{earlier.ID: {index: 0}, source.ID: {index: 1}, check.ID: {index: 2}},
				Issue:     "TEST-1",
			}
			if test.imported {
				w.Attempts[0].Launches[0].Agent = "legion-test-test-1-" + agent
				w.Attempts[2].TeamIssue = w.Issue
			}
			if got := w.IndependentOf(w.Attempt(check.ID), w.Attempt(source.ID)); got != test.independent {
				t.Fatalf("check independence = %t, want %t", got, test.independent)
			}
		})
	}
}
