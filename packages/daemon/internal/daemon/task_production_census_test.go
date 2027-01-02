package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestProductionCensusMergeWithoutCheck(t *testing.T) {
	t.Parallel()
	testProductionCensusRuntime(t, productionCensusCase{})
}

func TestProductionCensusOldRoleAddsNoCheck(t *testing.T) {
	t.Parallel()
	testProductionCensusRuntime(t, productionCensusCase{oldRole: true})
}

func TestProductionCensusPlannedTesterAndIndependentStart(t *testing.T) {
	t.Parallel()
	testProductionCensusRuntime(t, productionCensusCase{authoredRole: "tester", wantRole: claim.RoleTester, unrelated: true})
}

func TestProductionCensusOmittedRoleReviewer(t *testing.T) {
	t.Parallel()
	testProductionCensusRuntime(t, productionCensusCase{wantRole: claim.RoleReviewer})
}

func TestProductionCensusExplicitImplementer(t *testing.T) {
	t.Parallel()
	testProductionCensusRuntime(t, productionCensusCase{authoredRole: "implementer", wantRole: claim.RoleImplementer})
}

type productionCensusCase struct {
	authoredRole string
	wantRole     claim.Role
	oldRole      bool
	unrelated    bool
}

func testProductionCensusRuntime(t *testing.T, tc productionCensusCase) {
	t.Helper()
	r, client := newAttestationRig(t)
	if tc.oldRole {
		project := r.cfg.Projects[r.cfg.Project]
		project.ProductionCheck = claim.RoleTester
		r.cfg.Projects[r.cfg.Project] = project
		r.restartAttestation()
	}
	base := r.repo.Head(t, "main")
	branch := claim.IssueBranch(r.key)
	provider := attestationProvider(r)
	fence := uuid.NewString()
	var predecessors []string
	if err := provider.QueryRow(t.Context(), `select public.begin_named_merge_activation($1)::text[]`, fence).Scan(&predecessors); err != nil || predecessors == nil || len(predecessors) != 0 {
		t.Fatalf("named merge activation found predecessor Dispatch servers %v (%v)", predecessors, err)
	}
	var activated bool
	if err := provider.QueryRow(t.Context(), `select public.finish_named_merge_activation($1, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate named merge tasks on scratch Dispatch = %t (%v)", activated, err)
	}
	if tc.wantRole != "" {
		r.dispatch.acceptProofsAt(r.dispatch.base)
	}
	if _, err := provider.Exec(t.Context(), `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())
		on conflict (repo) do update set default_branch = excluded.default_branch, base_sha = excluded.base_sha`, liveRepo, base); err != nil {
		t.Fatal(err)
	}
	refs := "dispatch://" + r.key + "/artifact/"
	planRef := refs + "plan-md#b-"
	plan := fmt.Sprintf(`:::plan_task{#work role="implementer"}
Implement the change.
:::

:::plan_task{#review role="reviewer" needs=%[1]q attests=%[1]q}
Review the work independently.
:::

:::plan_task{#deliver role="merger" merge_of="work" needs=%[2]q}
Deliver the reviewed change.
:::
`, planRef+"work", planRef+"review")
	wantTasks := []string{"work", "review", "deliver"}
	if tc.wantRole != "" {
		addProductionCensusVerification(t, r)
		role := ""
		if tc.authoredRole != "" {
			role = fmt.Sprintf(" role=%q", tc.authoredRole)
		}
		plan += fmt.Sprintf("\n:::plan_task{#verify%s agent=\"production-checker\" needs=%q check=%q workspace=\"worktree\"}\nCheck the protected delivery.\n:::\n", role, planRef+"deliver", refs+"verification-md#b-production")
		wantTasks = append(wantTasks, "verify")
	}
	if tc.unrelated {
		plan += fmt.Sprintf(`
:::plan_task{#notes role="reviewer" agent="notes"}
Prepare independent notes.
:::

:::plan_task{#followup role="reviewer" agent="followup" needs=%q}
Use the independent notes.
:::
`, planRef+"notes")
		wantTasks = append(wantTasks, "notes", "followup")
	}
	artifact := r.document("plan.md", plan)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the runtime plan = %d %s", status, body)
	}
	approveTypedPlan(r)
	work := takeProductionCensusSetupTask(t, r, client, "work", claim.RoleImplementer)
	if work.placement.Workspace != "issue" || work.placement.PullRequest != 0 {
		t.Fatalf("the producer must start in its own issue workspace before opening the pull: %+v", work.placement)
	}
	var notes attestationTask
	if tc.unrelated {
		notes = takeProductionCensusSetupTask(t, r, client, "notes", claim.RoleReviewer)
	}
	head := r.repo.Commit(t, branch, map[string]string{"delivered.txt": "work\n"}, "Deliver the work")
	_, number := attestationPull(r, branch, head, base)
	var pullID int64
	if err := provider.QueryRow(t.Context(), `select pull_request_id from pull_request_heads where repo=$1 and number=$2`, liveRepo, number).Scan(&pullID); err != nil {
		t.Fatal(err)
	}
	pullResult := &report.ResultPullRequest{Repository: liveRepo, Number: number, RepositoryID: attestationRepositoryID, PullID: pullID}
	work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: head, Body: "{}", PullRequest: pullResult})
	work.worker.endTurn()
	requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "deliver")
	review := takeProductionCensusSetupTask(t, r, client, "review", claim.RoleReviewer)
	if review.placement.Revision != head || review.placement.PullRequest != number {
		t.Fatalf("the independent reviewer did not start on pull #%d at %s: %+v", number, head, review.placement)
	}
	review.submit(t, client, report.Facts{Summary: "Reviewed the change independently.", Commit: head, Verdict: "pass", Body: "{}"})
	review.worker.endTurn()
	merger := takeAttestationTask(r, client, "deliver", claim.RoleMerger, head, number)
	before := readTypedPlan(t, client, r.key)
	productionCensusPlan(t, before, artifact, wantTasks)
	planned := []attestationTask{work, review, merger}
	if tc.unrelated {
		planned = append(planned, notes)
		requireTaskNotStarted(r, before, "followup")
	}
	if tc.wantRole != "" {
		requireTaskNotStarted(r, before, "verify")
		blocked := typedPlanSlot(t, before, "verify")
		if grant, err := client.TakeTask(t.Context(), r.key, blocked.Key, dispatch.TaskTake{
			TeamRun: work.saved.TeamRun, RequestID: uuid.NewString(), ReadinessRevision: max(1, blocked.ReadinessRevision),
		}); err == nil || grant.Attempt != "" {
			t.Fatalf("the checker took an attempt before the protected merge: %+v (%v)", grant, err)
		}
	}
	productionCensusStarts(t, r, planned, 0)

	merge := mergeAttestationInput(r, "main", branch)
	if merge == head || !r.ancestor(head, merge) {
		t.Fatalf("the protected revision %s must be distinct from and contain pull head %s", merge, head)
	}
	event := productionCensusMergeEvent(t, r, number, pullID, branch, head, base, merge)
	checks := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig}
	replayProductionCensusEvent(t, checks, event)
	pullResult.MergeCommit = merge
	merger.submit(t, client, report.Facts{Summary: "Delivered the reviewed change.", Commit: head, PullRequest: pullResult})
	merger.worker.endTurn()
	if tc.wantRole == "" {
		awaitProductionCensusClose(t, r, client)
		replayProductionCensusEvent(t, checks, event)
		r.d.stop()
		rebindHeldPorts(t, &r.cfg)
		r.boot()
		replayProductionCensusEvent(t, checks, event)
		productionCensusPlan(t, readTypedPlan(t, client, r.key), artifact, wantTasks)
		productionCensusStarts(t, r, planned, 0)
		requireProductionCensusOneClose(t, checks)
		return
	}

	verify := takeAttestationTask(r, client, "verify", tc.wantRole, merge, 0)
	planned = append(planned, verify)
	if verify.worker.token == work.worker.token || verify.worker.token == review.worker.token || verify.worker.token == merger.worker.token {
		t.Fatalf("the assigned checker reused the earlier worker %s", verify.worker.token)
	}
	launch := lastLaunch(t, r.rt, verify.worker.token)
	if launch.ReviewHead != merge || !launch.ReviewCheckoutOnly {
		t.Fatalf("check launch requested checkout %s, checkout-only=%t, want %s", launch.ReviewHead, launch.ReviewCheckoutOnly, merge)
	}
	checkProductionCensusCheckout(t, r, launch, merge)
	facts := report.Facts{Summary: "Checked the protected change.", Verdict: "pass", Body: "{}"}
	receipt, err := verify.send(t, client, facts)
	if err != nil || receipt.ID == "" || receipt.Status != report.Accepted || receipt.Commit != merge || receipt.PullRequest != nil ||
		!receipt.ForLaunch(r.key, verify.start.Run, verify.start.Launch, verify.worker.session) {
		t.Fatalf("checker report was not accepted at %s under its own launch: %+v (%v)", merge, receipt, err)
	}
	verify.worker.endTurn()
	waiting := func() {
		t.Helper()
		view := readTypedPlan(t, client, r.key)
		attempt := attestationAttempt(t, view, verify.start.Run)
		if !view.Open || attempt.Decision != string(report.TaskWaiting) || attempt.PassStands || attempt.Report == nil || attempt.Report.ID != receipt.ID || len(attempt.Launches) != 1 {
			t.Fatalf("the original check must wait for its result on the open issue: %+v", attempt)
		}
		productionCensusPlan(t, view, artifact, wantTasks)
	}
	waiting()
	if tc.unrelated {
		notes.submit(t, client, report.Facts{Summary: "Prepared the unrelated notes.", Commit: base, Verdict: "pass", Body: "{}"})
		notes.worker.endTurn()
		followup := takeProductionCensusSetupTask(t, r, client, "followup", claim.RoleReviewer)
		planned = append(planned, followup)
		waiting()
		followup.submit(t, client, report.Facts{Summary: "Reviewed the independent notes.", Commit: base, Verdict: "pass", Body: "{}"})
		followup.worker.endTurn()
	}
	wantTesters := 0
	if tc.wantRole == claim.RoleTester {
		wantTesters = 1
	}
	productionCensusStarts(t, r, planned, wantTesters)
	replayProductionCensusEvent(t, checks, event)
	r.restartAttestation()
	replayProductionCensusEvent(t, checks, event)
	waiting()
	productionCensusStarts(t, r, planned, wantTesters)

	result := recordProductionCensusPass(t, r, verify.worker.session, merge)
	resultEvent := productionResultEvent(t, checks, result)
	replayProductionCensusEvent(t, checks, resultEvent)
	awaitProductionCensusClose(t, r, client)
	replayProductionCensusEvent(t, checks, resultEvent)
	replayProductionCensusEvent(t, checks, event)
	final := readTypedPlan(t, client, r.key)
	attempt := attestationAttempt(t, final, verify.start.Run)
	if final.Open || attempt.Decision != string(report.TaskPass) || !attempt.PassStands ||
		attempt.Report == nil || attempt.Report.ID != receipt.ID || attempt.Report.Commit != merge ||
		!attempt.Report.ForLaunch(r.key, verify.start.Run, verify.start.Launch, verify.worker.session) ||
		len(attempt.Launches) != 1 || attempt.Launches[0].Placement == nil || *attempt.Launches[0].Placement != verify.placement {
		t.Fatalf("the assigned pass %s must settle receipt %s once at %s: %+v", result, receipt.ID, merge, attempt)
	}
	productionCensusPlan(t, final, artifact, wantTasks)
	productionCensusStarts(t, r, planned, wantTesters)
	requireProductionCensusOneClose(t, checks)
	t.Logf("result %s by %s settled receipt %s at %s and Dispatch recorded one close", result, verify.worker.session, receipt.ID, merge)
}

func takeProductionCensusSetupTask(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, id string, role claim.Role) attestationTask {
	t.Helper()
	view := awaitStandaloneLaunch(r, client, id)
	attempt := attestationAttempt(t, view, typedPlanSlot(t, view, id).Attempt)
	if len(attempt.Launches) != 1 || attempt.Launches[0].Placement == nil {
		t.Fatalf("task %s must have one confirmed placement: %+v", id, attempt)
	}
	confirmed := attempt.Launches[0]
	t.Logf("task %s session=%s route=%s placement=%+v", id, confirmed.Session, confirmed.ReportWriteRoute, *confirmed.Placement)
	return takeAttestationTask(r, client, id, role, confirmed.Placement.Revision, confirmed.Placement.PullRequest)
}

func addProductionCensusVerification(t *testing.T, r *tasksRig) {
	t.Helper()
	spec := r.specs[r.key]
	draft := r.upload("spec.md", ":::requirement{#outcome}\nThe delivery contains the change.\n:::\n", r.live(spec).Token)
	if draft.id != spec || draft.version != 2 {
		t.Fatalf("the check's requirement did not amend the primary spec: %+v", draft)
	}
	verification := r.document("verification.md", fmt.Sprintf(`:::check{#production when="after_merge" serves=%q surface="cli" run="test the delivery" negative_control="Removing the delivery marker fails."}
The protected delivery contains the change.
:::
`, "dispatch://"+r.key+"/spec#b-outcome"))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func recordProductionCensusPass(t *testing.T, r *tasksRig, worker, merge string) string {
	t.Helper()
	signed := &provenSessionsRun{stepRecordsRig: r.stepRecordsRig}
	status, answer := signed.provenAs(worker, http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]any{
		"actor": map[string]string{"kind": "session", "id": worker},
		"check": "production", "verdict": "pass", "commit": merge, "surface": "cli",
		"run": "test the delivery", "observed": "The checked-out protected revision contains delivered.txt.",
		"negative_control": "The earlier base revision has no delivered.txt.",
	})
	if status != http.StatusCreated {
		t.Fatalf("record the assigned production result at %s = %d %s", merge, status, answer)
	}
	var receipt struct {
		Result struct {
			ID      string `json:"id"`
			Block   string `json:"check_block_id"`
			Session string `json:"session"`
			Commit  string `json:"commit_sha"`
		} `json:"result"`
	}
	if err := json.Unmarshal(answer, &receipt); err != nil || receipt.Result.ID == "" ||
		receipt.Result.Block != "production" || receipt.Result.Session != worker || receipt.Result.Commit != merge {
		t.Fatalf("assigned result did not retain check, worker and tested revision: %s (%v)", answer, err)
	}
	return receipt.Result.ID
}

func awaitProductionCensusClose(t *testing.T, r *tasksRig, client *dispatch.HTTPClient) {
	t.Helper()
	testwait.Eventually(t, "the delivered issue to close on its checks", func() bool {
		var verified bool
		if err := r.st.Pool().QueryRow(t.Context(), `select closed_on_checks_at is not null from issues where key=$1`, r.key).Scan(&verified); err != nil {
			t.Fatal(err)
		}
		return verified && readTypedPlan(t, client, r.key).Status == "done"
	})
}

func requireProductionCensusOneClose(t *testing.T, checks *doneByChecksRig) {
	t.Helper()
	closes := 0
	_, _, err := checks.eventOf(checks.key, func(event doneByChecksEvent) bool {
		if event.Type == "issue.closed" {
			closes++
		}
		return false
	})
	if err != nil || closes != 1 {
		t.Fatalf("Dispatch recorded %d closes after replay, want one (%v)", closes, err)
	}
}

func checkProductionCensusCheckout(t *testing.T, r *tasksRig, launch runtime.SpawnSpec, merge string) {
	t.Helper()
	task := launch.TaskWorktree
	if task == nil {
		t.Fatal("the assigned check launched without a task worktree")
	}
	layout := fixturegit.NewIssueLayout(t, claim.IssueBranch(r.key), strings.ToLower(r.key))
	layout.Do(layout.Clone, "git", "fetch", "--quiet", r.repo.Dir(), "refs/heads/main:refs/remotes/origin/protected-delivery")
	run := workspace.NewRunnerIn(procgroup.NoReaper, fixturegit.Isolated(t, filepath.Join(layout.Root, "home")).Env,
		workspace.CommandTimeout, map[string]string{"git": fixturegit.CompiledGit(t), "jj": layout.JJ})
	checkout, err := workspace.ProvisionPodTaskAt(t.Context(), run, layout.Issue, launch.DefaultBranch, task.Name, task.Revision,
		workspace.GitOrigin{}, func(line string) { t.Log(line) })
	if err != nil {
		t.Fatalf("open the worker's assigned checkout: %v", err)
	}
	checked := layout.Do(checkout.Dir, "git", "rev-parse", "HEAD")
	if checkout.Dir == layout.Issue || checked != merge {
		t.Fatalf("the worker's task worktree %s checked out %s, want a separate copy at %s", checkout.Dir, checked, merge)
	}
	if got := layout.Do(checkout.Dir, "git", "show", "HEAD:delivered.txt"); got != "work" {
		t.Fatalf("the protected checkout contains %q in delivered.txt, want work", got)
	}
	t.Logf("%s launched as %s and its task worktree checked out %s", launch.Claim, launch.Role, checked)
}

func productionCensusPlan(t *testing.T, view dispatch.WorkflowSnapshot, artifact string, tasks []string) {
	t.Helper()
	if err := checkProductionCensusPlan(view, artifact, tasks); err != nil {
		t.Fatal(err)
	}
}

func checkProductionCensusPlan(view dispatch.WorkflowSnapshot, artifact string, tasks []string) error {
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact || view.Plan.Version == nil || *view.Plan.Version != 1 {
		return fmt.Errorf("selected plan changed from authored artifact %s version 1: %+v", artifact, view.Plan)
	}
	got := make([]string, 0, len(view.Plan.Tasks))
	for _, task := range view.Plan.Tasks {
		got = append(got, task.ID)
	}
	if !slices.Equal(got, tasks) {
		return fmt.Errorf("selected plan has tasks %v, want the authored tasks %v", got, tasks)
	}
	var slots []string
	for _, slot := range view.Tasks {
		if slot.Cancelled || slot.Role == string(claim.RoleRetro) && strings.HasPrefix(slot.Key, "generated/retro/") {
			continue
		}
		if slices.Contains(tasks, slot.ID) {
			slots = append(slots, slot.ID)
		} else if legacyProductionTask(slot.Key) || slot.Ready || slot.LaunchReady {
			return fmt.Errorf("unexpected task slot %s for %s outside the authored plan", slot.Key, slot.Role)
		}
	}
	if !slices.Equal(slices.Sorted(slices.Values(slots)), slices.Sorted(slices.Values(tasks))) {
		return fmt.Errorf("authored plan has slots %v, want %v", slots, tasks)
	}
	return nil
}

func productionCensusStarts(t *testing.T, r *tasksRig, planned []attestationTask, wantTesters int) {
	t.Helper()
	if err := checkProductionCensusStarts(r.key, r.rt.Calls(), planned, wantTesters); err != nil {
		t.Fatal(err)
	}
	for _, task := range planned {
		if task.worker.role != claim.RoleTester {
			continue
		}
		for len(task.worker.prompts) != 0 {
			prompt := <-task.worker.prompts
			if _, err := checkOpenedAt(prompt.Message); err == nil || strings.HasPrefix(prompt.Message, "Work on task ") {
				t.Fatalf("tester %s received further work after its assigned start (%s)", task.worker.token, prompt.DeliveryID)
			}
		}
	}
}

func checkProductionCensusStarts(issue string, calls []fake.Call, planned []attestationTask, wantTesters int) error {
	workers := make(map[claim.Token]attestationTask, len(planned))
	for _, task := range planned {
		workers[task.worker.token] = task
	}
	counts := make(map[claim.Token]int)
	plannedTesters, unassignedTesters := 0, 0
	var unassigned []claim.Token
	for _, call := range calls {
		spec := call.Spec
		if (call.Method != "Spawn" && call.Method != "Resume") || spec.Issue != issue ||
			spec.Role == claim.RoleArchitect || spec.Role == claim.RoleRetro {
			continue
		}
		task, assigned := workers[spec.Claim]
		assigned = assigned && task.saved.ProcessGeneration == spec.Generation && task.worker.role == spec.Role
		if !assigned {
			unassigned = append(unassigned, spec.Claim)
			if spec.Role == claim.RoleTester {
				unassignedTesters++
			}
			continue
		}
		counts[spec.Claim]++
		if spec.Role == claim.RoleTester {
			plannedTesters++
		}
	}
	if unassignedTesters != 0 || len(unassigned) != 0 {
		return fmt.Errorf("unassigned tester starts=%d, workers=%v", unassignedTesters, unassigned)
	}
	for _, task := range planned {
		if got := counts[task.worker.token]; got != 1 {
			return fmt.Errorf("assigned attempt %s on %s started %d processes, want 1", task.start.Run, task.worker.token, got)
		}
	}
	if plannedTesters != wantTesters {
		return fmt.Errorf("planned tester starts=%d, want %d", plannedTesters, wantTesters)
	}
	return nil
}

func TestProductionCensusRuntimeControls(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-8"
	start := func(token claim.Token, role claim.Role, generation uint64) fake.Call {
		return fake.Call{Method: "Spawn", Spec: runtime.SpawnSpec{Issue: issue, Role: role, Claim: token, Generation: generation}}
	}
	assigned := func(token claim.Token, role claim.Role, run string) attestationTask {
		return attestationTask{worker: &stepClaimant{token: token, role: role},
			saved: store.SavedTaskLaunch{ProcessGeneration: 1}, start: reportTaskIdentity{Run: run}}
	}
	tester := start("tester", claim.RoleTester, 1)
	followup := start("followup", claim.RoleImplementer, 1)
	planned := []attestationTask{assigned("tester", claim.RoleTester, "verify"), assigned("followup", claim.RoleImplementer, "unrelated")}
	if err := checkProductionCensusStarts(issue, []fake.Call{tester, followup}, planned, 1); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []struct {
		name, message string
		calls         []fake.Call
		planned       []attestationTask
		testers       int
	}{
		{"unplanned_tester", "unassigned tester starts=1, workers=[extra]", []fake.Call{tester, followup, start("extra", claim.RoleTester, 1)}, planned, 1},
		{"reused_tester", "unassigned tester starts=1, workers=[tester]", []fake.Call{tester, followup, start("tester", claim.RoleTester, 2)}, planned, 1},
		{"missing_assigned_start", "assigned attempt verify on tester started 0 processes, want 1", []fake.Call{followup}, planned, 1},
		{"held_unrelated", "assigned attempt unrelated on followup started 0 processes, want 1", []fake.Call{tester}, planned, 1},
		{"duplicated_assigned_start", "assigned attempt verify on tester started 2 processes, want 1", []fake.Call{tester, tester, followup}, planned, 1},
		{"early_launch", "unassigned tester starts=1, workers=[tester]", []fake.Call{tester}, nil, 0},
	} {
		t.Run(fault.name, func(t *testing.T) {
			err := checkProductionCensusStarts(issue, fault.calls, fault.planned, fault.testers)
			if err == nil || err.Error() != fault.message {
				t.Fatalf("planted fault gave %v, want %q", err, fault.message)
			}
			t.Log(err)
		})
	}
	t.Run("inserted_task", func(t *testing.T) {
		const artifact = "authored-plan"
		view := dispatch.WorkflowSnapshot{Issue: issue,
			Plan:  &dispatch.WorkflowPlan{ArtifactID: new(artifact), Version: new(1), Tasks: []dispatch.WorkflowTask{{ID: "work"}}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: "work"}},
		}
		if err := checkProductionCensusPlan(view, artifact, []string{"work"}); err != nil {
			t.Fatal(err)
		}
		view.Plan.Tasks = append(view.Plan.Tasks, dispatch.WorkflowTask{ID: "automatic-production", Role: "tester"})
		err := checkProductionCensusPlan(view, artifact, []string{"work"})
		const want = "selected plan has tasks [work automatic-production], want the authored tasks [work]"
		if err == nil || err.Error() != want {
			t.Fatalf("planted task gave %v, want %q", err, want)
		}
		t.Log(err)
		view.Plan.Tasks = view.Plan.Tasks[:1]
		view.Tasks = append(view.Tasks, dispatch.WorkflowTaskSlot{
			ID: "automatic-production", Key: "generated/production/1/work", Role: "tester",
		})
		err = checkProductionCensusPlan(view, artifact, []string{"work"})
		const wantSlot = "unexpected task slot generated/production/1/work for tester outside the authored plan"
		if err == nil || err.Error() != wantSlot {
			t.Fatalf("planted production slot gave %v, want %q", err, wantSlot)
		}
		t.Log(err)
	})
}

func replayProductionCensusEvent(t *testing.T, checks *doneByChecksRig, event doneByChecksEvent) {
	t.Helper()
	var stored []json.RawMessage
	if err := checks.personRead(fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", checks.key, event.ID), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 1 {
		t.Fatalf("read stored Dispatch event %d of %s: got %d events, want one", event.ID, checks.key, len(stored))
	}
	subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.%s", checks.cfg.Project, checks.key, event.Type)
	payload, err := json.Marshal(dispatchEnvelope(subject, event.ID, stored[0]))
	if err != nil {
		t.Fatal(err)
	}
	published, err := checks.js.Publish(t.Context(), subject, payload)
	if err != nil {
		t.Fatal(err)
	}
	dispatchHandled(t, checks.js, checks.cfg.Project, published.Sequence)
}

func productionCensusMergeEvent(t *testing.T, r *tasksRig, number int, pullID int64, branch, head, base, merge string) doneByChecksEvent {
	t.Helper()
	at := time.Now().UTC().Format(time.RFC3339Nano)
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number),
		"title": r.key + " joined inputs", "url": fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, number),
		"head_ref": branch, "head_sha": head, "head_repo": liveRepo, "base_ref": "main", "base_sha": base,
		"state": "closed", "merged": "true", "merged_at": at, "merge_commit_sha": merge, "updated_at": at,
		"pull_repository_id": strconv.FormatInt(attestationRepositoryID, 10), "pull_request_id": strconv.FormatInt(pullID, 10),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.publish(fmt.Sprintf("notifications.github.acme.widgets.pr.%d", number), "github", "merge", string(payload))
	checks := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig}
	return testwait.Until(t, "Dispatch to record the protected merge as a pull_request.finalized event", func() (doneByChecksEvent, bool) {
		event, found, err := checks.eventOf(r.key, func(event doneByChecksEvent) bool {
			var payload struct {
				Number    int    `json:"number"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			return event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &payload) == nil &&
				payload.Number == number && payload.Merge == merge && payload.Protected
		})
		if err != nil {
			t.Fatal(err)
		}
		return event, found
	})
}

func TestProductionCensusAllRolesOmitted(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	addProductionCensusVerification(t, r)
	before := readTypedPlan(t, client, r.key)
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#work}
Implement the change.
:::

:::plan_task{#deliver merge_of="work"}
Deliver the change.
:::

:::plan_task{#verify needs=%q check=%q}
Verify the delivery.
:::
`, "dispatch://"+r.key+"/artifact/plan-md#b-deliver", "dispatch://"+r.key+"/artifact/verification-md#b-production"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusConflict || refusalCode([]byte(body)) != "PLAN_REFUSED" ||
		!strings.Contains(body, "task deliver names merge_of without a task role") {
		t.Fatalf("the document with no named roles must be refused as a runnable plan: %d %s", status, body)
	}
	view := readTypedPlan(t, client, r.key)
	if !reflect.DeepEqual(view.Plan, before.Plan) || len(view.Tasks) != len(before.Tasks) {
		t.Fatalf("the roleless document acquired a task-form selection: before %+v, after %+v, slots %+v", before.Plan, view.Plan, view.Tasks)
	}
	productionCensusStarts(t, r, nil, 0)
}
