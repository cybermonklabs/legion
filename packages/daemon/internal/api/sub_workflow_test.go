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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestRegisterPlanStagesBindingForAnOlderContract(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	parent := "LEGION-209"
	w.h.handoffs.issues["LEGION-213"] = dispatch.Issue{Key: "LEGION-213", Status: "backlog", Parent: &parent}
	binding := taskBlock("reference", "")
	binding.Attributes["issue"] = "dispatch://LEGION-213"
	w.h.handoffs.givePlan(childDoc, 1, binding)
	answer := w.h.requestUnsettled(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
		GrantID: w.root.grant(t), Issue: parent, ArtifactID: childDoc, Version: 1,
	}, stating(275))
	if status, body := answer.Code, answer.Body.String(); status != http.StatusAccepted || strings.Contains(body, `"plan"`) || strings.Contains(body, `"staged"`) {
		t.Errorf("old client registering a binding: %d %s; want 202 without a plan or staged field", status, body)
	}
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if pending, err := records.PendingStagedPlanVersion(ctx, tx, parent); err != nil || pending == nil || pending.Version != 1 {
			t.Errorf("registration left no pending reservation for version 1: %+v, %v", pending, err)
		}
		if stored, err := records.Plan(ctx, tx, "LEGION-209", 1); err != nil || stored != nil {
			t.Errorf("pending registration selected a version: %+v, %v", stored, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRegisterPlanTakesAnOrdinaryPlanForAnOlderContract(t *testing.T) {
	t.Parallel()
	w := newPlanWorld(t, true)
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("ordinary", "tester"))
	answer := w.h.request(http.MethodPost, "/legion/v1/plans/register", PlanRegisterRequest{
		GrantID: w.root.grant(t), Issue: "LEGION-209", ArtifactID: childDoc, Version: 2,
	}, stating(275))
	if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), `"staged"`) || !strings.Contains(answer.Body.String(), `"plan"`) {
		t.Errorf("old client registering an ordinary plan: %d %s; want 200 with a plan and no staged field", answer.Code, answer.Body)
	}
}

func TestRegisterPlanAnswersWithTheReservationThatWonTheFactRace(t *testing.T) {
	w := newPlanWorld(t, true)
	const parent = "LEGION-209"
	under := parent
	w.h.handoffs.issues["LEGION-213"] = dispatch.Issue{Key: "LEGION-213", Status: "backlog", Parent: &under}
	binding := taskBlock("reference", "")
	binding.Attributes["issue"] = "dispatch://LEGION-213"
	w.h.handoffs.givePlan(childDoc, 1, binding)
	w.h.handoffs.givePlan(childDoc, 2, taskBlock("ordinary", "tester"))
	const route = "/legion/v1/plans/register"
	grant := w.root.grant(t)
	var winner PlanRegisterResponse
	var loserEvent string
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, _, id string, fact intake.Fact) error {
		if given, ok := fact.(intake.PlanGiven); ok && given.Issue == parent && given.Plan.Version == 2 {
			loserEvent = id
			first := w.h.requestUnsettled(http.MethodPost, route, PlanRegisterRequest{
				GrantID: grant, Issue: parent, ArtifactID: childDoc, Version: 1,
			}, nil)
			if first.Code != http.StatusAccepted {
				t.Fatalf("the winning registration did not reserve the child: %d %s", first.Code, first.Body)
			}
			decodeInto(t, first, &winner)
		}
		return nil
	}})
	defer restore()
	answer := w.h.requestUnsettled(http.MethodPost, route, PlanRegisterRequest{
		GrantID: grant, Issue: parent, ArtifactID: childDoc, Version: 2,
	}, nil)
	if loserEvent == "" || winner.Staged == nil || winner.Staged.Operation == "" || winner.Staged.State != "pending" {
		t.Fatalf("the competing request did not reach the fact race, winner: %+v", winner.Staged)
	}
	if answer.Code != http.StatusAccepted {
		t.Fatalf("the losing registration gave %d %s; want 202 for the winner", answer.Code, answer.Body)
	}
	var got PlanRegisterResponse
	decodeInto(t, answer, &got)
	if strings.Contains(answer.Body.String(), `"plan"`) || got.Staged == nil || *got.Staged != *winner.Staged {
		t.Fatalf("the losing registration gave %s, want only the winning reservation %+v", answer.Body, *winner.Staged)
	}
	var spent bool
	if err := w.h.store.Pool().QueryRow(t.Context(), `select exists(select from processed_events where source='api' and event_id=$1)`, loserEvent).Scan(&spent); err != nil || spent {
		t.Fatalf("the losing fact marked itself spent: %t, %v", spent, err)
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
	assertReceipt := func(revision int64) {
		t.Helper()
		if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			b, found, err := records.SubWorkflowOf(ctx, tx, child)
			if err != nil {
				return err
			}
			if !found || !b.ReportCurrent || b.ReportRevision != revision || b.ReportedGeneration != generation || b.ReportedVersion != version ||
				len(b.ReportedHeads)+len(b.ReportedTasks)+len(b.ReportedNested) != 0 {
				t.Fatalf("empty report receipt = %+v, want current revision %d of generation %d version %d with no heads, steps or nested receipts", b, revision, generation, version)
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
		assertReceipt(1)
	}

	req.Heads = []SubWorkflowReportHead{{Repo: "acme/widgets", Head: strings.Repeat("a", 40)}}
	answer := h.requestUnsettled(http.MethodPost, route, req, nil)
	if answer.Code != http.StatusConflict || !strings.Contains(answer.Body.String(), `"code":"PARTS_NOT_JOINED"`) {
		t.Fatalf("empty plan report with an unrelated head = %d %s, want PARTS_NOT_JOINED", answer.Code, answer.Body)
	}
	assertReceipt(1)

	if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		changed, err := record.SetSubWorkflowPartsOnly(ctx, tx, child, false)
		if err != nil {
			return err
		}
		if !changed {
			t.Fatal("the child's merge context did not change")
		}
		invalidated, err := records.InvalidateSubWorkflowReport(ctx, tx, child)
		if err == nil && !invalidated {
			t.Fatal("the old report was not invalidated")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	req.Heads = nil
	answer = h.requestUnsettled(http.MethodPost, route, req, nil)
	var got SubWorkflowReportResponse
	decodeInto(t, answer, &got)
	if answer.Code != http.StatusOK || got != (SubWorkflowReportResponse{Taken: true}) {
		t.Fatalf("identical empty report after changing the merge context = %d %s, want a new receipt", answer.Code, answer.Body)
	}
	assertReceipt(3)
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
