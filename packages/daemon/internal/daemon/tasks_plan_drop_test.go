package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestRegisterPlanKeepsWaitingTaskWithWork(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	const a = ":::plan_task{#a role=\"tester\"}\nCheck the prerequisite.\n:::\n\n"
	const b = ":::plan_task{#b role=\"implementer\" merges=\"false\"}\nProduce b.\n:::\n\n"
	dependency := "dispatch://" + r.key + "/artifact/plan-md#b-a"
	waitingB := ":::plan_task{#b needs=\"" + dependency + "\" merges=\"false\" role=\"implementer\"}\nProduce b.\n:::\n\n"
	c := ":::plan_task{#c needs=\"" + dependency + "\" role=\"tester\"}\nCheck after a.\n:::\n\n"
	artifact := r.document("plan.md", a+b+c)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register first plan: %d %s", status, body)
	}
	approveTypedPlan(r)
	agent, start := takeTypedPlanTask(r, "b")
	branch := claim.IssueBranch(r.key)
	head := r.repo.Commit(t, branch, map[string]string{"b.txt": "unmerged work of b\n"}, "produce b")
	var pull struct{ Number int }
	r.hub("b", http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
		"title": r.key + ": b", "head": branch, "base": "main", "body": "Dispatch: " + r.key,
	}, http.StatusCreated, &pull)
	if pull.Number == 0 || r.openPullOf(branch) != pull.Number {
		t.Fatalf("fixture did not open the pull request for %s: %+v", branch, pull)
	}
	result := report.ResultPullRequest{Repository: liveRepo, Number: pull.Number}
	receipt := submitTypedPlanReport(t, client, agent, start, report.Facts{Summary: "Produced b.", Commit: head, PullRequest: &result})

	updateTypedPlan(r, artifact, 2, a+waitingB+c, http.StatusOK)
	before := readTypedPlan(t, client, r.key)
	bSlot := typedPlanSlot(t, before, "b")
	if before.Plan == nil || before.Plan.Version == nil || *before.Plan.Version != 2 || bSlot.Ready || bSlot.Attempt != start.Run {
		t.Fatalf("version 2 did not keep b's reported work while a was unfinished: plan %+v, slot %+v", before.Plan, bSlot)
	}
	wantEvidence := func(view dispatch.WorkflowSnapshot) {
		t.Helper()
		attempt, found := taskAttemptOf(view, start.Run)
		if !found || attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != head ||
			attempt.Report.PullRequest == nil || *attempt.Report.PullRequest != result || r.repo.Head(t, branch) != head ||
			r.openPullOf(branch) != pull.Number {
			t.Fatalf("b's original attempt, committed work and open pull request were not retained: %+v", attempt)
		}
	}
	wantEvidence(before)
	if untouched := typedPlanSlot(t, before, "c"); untouched.Attempt != "" || untouched.Ready {
		t.Fatalf("c already started without its prerequisite: %+v", untouched)
	}
	pulls := r.repo.PullRequests()

	body := updateTypedPlan(r, artifact, 3, a+c, http.StatusConflict)
	var refusal api.PlanRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil || refusal.Code != "PLAN_REFUSED" ||
		!strings.Contains(body, "task b still holds unmerged work at "+head) || !strings.Contains(body, "verified remote archive") {
		t.Fatalf("removing b did not identify its unmerged revision and required archive: %s (%v)", body, err)
	}
	afterRefusal := readTypedPlan(t, client, r.key)
	if !reflect.DeepEqual(afterRefusal.Plan, before.Plan) || !slices.Equal(r.repo.PullRequests(), pulls) {
		t.Fatalf("the refusal changed the selected plan or pull requests: plan %+v, expected %+v", afterRefusal.Plan, before.Plan)
	}
	wantEvidence(afterRefusal)

	updateTypedPlan(r, artifact, 4, a+waitingB, http.StatusOK)
	afterRemoval := readTypedPlan(t, client, r.key)
	if afterRemoval.Plan == nil || afterRemoval.Plan.Version == nil || *afterRemoval.Plan.Version != 4 ||
		len(afterRemoval.Plan.Tasks) != 2 || slices.ContainsFunc(afterRemoval.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "c" }) {
		t.Fatalf("version 4 did not remove the never-started c: %+v", afterRemoval.Plan)
	}
	wantEvidence(afterRemoval)
}
