package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	ownRoleListed   = "test-provider/own-role-listed"
	ownRoleUnlisted = "test-provider/own-role-unlisted"
	ownRolePrompt   = "# Prober\n\nProbe the build for the regression the issue names."
	ownRoleTaskText = "Run the built output against the recorded regression inputs."
	ownRoleBranch   = "own-role-build"

	ownRoleProber claim.Role = "prober"
)

type ownRoleRun struct {
	name   string
	model  string
	reason string
}

// Each run selects its own plan on an issue of its own: the first plan defines prober with a listed model,
// the second gives prober a model the deployment does not list, and the third has no prober definition.
func TestOwnRoleEachSelectedPlanStartsItsProberOrTellsTheArchitectWhy(t *testing.T) {
	t.Parallel()
	for _, run := range []ownRoleRun{
		{name: "available", model: ownRoleListed},
		{name: "model unavailable", model: ownRoleUnlisted, reason: fmt.Sprintf("task role %q uses unavailable model %q", ownRoleProber, ownRoleUnlisted)},
		{name: "undefined", reason: fmt.Sprintf("task role %q is undefined for ", ownRoleProber)},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			ownRoleStory(t, run)
		})
	}
}

func ownRolePlanText(issue, model string, probers ...string) string {
	build := "dispatch://" + issue + "/artifact/plan-md#b-build"
	text := ":::plan_task{#build role=\"implementer\" merges=\"false\" workspace=\"worktree\"}\nBuild the change.\n:::\n"
	for _, id := range probers {
		text += fmt.Sprintf("\n:::plan_task{#%s role=%q needs=%q attests=%q}\n%s\n:::\n", id, ownRoleProber, build, build, ownRoleTaskText)
	}
	if model != "" {
		text = fmt.Sprintf(":::plan_role{#%s type=\"testing\" model=%q}\n%s\n:::\n\n", ownRoleProber, model, ownRolePrompt) + text
	}
	return text
}

func ownRoleStory(t *testing.T, run ownRoleRun) {
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		r.cfg.Models = []string{ownRoleListed}
		r.cfg.LaunchFailureLimit = 1
	})
	reason := run.reason
	if run.model == "" {
		reason += r.key
	}
	topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
	base := r.repo.Head(t, "main")

	artifact := r.document("plan.md", ownRolePlanText(r.key, run.model, "check"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register version %d = %d %s, want 200", 1, status, body)
	}
	view := readTypedPlan(t, client, r.key)
	ownRoleRequireSelected(t, view, artifact, 1, run.model, "check")
	requireTaskNotStarted(r, view, "check")
	if told, starts := ownRoleFailedLaunches(t, r, topic), taskRoleRuntimeStarts(r, ownRoleProber); len(told) != 0 || starts != 0 {
		t.Fatalf("selection alone told the architect %+v or started %d prober processes; availability is checked at launch", told, starts)
	}
	approveTypedPlan(r)

	work := takeAttestationTask(r, client, "build", claim.RoleImplementer, base, 0)
	requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "check")
	if starts := taskRoleRuntimeStarts(r, ownRoleProber); starts != 0 {
		t.Fatalf("the prober started %d processes before the implementer reported", starts)
	}
	head := r.repo.Commit(t, ownRoleBranch, map[string]string{"work.txt": "built change\n"}, "Build the change")
	facts := report.Facts{Summary: "The build produced the expected output.", Commit: head, Body: "{}"}
	if run.reason == "" {
		approveAttestationCheck(r)
		_, pull := attestationPull(r, ownRoleBranch, head, base)
		facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: pull}
		recordAttestationCheck(r, head, "pass")
		awaitAttestationCheck(r, client, head, "yes", "")
	}
	finished := work.submit(t, client, facts)
	work.worker.endTurn()

	if run.reason == "" {
		ownRoleProberRuns(t, r, client, finished)
		return
	}
	ownRoleProberRefused(t, r, client, finished, topic, reason)
	ownRoleLaterProberStarts(t, r, client, artifact, finished, topic)
}

// ownRoleRequireSelected reads the plan Dispatch selected: the exact version, a separate implementation
// task, and prober tasks that need and attest it, with the role definition of the run.
func ownRoleRequireSelected(t *testing.T, view dispatch.WorkflowSnapshot, artifact string, version int, model string, probers ...string) {
	t.Helper()
	if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact ||
		view.Plan.Version == nil || *view.Plan.Version != version || len(view.Plan.Tasks) != 1+len(probers) {
		t.Fatalf("Dispatch did not select version %d of %s with build and %v: %+v", version, artifact, probers, view.Plan)
	}
	tasks := map[string]dispatch.WorkflowTask{}
	for _, task := range view.Plan.Tasks {
		tasks[task.ID] = task
	}
	if build, found := tasks["build"]; !found || build.Role != string(claim.RoleImplementer) || len(build.Attests) != 0 {
		t.Fatalf("the selected plan lacks a separate implementation task: %+v", view.Plan.Tasks)
	}
	wantType, wantPrompt := "", ""
	if model != "" {
		wantType, wantPrompt = string(stepplan.TypeTesting), ownRolePrompt
	}
	for _, id := range probers {
		task, found := tasks[id]
		if !found || task.Role != string(ownRoleProber) || !slices.Equal(task.Needs, []string{"build"}) ||
			!slices.Equal(task.Attests, []string{"build"}) || task.Text != ownRoleTaskText {
			t.Fatalf("the selected prober task %s must need and attest build and hold its block text: %+v", id, task)
		}
		prompt := ""
		if task.RolePrompt != nil {
			prompt = *task.RolePrompt
		}
		if task.Type != wantType || task.Model != model || strings.TrimSpace(prompt) != wantPrompt {
			t.Fatalf("the selected prober task %s has type %q, model %q and prompt %q; want %q, %q and %q",
				id, task.Type, task.Model, prompt, wantType, model, wantPrompt)
		}
	}
}

// ownRoleLaunchProblems is the successful-launch assertion: it names each way in which the prober's attempt,
// its launch, its process and the task it received differ from a start with the plan's prompt and listed
// model after the implementer's accepted report. It names nothing when the prober started so.
func ownRoleLaunchProblems(r *tasksRig, view dispatch.WorkflowSnapshot, task, attemptID, message string, finished report.Receipt) []string {
	var problems []string
	attempt, found := taskAttemptOf(view, attemptID)
	if !found {
		return []string{"Dispatch holds no prober attempt " + attemptID}
	}
	if attempt.Definition.ID != task || attempt.Definition.Role != string(ownRoleProber) {
		problems = append(problems, fmt.Sprintf("attempt %s runs %+v, not the prober task", attemptID, attempt.Definition))
	}
	source, found := taskAttemptOf(view, finished.Run)
	if !found || source.Report == nil || source.Report.ID != finished.ID || source.Definition.ID != "build" {
		problems = append(problems, fmt.Sprintf("the implementer's attempt %s does not hold its accepted report %s", finished.Run, finished.ID))
	}
	if !slices.Equal(attempt.Inputs, []dispatch.WorkflowInput{{Attempt: finished.Run, Attests: true}}) {
		problems = append(problems, fmt.Sprintf("attempt %s attests to %+v, not the implementer's attempt %s", attemptID, attempt.Inputs, finished.Run))
	}
	if attempt.RoleType != string(stepplan.TypeTesting) {
		problems = append(problems, fmt.Sprintf("attempt %s records role type %q, not testing", attemptID, attempt.RoleType))
	}
	if len(attempt.Launches) != 1 || attempt.Launches[0].Session == "" || attempt.Launches[0].Retired ||
		attempt.Launches[0].RoleType != string(stepplan.TypeTesting) || attempt.Launches[0].Placement == nil ||
		attempt.Launches[0].Placement.Revision != finished.Commit {
		problems = append(problems, fmt.Sprintf("attempt %s has launches %+v, not one bound launch of type testing at %s", attemptID, attempt.Launches, finished.Commit))
	}
	saved, found, err := r.st.LatestTaskLaunch(r.t.Context(), r.key, attempt.TaskKey, attemptID)
	if err != nil || !found {
		problems = append(problems, fmt.Sprintf("the daemon saved no launch of attempt %s (%v)", attemptID, err))
	}
	var spawned []runtime.SpawnSpec
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == ownRoleProber {
			spawned = append(spawned, call.Spec)
		}
	}
	if len(spawned) != 1 {
		problems = append(problems, fmt.Sprintf("the runtime started %d prober processes, not one", len(spawned)))
	} else {
		spec := spawned[0]
		prompt, err := runtime.ComposePrompt(spec.Prompt)
		if spec.Model != ownRoleListed || err != nil || !strings.Contains(prompt, ownRolePrompt) ||
			spec.Env[runtime.RoleTypeVariable] != string(stepplan.TypeTesting) {
			problems = append(problems, fmt.Sprintf("the prober process has model %q, role type %q and prompt %q (%v); want %q, testing and the plan's prompt",
				spec.Model, spec.Env[runtime.RoleTypeVariable], prompt, err, ownRoleListed))
		}
		if found && (spec.Claim != saved.Claim || len(attempt.Launches) == 1 && attempt.Launches[0].Session != saved.Session) {
			problems = append(problems, fmt.Sprintf("the prober process runs claim %s, not the saved launch %+v of attempt %s", spec.Claim, saved, attemptID))
		}
	}
	wantReport := fmt.Sprintf("Input %s at %s: %s\nInput report %s (attempt %s, launch %d).\n",
		source.TaskKey, finished.Commit, finished.Summary, finished.ID, finished.Run, finished.Launch)
	if !strings.Contains(message, "Work on task "+attempt.TaskKey+" of "+r.key+" as "+string(ownRoleProber)+".") ||
		!strings.Contains(message, "### Task instructions\n\n"+ownRoleTaskText) || !strings.Contains(message, wantReport) {
		problems = append(problems, fmt.Sprintf("the prober's task lacks its block text or the implementer's exact report %q: %q", wantReport, message))
	}
	return problems
}

func ownRoleProberRuns(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, finished report.Receipt) {
	t.Helper()
	check := takeAttestationTask(r, client, "check", ownRoleProber, finished.Commit, 0)
	view := readTypedPlan(t, client, r.key)
	if problems := ownRoleLaunchProblems(r, view, "check", check.start.Run, check.message, finished); len(problems) != 0 {
		t.Fatalf("the prober did not start after the implementer with the plan's prompt and model:\n%s", strings.Join(problems, "\n"))
	}
	attempt := attestationAttempt(t, view, check.start.Run)
	if launch := attempt.Launches[0]; launch.Number != check.start.Launch || launch.Session != check.worker.session ||
		check.saved.Claim != check.worker.token {
		t.Fatalf("the launch Dispatch records %+v is not the one the prober received (%+v, session %s)", launch, check.start, check.worker.session)
	}
	receipt := check.submit(t, client, report.Facts{Summary: "The build passes the probe", Commit: finished.Commit, Verdict: "pass"})
	check.worker.endTurn()
	view = readTypedPlan(t, client, r.key)
	requireAttestationResult(t, view, "check", receipt)
	if checked := attestationAttempt(t, view, check.start.Run); checked.RoleType != string(stepplan.TypeTesting) ||
		len(checked.Launches) != 1 || checked.Launches[0].RoleType != string(stepplan.TypeTesting) {
		t.Fatalf("the settled prober attempt records type %q and launches %+v, want testing", checked.RoleType, checked.Launches)
	}
}

// ownRoleFailedLaunches reads the failed-launch notices the architect's listener accepted for the issue.
func ownRoleFailedLaunches(t *testing.T, r *tasksRig, topic string) []record.Notice {
	t.Helper()
	var told []record.Notice
	for _, message := range r.notices.acceptedOn(topic) {
		if message.Message != "worker-died on "+r.key {
			continue
		}
		var notice record.Notice
		if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil {
			t.Fatal(err)
		}
		told = append(told, notice)
	}
	return told
}

func ownRoleProberRefused(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, finished report.Receipt, topic, reason string) {
	t.Helper()
	var notice record.Notice
	testwait.Eventually(t, "the architect to receive the prober's failed launch", func() bool {
		if starts := taskRoleRuntimeStarts(r, ownRoleProber); starts != 0 {
			t.Fatalf("the refused prober started %d processes", starts)
		}
		told := ownRoleFailedLaunches(t, r, topic)
		if len(told) == 0 {
			return false
		}
		notice = told[0]
		return true
	})
	view := readTypedPlan(t, client, r.key)
	slot := typedPlanSlot(t, view, "check")
	attempt := attestationAttempt(t, view, slot.Attempt)
	requireAttestationInputs(t, view, attempt.ID, []dispatch.WorkflowInput{{Attempt: finished.Run, Attests: true}})
	launch, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, attempt.ID)
	if err != nil || !found {
		t.Fatalf("read the refused prober launch of attempt %s: found %t, %v", attempt.ID, found, err)
	}
	failed, found, err := r.st.ReadClaim(t.Context(), launch.Claim)
	if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseLaunchRefused ||
		!strings.Contains(failed.Failure, reason) || launch.TeamRun != slot.TeamRun {
		t.Fatalf("the refused prober launch %+v left claim %+v (found %t, %v); want the taking team's claim exhausted as launch_refused naming %q",
			launch, failed, found, err, reason)
	}
	if starts := taskRoleRuntimeStarts(r, ownRoleProber); starts != 0 || slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Session != ""
	}) {
		t.Fatalf("the refused prober started %d processes or bound a session: %+v", starts, attempt.Launches)
	}
	if notice.Role != ownRoleProber || notice.Reason != fmt.Sprintf("Task %s, attempt %s, launch %d.", slot.Key, attempt.ID, launch.Launch) ||
		notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notice.Failure.Detail, reason) {
		t.Fatalf("the architect received %+v with failure %+v; want the refusal of launch %d of attempt %s naming %q",
			notice, notice.Failure, launch.Launch, attempt.ID, reason)
	}
	if told := ownRoleFailedLaunches(t, r, topic); len(told) != 1 {
		t.Fatalf("the architect received %d failed-launch notices, want one: %+v", len(told), told)
	}
	if problems := ownRoleLaunchProblems(r, view, "check", attempt.ID, "", finished); len(problems) == 0 {
		t.Fatalf("the successful-launch assertion holds for the prober whose launch Legion refused for %q", reason)
	}
}

// ownRoleLaterProberStarts shows the daemon running after the refusal: the architect selects a plan whose
// prober has a listed model and which adds a later prober task, and that task starts on the same daemon.
func ownRoleLaterProberStarts(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, artifact string, finished report.Receipt, topic string) {
	t.Helper()
	person := func(method, path string, body any) (int, []byte) {
		t.Helper()
		return r.dispatchRequest(method, path, body, "X-Dispatch-User", "step-records")
	}
	publishRefusalPlan(r, person, artifact, 2, ownRolePlanText(r.key, ownRoleListed, "check", "recheck"))
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("register version %d = %d %s, want 200", 2, status, body)
	}
	ownRoleRequireSelected(t, readTypedPlan(t, client, r.key), artifact, 2, ownRoleListed, "check", "recheck")
	later := takeAttestationTask(r, client, "recheck", ownRoleProber, finished.Commit, 0)
	view := readTypedPlan(t, client, r.key)
	if problems := ownRoleLaunchProblems(r, view, "recheck", later.start.Run, later.message, finished); len(problems) != 0 {
		t.Fatalf("the later prober task did not start on the same daemon after the refusal:\n%s", strings.Join(problems, "\n"))
	}
	if told := ownRoleFailedLaunches(t, r, topic); len(told) != 1 {
		t.Fatalf("the later start told the architect of %d failed launches, want the one refusal: %+v", len(told), told)
	}
}
