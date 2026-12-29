package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRegisterPlanKeepsWaitingTaskWithWork(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	const a = ":::plan_task{#a role=\"tester\"}\nCheck the prerequisite.\n:::\n\n"
	const b = ":::plan_task{#b role=\"implementer\" agent=\"waiting-implementation\" merges=\"false\"}\nProduce B.\n:::\n\n"
	ref := "dispatch://" + r.key + "/artifact/plan-md#b-a"
	waitingB := fmt.Sprintf(":::plan_task{#b role=\"implementer\" agent=\"waiting-implementation\" merges=\"false\" needs=%q}\nProduce B.\n:::\n\n", ref)
	c := fmt.Sprintf(":::plan_task{#c role=\"tester\" needs=%q}\nCheck after A.\n:::\n", ref)

	artifact := r.document("plan.md", a+b+c)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the first plan: %d %s", status, body)
	}
	first := readTypedPlan(t, client, r.key)
	if first.Plan == nil || first.Plan.Version == nil || *first.Plan.Version != 1 {
		t.Fatalf("first selection did not select version 1: %+v", first.Plan)
	}
	original := typedPlanSlot(t, first, "b")
	approveTypedPlan(r)
	base := r.repo.Head(t, "main")
	token, err := claim.AgentToken(r.project, r.key, "waiting-implementation")
	if err != nil {
		t.Fatal(err)
	}
	worker := r.launched(token, r.key, claim.RoleImplementer, false)
	prompt := worker.receive()
	opening, identity, found := strings.Cut(prompt.Message, "\n\nTask report identity: ")
	var start reportTaskIdentity
	if err := json.Unmarshal([]byte(identity), &start); err != nil || !found ||
		!strings.HasPrefix(opening, "Work on task "+original.Key+" of "+r.key+" as implementer.") ||
		start.Run == "" || start.Launch == 0 || start.BindingID == "" || start.BindingID != prompt.DeliveryID ||
		start.ReportWriteRoute != report.DurableWriteRoute {
		t.Fatalf("B's delivery did not identify its durable launch: %+v (%v)", prompt, err)
	}
	worker.startTurn(prompt)
	started := readTypedPlan(t, client, r.key)
	if slot := typedPlanSlot(t, started, "b"); slot.Attempt != start.Run {
		t.Fatalf("B's delivery named attempt %s, selected slot %+v", start.Run, slot)
	}
	saved, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, original.Key, start.Run)
	if err != nil || !found || saved.BindingID != start.BindingID || saved.Launch != start.Launch ||
		saved.Claim != token || saved.Session != worker.session || saved.ProcessLocator == nil {
		t.Fatalf("B's delivery did not match its saved launch: %+v, found=%t (%v)", saved, found, err)
	}
	branch := claim.IssueBranch(r.key)
	head := r.repo.Commit(t, branch, map[string]string{"b.txt": "unmerged work of B\n"}, "produce B")
	_, number := attestationPull(r, branch, head, base)
	var opened struct {
		ID int64 `json:"id"`
	}
	r.hub("b", http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), nil, http.StatusOK, &opened)
	if opened.ID <= 0 {
		t.Fatalf("B's pull request %d has no provider identity", number)
	}
	pull := report.ResultPullRequest{Repository: liveRepo, Number: number, RepositoryID: attestationRepositoryID, PullID: opened.ID}
	receipt := submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Produced B.", Commit: head, Verdict: "pass", Body: "{}", PullRequest: &pull})
	if receipt.ID == "" || receipt.Status != report.Accepted {
		t.Fatalf("B's launch did not record its report: %+v", receipt)
	}

	assertHeldWork := func(view dispatch.WorkflowSnapshot, version int) {
		t.Helper()
		if view.Plan == nil || view.Plan.ID != first.Plan.ID || view.Plan.Generation != first.Plan.Generation ||
			view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact || view.Plan.Version == nil || *view.Plan.Version != version {
			t.Fatalf("after the edit, selected plan = %+v, want version %d of %s in generation %d", view.Plan, version, artifact, first.Plan.Generation)
		}
		if i := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "b" }); i < 0 ||
			view.Plan.Tasks[i].BlockID != original.Key || !slices.Equal(view.Plan.Tasks[i].Needs, []string{"a"}) {
			t.Fatalf("version %d did not keep B behind A at %s: %+v", version, original.Key, view.Plan.Tasks)
		}
		slot := typedPlanSlot(t, view, "b")
		if slot.Key != original.Key || slot.Attempt != start.Run || slot.Ready || slot.LaunchReady || slot.Cancelled {
			t.Fatalf("version %d lost B's original custody while B waits on A: %+v", version, slot)
		}
		attempt := attestationAttempt(t, view, start.Run)
		if !attempt.Current || attempt.Delivered || attempt.PlanVersion != 1 || attempt.TaskKey != original.Key ||
			attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != head ||
			attempt.Report.PullRequest == nil || *attempt.Report.PullRequest != pull {
			t.Fatalf("version %d did not keep B's original unmerged report: %+v", version, attempt)
		}
		if !slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
			return p.Repository == liveRepo && p.Number == number && p.Head == head && p.State == "open" &&
				p.RepositoryID == pull.RepositoryID && p.PullID == pull.PullID
		}) {
			t.Fatalf("version %d lost B's open pull request at %s: %+v", version, head, view.PullRequests)
		}
		if got := r.repo.Head(t, branch); got != head || r.openPullOf(branch) != number {
			t.Fatalf("version %d changed B's Git branch or open pull request: head %s, pulls %+v", version, got, r.repo.PullRequests())
		}
	}

	updateTypedPlan(r, artifact, 2, a+waitingB+c, http.StatusOK)
	var before dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to publish the current check set for B at "+head, func() bool {
		before = readTypedPlan(t, client, r.key)
		return slices.ContainsFunc(before.Checks, func(set dispatch.WorkflowCheckSet) bool {
			return set.Repository == pull.Repository && set.Head == head && set.Current && set.Serial > 0
		})
	})
	assertHeldWork(before, 2)
	neverStarted := typedPlanSlot(t, before, "c")
	if neverStarted.Ready || neverStarted.LaunchReady || neverStarted.Attempt != "" {
		t.Fatalf("C took work before its prerequisite: %+v", neverStarted)
	}
	pulls := r.repo.PullRequests()

	retainingB := r.upload("plan.md", a+waitingB, r.live(artifact).Token)
	if retainingB.id != artifact || retainingB.version != 3 {
		t.Fatalf("upload the edit that keeps B and removes C: got %+v, want version 3 of %s", retainingB, artifact)
	}
	refused := updateTypedPlan(r, artifact, 4, a+c, http.StatusConflict)
	var refusal api.PlanRefusal
	if err := json.Unmarshal([]byte(refused), &refusal); err != nil || refusal.Code != "PLAN_REFUSED" ||
		len(refusal.Reasons) != 1 || !strings.Contains(refusal.Reasons[0].Reason, "task b still holds unmerged work at "+head) ||
		!strings.Contains(refusal.Reasons[0].Reason, "verified remote archive") {
		t.Fatalf("omitting waiting work did not name B's exact unmerged revision and required archive: %s (%v)", refused, err)
	}
	afterRefusal := readTypedPlan(t, client, r.key)
	assertHeldWork(afterRefusal, 2)
	if !reflect.DeepEqual(before.Plan, afterRefusal.Plan) ||
		!reflect.DeepEqual(typedPlanSlot(t, before, "b"), typedPlanSlot(t, afterRefusal, "b")) ||
		!reflect.DeepEqual(neverStarted, typedPlanSlot(t, afterRefusal, "c")) || !slices.Equal(pulls, r.repo.PullRequests()) {
		t.Fatalf("refusing the omission changed selected work, custody, or pull requests: before %+v, after %+v", before, afterRefusal)
	}

	if status, body := r.registerPlan(artifact, retainingB.version); status != http.StatusOK {
		t.Fatalf("register version %d to remove C: %d %s", retainingB.version, status, body)
	}
	afterRemoval := readTypedPlan(t, client, r.key)
	assertHeldWork(afterRemoval, retainingB.version)
	if len(afterRemoval.Plan.Tasks) != 2 || slices.ContainsFunc(afterRemoval.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "c" }) ||
		slices.ContainsFunc(afterRemoval.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.TaskKey == neverStarted.Key }) {
		t.Fatalf("version 3 did not remove C without taking it: plan %+v, attempts %+v", afterRemoval.Plan, afterRemoval.Attempts)
	}
}
