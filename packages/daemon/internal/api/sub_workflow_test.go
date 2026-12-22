package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An old client must not activate a binding it cannot read. The ordinary plan is the control:
// the same caller and document must still be able to register without a staged result.
func TestRegisterPlanRefusesBindingForAnOlderContract(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	binding := taskBlock("reference", "")
	binding.Attributes["issue"] = "dispatch://LEGION-211"
	w.h.handoffs.givePlan(childDoc, 1, binding)
	send := func(version int) (int, string) {
		answer := w.h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
			GrantID: w.root.grant(t), Issue: "LEGION-209", ArtifactID: childDoc, Version: version,
		}, stating(275))
		return answer.Code, answer.Body.String()
	}
	if status, body := send(1); status != 409 || !strings.Contains(body, `"code":"PLAN_STAGING_UNSUPPORTED"`) {
		t.Errorf("old client registering a binding: %d %s; want PLAN_STAGING_UNSUPPORTED", status, body)
	}
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if pending, err := records.PendingStagedPlanVersion(ctx, tx, "LEGION-209"); err != nil || pending != nil {
			t.Errorf("refused registration left a staged row: %+v, %v", pending, err)
		}
		if stored, err := records.Plan(ctx, tx, "LEGION-209", 1); err != nil || stored != nil {
			t.Errorf("refused registration selected a version: %+v, %v", stored, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("ordinary", "tester"))
	if status, body := send(2); status != http.StatusOK || strings.Contains(body, `"staged"`) {
		t.Errorf("old client registering an ordinary plan: %d %s; want 200 without staged", status, body)
	}
}

// The report door refuses an issue that is not a bound workflow; the routine register_plan
// call checks the same issue and grant are otherwise live.
func TestAnUnboundIssueCannotReportASubWorkflow(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.h.handoffs.documents[planDoc] = "LEGION-208"
	w.h.handoffs.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 1}
	w.h.handoffs.givePlan(planDoc, 1, taskBlock("ordinary", "tester"))
	if ans := registerPlan(w.h, w.root.grant(t), "LEGION-208", planDoc, 1); ans.Code != http.StatusOK {
		t.Fatalf("register control plan: %d %s", ans.Code, ans.Body)
	}
	ans := w.h.request(http.MethodPost, "/legion/v1/sub-workflows/report", map[string]any{
		"grantId": w.root.grant(t), "issue": "LEGION-208", "generation": issueGeneration(t, w.h, "LEGION-208"), "version": 1,
		"heads": []map[string]string{{"repo": "acme/widgets", "head": strings.Repeat("a", 40)}},
		"tasks": []map[string]any{{"task": "ordinary", "kind": "step", "place": 1, "starts": 1, "head": strings.Repeat("a", 40)}},
	}, nil)
	if ans.Code != http.StatusConflict || !strings.Contains(ans.Body.String(), `"code":"REPORT_STALE"`) {
		t.Errorf("report from an unbound issue = %d %s; want REPORT_STALE", ans.Code, ans.Body)
	}
}

func TestSubWorkflowReportAcceptsAnEmptySelectedPlan(t *testing.T) {
	t.Parallel()
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()})
	const parent, child, task = "LEGION-208", "LEGION-209", "bound"
	const generation, version = 1, 2
	seedIssueAt(t, h, parent, phase.Admitted)
	seedIssueAt(t, h, child, phase.Admitted)
	parentOwner := newLiveClaim(t, h, parent, claim.RoleArchitect)
	childOwner := newLiveClaim(t, h, child, claim.RoleArchitect)
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		parentPlan := record.PlanVersion{Issue: parent, Generation: generation, Version: 1, Source: record.PlanSourceOwner,
			ArtifactID: planDoc, GivenBy: parentOwner.token, GivenAt: now}
		if err := records.PutPlan(ctx, tx, parentPlan, []record.PlanTask{{Issue: parent, Generation: generation, PlanVersion: 1,
			Task: task, BlockID: "bound-block", Owner: "architect", State: record.TaskWaiting}}, nil); err != nil {
			return err
		}
		if err := records.PutSubWorkflows(ctx, tx, parent, generation, []record.SubWorkflow{{Child: child,
			Issue: parent, Generation: generation, Task: task, Owner: "architect"}}); err != nil {
			return err
		}
		childPlan := record.PlanVersion{Issue: child, Generation: generation, Version: version, Source: record.PlanSourceOwner,
			ArtifactID: childDoc, GivenBy: childOwner.token, GivenAt: now, PartsOnly: true}
		if err := records.PutPlan(ctx, tx, childPlan, nil, nil); err != nil {
			return err
		}
		return records.MarkSubWorkflowStarted(ctx, tx, child)
	}); err != nil {
		t.Fatalf("seed the selected empty plan and its started binding: %v", err)
	}

	req := SubWorkflowReportRequest{GrantID: childOwner.grant(t), Issue: child, Generation: generation, Version: version,
		Heads: []SubWorkflowReportHead{}, Tasks: []SubWorkflowReportTask{}}
	const route = "/legion/v1/sub-workflows/report"
	assertReceipt := func() {
		t.Helper()
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			b, found, err := records.SubWorkflowOf(ctx, tx, child)
			if err != nil {
				return err
			}
			if !found || !b.ReportCurrent || b.ReportRevision != 1 || b.ReportedGeneration != generation || b.ReportedVersion != version ||
				len(b.ReportedHeads)+len(b.ReportedTasks)+len(b.ReportedNested) != 0 {
				t.Fatalf("empty report receipt = %+v, want current revision 1 of generation %d version %d with no heads, steps or nested receipts", b, generation, version)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []SubWorkflowReportResponse{{Taken: true}, {Unchanged: true}} {
		answer := h.requestUnsettled(http.MethodPost, route, req, nil)
		if answer.Code != http.StatusOK {
			t.Fatalf("report of the selected empty plan = %d %s, want 200 with %+v", answer.Code, answer.Body, want)
		}
		var got SubWorkflowReportResponse
		decodeInto(t, answer, &got)
		if got != want {
			t.Fatalf("report of the selected empty plan = %+v, want %+v", got, want)
		}
		assertReceipt()
	}

	req.Heads = []SubWorkflowReportHead{{Repo: "acme/widgets", Head: strings.Repeat("a", 40)}}
	answer := h.requestUnsettled(http.MethodPost, route, req, nil)
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"code":"PARTS_NOT_JOINED"`) {
		t.Fatalf("empty plan report with an unrelated head = %d %s, want PARTS_NOT_JOINED", answer.Code, answer.Body)
	}
	assertReceipt()
}

// The issue's owner cannot write the first parts on behalf of a sub-owner. The same plan
// without the unauthorized part checks that the declaration itself is not refused.
func TestRegisterPlanRefusesTheIssueOwnerWritingAnInlinePart(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	group := taskBlock("group", "")
	group.BlockID = "LEGION-209/plan-md#group@1"
	group.Attributes["owner"] = string(claim.RoleArchitect)
	part := taskBlock("part", "tester")
	part.BlockID = "LEGION-209/plan-md#part@1"
	part.Attributes["parent"] = childRef(group.ID)
	w.h.handoffs.givePlan(childDoc, 1, group, part)
	got := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 1)
	var refusal PlanRefusal
	decodeInto(t, got, &refusal)
	if got.Code != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != "part" {
		t.Errorf("issue owner adding part: %d %s; want PLAN_REFUSED naming part:\n%s", got.Code, got.Body, w.h.serverLog.String())
	}
	w.h.handoffs.givePlan(childDoc, 2, group)
	if control := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, 2); control.Code != http.StatusOK {
		t.Errorf("issue owner declaring the group: %d %s; want 200:\n%s", control.Code, control.Body, w.h.serverLog.String())
	}
}

// Two live grants on one issue can register different parts of the same document.
// The same sub-owner's attempt to change the parent task is the negative control.
func TestASubOwnerRegistersItsOwnPartsAndSteps(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	const issue = "LEGION-208"
	w.h.handoffs.documents[planDoc] = issue
	w.h.handoffs.approvals[planDoc] = dispatch.Approval{State: "none", LatestVersion: 3, Slug: "plan-md"}
	group := taskBlock("group", "")
	group.BlockID = issue + "/plan-md#group@1"
	group.Attributes["owner"] = string(claim.RoleArchitect)
	w.h.handoffs.givePlan(planDoc, 1, group)
	if answer := registerPlan(w.h, w.root.grant(t), issue, planDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register the group: %d %s; want 200:\n%s", answer.Code, answer.Body, w.h.serverLog.String())
	}
	token, err := claim.AgentToken(testProject, issue, claim.Agent(claim.RoleSubOwner))
	if err != nil {
		t.Fatal(err)
	}
	_, boot := w.h.launchAs(issue, issue, claim.RoleSubOwner, token)
	const session = "ses_sub_owner_group"
	registered := w.h.registered(boot, session)
	owner := liveClaim{h: w.h, token: token, session: session, secret: registered.Secret, tree: issue, issue: issue}
	working(t, w.h, token, issue)
	part := taskBlock("part", "tester")
	part.BlockID = issue + "/plan-md#part@2"
	part.Attributes["parent"] = "dispatch://" + issue + "/artifact/plan-md#b-group"
	groupWithSteps := taskBlock("group", "acceptance:owner")
	groupWithSteps.BlockID = group.BlockID
	groupWithSteps.Attributes["owner"] = string(claim.RoleArchitect)
	w.h.handoffs.givePlan(planDoc, 2, groupWithSteps, part)
	if answer := registerPlan(w.h, owner.grant(t), issue, planDoc, 2); answer.Code != http.StatusOK {
		t.Errorf("sub-owner registering its parts and steps: %d %s; want 200:\n%s", answer.Code, answer.Body, w.h.serverLog.String())
	}
	groupWithSteps.Text = "The group has different requirements."
	w.h.handoffs.givePlan(planDoc, 3, groupWithSteps, part)
	answer := registerPlan(w.h, owner.grant(t), issue, planDoc, 3)
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if answer.Code != http.StatusConflict || refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != "group" {
		t.Errorf("sub-owner changing the parent task text: %d %s; want PLAN_REFUSED naming group:\n%s", answer.Code, answer.Body, w.h.serverLog.String())
	}
}
