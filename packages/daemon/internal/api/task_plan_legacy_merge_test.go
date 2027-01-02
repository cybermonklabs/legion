package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestRegisterPlanKeepsLegacyMergeSemanticsForTextEdits(t *testing.T) {
	t.Parallel()
	h, _, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := authoredPlanBlock("work", "implementer")
	work.Text = "Refine the wording of the same work."
	d.giveAuthoredPlan(planDoc, 2, work)
	d.snapshots[typedPlanIssue] = &dispatch.WorkflowPlan{
		ID: "14e63de8-c579-4aba-8240-b741bafb856a", Generation: 1, Source: "owner", Group: "owner",
		ArtifactID: new(planDoc), Version: new(1),
		Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer", Type: "implementation", Text: "The original wording."}},
	}
	const merger = "generated/merger/1/default/work"
	d.replyPlan = func(selected dispatch.WorkflowPlan) dispatch.WorkflowPlan {
		selected.Tasks = append(selected.Tasks, dispatch.WorkflowTask{ID: merger, Role: "merger", MergeOf: "work"})
		return selected
	}
	answer := registerPlan(h, architect, typedPlanIssue, planDoc, 2)
	if answer.Code != http.StatusOK || len(d.requests) != 1 {
		t.Fatalf("register the edited legacy plan = %d %s, writes=%+v", answer.Code, answer.Body, d.requests)
	}
	write := d.requests[0].write
	if write.MergeMode != "" || len(write.Tasks) != 1 || write.Tasks[0].ID != work.ID ||
		write.PlanDocument == nil || write.PlanDocument.ArtifactID != planDoc || write.PlanDocument.Version != 2 {
		t.Fatalf("legacy text edit sent %+v, want the same task and merge semantics with the edited document version", write)
	}
	var registered PlanRegisterResponse
	decodeInto(t, answer, &registered)
	if len(registered.Plan.Tasks) != 2 || registered.Plan.Tasks[1].ID != merger || registered.Plan.Tasks[1].MergeOf != "work" ||
		registered.Plan.Tasks[1].Needs == nil || len(*registered.Plan.Tasks[1].Needs) != 0 {
		t.Fatalf("registration must return the projected merger with an empty needs list: %s", answer.Body)
	}
}

func TestRegisterPlanRelaysAnExplicitMergeAndItsConsumer(t *testing.T) {
	t.Parallel()
	h, _, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := authoredPlanBlock("work", "implementer")
	merge := authoredPlanBlock("deliver", "merger")
	merge.Attributes["merge_of"] = work.ID
	consumer := authoredPlanBlock("consumer", "checker")
	consumer.Attributes["needs"] = "dispatch://" + typedPlanIssue + "/artifact/plan-md#b-deliver"
	d.giveAuthoredPlan(planDoc, 1, work, merge, consumer, roleBlock("checker", plan.TypeReview))

	registered := requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 1),
		1, work.ID, merge.ID, consumer.ID)
	held := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	if held.MergeMode != dispatch.ExplicitMerges || len(held.Tasks) != 3 ||
		held.Tasks[1].MergeOf != work.ID || held.Tasks[2].Type != "review" ||
		len(held.Tasks[2].Needs) != 1 || held.Tasks[2].Needs[0] != merge.ID {
		t.Fatalf("selected plan %+v does not preserve the explicit merge or the custom consumer", held)
	}
	if registered.MergeMode != dispatch.ExplicitMerges || len(registered.Tasks) != 3 ||
		registered.Tasks[1].MergeOf != work.ID {
		t.Fatalf("registration did not return the selected merge relation: %+v", registered)
	}
}

func TestRegisterPlanDoesNotSendAnExplicitMergeToEarlierDispatch(t *testing.T) {
	t.Parallel()
	h, _, d := authoredPlanHarness(t)
	d.namedMergesActive = false
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := authoredPlanBlock("work", "implementer")
	merge := authoredPlanBlock("deliver", "merger")
	merge.Attributes["merge_of"] = work.ID
	d.giveAuthoredPlan(planDoc, 1, work, merge)
	d.selectPlan = func(req planSelection, _ *dispatch.WorkflowPlan) (*dispatch.WorkflowPlan, error) {
		selected := selectedAuthoredPlan(req)
		selected.MergeMode = ""
		for i := range selected.Tasks {
			selected.Tasks[i].MergeOf = ""
		}
		return selected, nil
	}

	answer := registerPlan(h, architect, typedPlanIssue, planDoc, 1)
	if len(d.requests) != 0 || d.snapshots[typedPlanIssue] != nil {
		t.Fatalf("the daemon contacted the earlier writer and it stored %+v after %d writes", d.snapshots[typedPlanIssue], len(d.requests))
	}
	var failure Failure
	decodeInto(t, answer, &failure)
	if answer.Code != http.StatusConflict || failure.Code != "PLAN_INPUT" || !strings.Contains(failure.Error, "named merge") {
		t.Fatalf("explicit selection returned HTTP %d %+v, want an actionable refusal before any Dispatch write", answer.Code, failure)
	}

	d.giveAuthoredPlan(planDoc, 2, work)
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 2), 2, work.ID)
	if len(d.requests) != 1 || d.requests[0].write.MergeMode != "" {
		t.Fatalf("legacy registration sent %+v, want one write without a merge mode", d.requests)
	}
}

func TestRegisterPlanDefaultsOnlyTheOmittedAuthoredCheckRole(t *testing.T) {
	t.Parallel()
	h, _, d := authoredPlanHarness(t)
	architect := newLiveClaim(t, h, typedPlanIssue, claim.RoleArchitect).grant(t)
	work := authoredPlanBlock("work", "implementer")
	review := authoredPlanBlock("review", "reviewer")
	base := "dispatch://" + typedPlanIssue + "/artifact/"
	review.Attributes["attests"] = base + "plan-md#b-work"
	merge := authoredPlanBlock("deliver", "merger")
	merge.Attributes["merge_of"] = work.ID
	merge.Attributes["needs"] = base + "plan-md#b-review"
	check := func(id, role string) dispatch.DocumentBlock {
		block := authoredPlanBlock(id, role)
		if role == "" {
			delete(block.Attributes, "role")
		}
		block.Attributes["check"] = base + "verification-md#b-" + id
		block.Attributes["needs"] = base + "plan-md#b-deliver"
		return block
	}
	d.giveAuthoredPlan(planDoc, 1, work, review, merge, check("defaulted", ""), check("explicit", "implementer"))
	requireRegisteredPlan(t, registerPlan(h, architect, typedPlanIssue, planDoc, 1), 1, "work", "review", "deliver", "defaulted", "explicit")
	held := requireSelectedVersion(t, d, typedPlanIssue, planDoc, 1)
	if len(held.Tasks) != 5 || held.Tasks[3].ID != "defaulted" || held.Tasks[3].Role != "reviewer" ||
		held.Tasks[4].ID != "explicit" || held.Tasks[4].Role != "implementer" {
		t.Fatalf("role defaults can only fill the omitted check role, got %+v", held.Tasks)
	}
}
