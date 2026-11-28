package api

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// These tests serve the plan view as the Dispatch server of legion/INFRA-1253 (77e66b71) answers
// it for an issue it converted, as INFRA-6513's tester read it live (the rig of
// scripts/e2e/plan-tree-read.sh, build Jobs infra-6513-plan-tree-probe-k8wbm and
// infra-6513-plan-tree-r2-k5899, 2026-11-28): each block of the issue's room (its spec,
// Verification document and plan) is keyed by the issue's tree, `<KEY>/tree#<id>`, in a node's
// id, in a node's parent and at each end of a tuple, and names its document in its `document`
// member; a block of another document, such as legion-plan.md or notes.md, is keyed
// `<KEY>/<slug>#<id>` and has no `document` member.

// planRoomTask is task block id of plan.md, at position in it, as Dispatch answers a block of a
// converted issue's room.
func planRoomTask(issue, id string, position int, attrs, body string, parent planTreeJSON) planTreeJSON {
	task := planTreeTask(issue, "tree", id, attrs, body, parent)
	task["document"] = planTreeJSON{"artifact_id": planDoc, "slug": "plan-md", "position": position}
	return task
}

// TestRegisterPlanHoldsAWrittenParentOfTheIssuesRoom catches a written parent refused as one the
// issue's tree does not hold, where the tree places the task under that very block and keys it by
// the issue's room.
func TestRegisterPlanHoldsAWrittenParentOfTheIssuesRoom(t *testing.T) {
	const issue = "LEGION-208"
	const steps = ` steps="implementer reviewer"`
	h, _, statuses := planHarness(t)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 2, Slug: "plan-md"}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	details := planQueryDetails(planDoc, planTreeJSON{"id": childDoc, "slug": "spec", "primary": true})
	root := planTreeEnd("issue", issue, "issue")
	statuses.tree = servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
		requirement := planTreeEnd("block", issue+"/tree#r1", "requirement")
		switch q.Get("v") {
		case "1": // r1 is a requirement of plan.md
			return 200, planTreePage(issue, 1, nil, root,
				planRoomTask(issue, "a", 2, steps+` parent="dispatch://`+issue+`/artifact/plan-md#b-r1"`, "Do it.", requirement))
		case "2": // r1 is a requirement of the spec
			return 200, planTreePage(issue, 2, nil, root,
				planRoomTask(issue, "a", 0, steps+` parent="dispatch://`+issue+`/spec#b-r1"`, "Do it.", requirement))
		}
		t.Errorf("unexpected tree query %v", q)
		return 400, planTreeJSON{"code": "TEST_BAD_QUERY", "error": "unexpected tree query"}
	})
	for _, version := range []int{1, 2} {
		response := registerPlan(h, architect.grant(t), issue, planDoc, version)
		if response.Code != http.StatusOK {
			t.Errorf("version %d, task a under the requirement its parent names = %d %s, want 200", version, response.Code, response.Body)
		}
	}
}

// TestRegisterPlanReadsANeedOfTheIssuesRoomAsTheDocumentReadDoes catches a need that names a task
// of the plan, written and held as a tuple, read as a need that names no task where Dispatch keys
// both blocks by the issue's room.
func TestRegisterPlanReadsANeedOfTheIssuesRoomAsTheDocumentReadDoes(t *testing.T) {
	const issue = "LEGION-208"
	const steps = ` steps="implementer reviewer"`
	h, _, statuses := planHarness(t)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 1, Slug: "plan-md"}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	need := "dispatch://" + issue + "/artifact/plan-md#b-a"
	a, b := taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer")
	b.Attributes["needs"] = need
	statuses.givePlan(planDoc, 1, a, b)
	root := planTreeEnd("issue", issue, "issue")
	tree := servePlanTree(t, issue, planQueryDetails(planDoc), func(q url.Values) (int, planTreeJSON) {
		page := planTreePage(issue, 1, nil, root,
			planRoomTask(issue, "a", 0, steps, a.Text, root),
			planRoomTask(issue, "b", 2, ` needs="`+need+`"`+steps, b.Text, root))
		aEnd, bEnd := planTreeEnd("block", issue+"/tree#a", "plan_task"), planTreeEnd("block", issue+"/tree#b", "plan_task")
		page["tuples"] = []planTreeJSON{
			{"kind": "part_of", "from": aEnd, "to": root},
			{"kind": "needs", "from": bEnd, "to": aEnd},
			{"kind": "part_of", "from": bEnd, "to": root},
		}
		return 200, page
	})
	for _, client := range []*dispatch.HTTPClient{nil, tree} {
		statuses.tree = client
		assertPlanRefused(t, registerPlan(h, architect.grant(t), issue, planDoc, 1),
			PlanReason{Reason: "the plan has 2 tasks (a, b), and this release runs one task for each issue. This release of Legion does not carry it out yet."},
			PlanReason{Task: "b", Reason: "task b needs a. This release of Legion does not carry it out yet."})
	}
}

// TestRegisterPlanHoldsARoomParentOfATaskOfAnotherDocument catches a written parent refused as
// one the tree does not hold where the only plan block of the answer is a block of
// legion-plan.md, which Dispatch keys `<KEY>/legion-plan-md#<id>` with no `document` member,
// and the requirement of the spec it stands under is keyed by the issue's room. Observed live in
// build Job infra-6513-plan-tree-r2-k5899 (2026-11-28) against the head f8a1979b: plan.md holds
// no task block, and register_plan of it refused task t of legion-plan.md, which stands under r1.
func TestRegisterPlanHoldsARoomParentOfATaskOfAnotherDocument(t *testing.T) {
	const issue = "LEGION-208"
	const specDoc = "8c3f2e5a-4d9b-4f7c-a1e2-5b6c7d8e9f01"
	h, _, statuses := planHarness(t)
	statuses.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 1, Slug: "plan-md"}
	architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
	details := planQueryDetails(planDoc, planTreeJSON{"id": specDoc, "slug": "spec", "primary": true},
		planTreeJSON{"id": childDoc, "slug": "legion-plan-md", "primary": false})
	root := planTreeEnd("issue", issue, "issue")
	statuses.tree = servePlanTree(t, issue, details, func(q url.Values) (int, planTreeJSON) {
		return 200, planTreePage(issue, 1, nil, root,
			planTreeTask(issue, "legion-plan-md", "t", ` steps="implementer reviewer" parent="dispatch://`+issue+`/spec#b-r1"`,
				"Do task t.", planTreeEnd("block", issue+"/tree#r1", "requirement")))
	})
	response := registerPlan(h, architect.grant(t), issue, planDoc, 1)
	want := `{"plan":{"version":1,"tasks":[{"id":"t","steps":["implementer","reviewer"]}]}}`
	if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
		t.Fatalf("task t of legion-plan.md under the spec's r1 = %d %s, want 200 %s", response.Code, response.Body, want)
	}
}
