package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRepositoryImplementationKeepsItsAssignedCheckerAcrossPlanEdits(t *testing.T) {
	t.Parallel()
	for _, writer := range []string{"architect", "daemon-relay"} {
		t.Run(writer, func(t *testing.T) {
			t.Parallel()
			const role claim.Role = "package-builder"
			const model = "test-provider/listed"
			const missingAssignment = "Cannot launch task generate: no task checks generate. Add a task whose attests names generate."
			var reads atomic.Int32
			r, client := newObservedAttestationRig(t, func(r *tasksRig) {
				r.cfg.Models = []string{model}
				r.repo.Commit(t, "main", map[string]string{
					repositoryRolePath(role): "---\ntype: implementation\nmodel: " + model + "\n---\nGenerate the package.\n",
				}, "Define the package builder in the repository")
			}, func(req *http.Request) {
				if req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/contents/"+repositoryRolePath(role) {
					reads.Add(1)
				}
			})
			takeRefusalPlanGrant(r, client)
			direct := refusalPlanWriter(r)
			id := uuid.NewString()
			setup := map[string]any{"id": "setup", "role": "reviewer", "agent": "setup-reviewer", "merges": false}
			producer := map[string]any{"id": "generate", "role": string(role), "needs": []string{"setup"}, "workspace": "worktree"}
			checker := func(assigned bool) map[string]any {
				task := map[string]any{"id": "check", "role": "reviewer", "needs": []string{"generate"}, "merges": false}
				if assigned {
					task["attests"] = []string{"generate"}
				}
				return task
			}
			selectPlan := func(artifact string, version int, tasks ...map[string]any) (int, string) {
				t.Helper()
				if writer == "daemon-relay" {
					return r.registerPlan(artifact, version)
				}
				status, body := direct(http.MethodPut, "/api/v2/issues/"+r.key+"/plans/"+id,
					map[string]any{"source": "owner", "plan_group": "owner", "generation": 1,
						"artifact_id": artifact, "version": version, "tasks": tasks})
				return status, string(body)
			}
			root := "dispatch://" + r.key + "/artifact/plan-md#b-"
			work := fmt.Sprintf(`:::plan_task{#generate role="package-builder" needs=%q workspace="worktree"}
Generate the package.
:::

:::plan_task{#setup role="reviewer" agent="setup-reviewer" merges="false"}
Check the starting revision before generating the package.
:::
`, root+"setup")
			ref := root + "generate"
			planText := func(assigned bool) string {
				link := ""
				if assigned {
					link = fmt.Sprintf(" attests=%q", ref)
				}
				return work + fmt.Sprintf("\n:::plan_task{#check role=\"reviewer\" needs=%q merges=\"false\"%s}\nReview the generated package.\n:::\n", ref, link)
			}
			artifact := publishRefusalPlan(r, direct, "", 1, work)
			upload := func(version int, text string) {
				t.Helper()
				if got := publishRefusalPlan(r, direct, artifact, version, text); got != artifact {
					t.Fatalf("upload version %d returned artifact %s, want %s", version, got, artifact)
				}
			}
			beforeSelection := reads.Load()
			if status, body := selectPlan(artifact, 1, producer, setup); status != http.StatusOK {
				t.Fatalf("select the repository-defined role before work is due: HTTP %d %s", status, body)
			}
			initial := readTypedPlan(t, client, r.key)
			if initial.Plan == nil || initial.Plan.Version == nil || *initial.Plan.Version != 1 ||
				!slices.ContainsFunc(initial.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
					return task.ID == "generate" && task.Role == string(role) && task.Type == "" && len(task.Attests) == 0
				}) || reads.Load() != beforeSelection || taskRoleRuntimeStarts(r, role) != 0 {
				t.Fatalf("initial selection must leave the untyped role unresolved: plan %+v, file reads %d, process starts %d",
					initial.Plan, reads.Load(), taskRoleRuntimeStarts(r, role))
			}
			requireTaskNotStarted(r, initial, "generate")
			approveTypedPlan(r)
			base := r.repo.Head(t, "main")
			gate := takeAttestationTask(r, client, "setup", claim.RoleReviewer, "", 0)
			gate.submit(t, client, report.Facts{Summary: "The starting revision passes", Commit: base, Verdict: "pass", Body: `{}`})
			gate.worker.endTurn()
			database := attestationProvider(r)
			architect := r.worker(claim.RoleArchitect).session
			var noticeID string
			testwait.Eventually(t, "Dispatch to record the missing-assignment message for the architect", func() bool {
				if starts := taskRoleRuntimeStarts(r, role); starts != 0 {
					t.Fatalf("the unchecked repository task started %d processes", starts)
				}
				view := readTypedPlan(t, client, r.key)
				refusedAttempt := typedPlanSlot(t, view, "generate").Attempt
				if refusedAttempt == "" {
					return false
				}
				var notices, targets []string
				err := database.QueryRow(t.Context(), `
					select coalesce(array_agg(c.id::text), '{}'), coalesce(array_agg(m.target), '{}')
					from comments c join comment_mentions m on m.comment_id = c.id
					where c.issue_key = $1 and c.body = $2`, r.key, missingAssignment).Scan(&notices, &targets)
				if err != nil {
					t.Fatal(err)
				}
				if len(notices) == 0 {
					return false
				}
				if !slices.Equal(targets, []string{"session:" + architect}) || view.Plan == nil ||
					view.Plan.Version == nil || *view.Plan.Version != 1 {
					t.Fatalf("unchecked launch changed the plan or routed its notice to %v, want %s: %+v", targets, architect, view.Plan)
				}
				attempt := attestationAttempt(t, view, refusedAttempt)
				if attempt.Report != nil || slices.ContainsFunc(attempt.Launches, func(l dispatch.WorkflowLaunch) bool {
					return l.Session != ""
				}) {
					t.Fatalf("the refusal bound a process session or report for the unchecked task: %+v", attempt)
				}
				noticeID = notices[0]
				return true
			})
			status, body := direct(http.MethodGet, "/api/v2/messages/"+noticeID, nil)
			var notice struct {
				Target string `json:"target"`
				Body   string `json:"body"`
			}
			if status != http.StatusOK || json.Unmarshal(body, &notice) != nil ||
				notice.Target != "session:"+architect || notice.Body != missingAssignment {
				t.Fatalf("read the missing-assignment message as the plan holder's architect: HTTP %d %s", status, body)
			}

			upload(2, planText(true))
			if status, body := selectPlan(artifact, 2, producer, setup, checker(true)); status != http.StatusOK {
				t.Fatalf("select the correction with an assigned checker: HTTP %d %s", status, body)
			}
			worker := takeAttestationTask(r, client, "generate", role, base, 0)
			launch := lastLaunch(t, r.rt, worker.worker.token)
			view := readTypedPlan(t, client, r.key)
			if roleType := attestationAttempt(t, view, worker.start.Run).RoleType; roleType != "implementation" ||
				launch.Role != role || launch.Model != model || launch.RoleType != "implementation" ||
				reads.Load() == 0 || taskRoleRuntimeStarts(r, role) != 1 {
				t.Fatalf("the correction did not start one repository implementation: recorded type %q, launch %+v, file reads %d",
					roleType, launch, reads.Load())
			}
			requireTaskNotStarted(r, view, "check")

			requireRefusedEdit := func(version int, unchecked string, tasks ...map[string]any) {
				t.Helper()
				before := readTypedPlan(t, client, r.key)
				roleReads := reads.Load()
				producerStarts, extraStarts := taskRoleRuntimeStarts(r, role), taskRoleRuntimeStarts(r, claim.RoleImplementer)
				status, body := selectPlan(artifact, version, tasks...)
				wantStatus, wantCode := http.StatusBadRequest, "PLAN_INPUT"
				if writer == "daemon-relay" {
					wantStatus, wantCode = http.StatusConflict, "PLAN_REFUSED"
				}
				var refusal struct {
					Code  string `json:"code"`
					Error string `json:"error"`
				}
				reason := fmt.Sprintf("no task checks %s. Add a task whose attests names %s.", unchecked, unchecked)
				if status != wantStatus || json.Unmarshal([]byte(body), &refusal) != nil ||
					refusal.Code != wantCode || !strings.Contains(refusal.Error, reason) {
					t.Fatalf("select plan version %d with unchecked %s: HTTP %d %s, want %d %s naming the missing assignment",
						version, unchecked, status, body, wantStatus, wantCode)
				}
				after := readTypedPlan(t, client, r.key)
				if after.Plan == nil || after.Plan.Version == nil || *after.Plan.Version != 2 || !reflect.DeepEqual(before.Plan, after.Plan) ||
					!reflect.DeepEqual(attestationAttempt(t, before, worker.start.Run), attestationAttempt(t, after, worker.start.Run)) ||
					!reflect.DeepEqual(before.PullRequests, after.PullRequests) || reads.Load() != roleReads ||
					taskRoleRuntimeStarts(r, role) != producerStarts || taskRoleRuntimeStarts(r, claim.RoleImplementer) != extraStarts ||
					len(taskAttempts(after, "extra")) != 0 {
					t.Fatalf("refusing version %d changed the selected plan, producer attempt, bindings, role reads or process starts", version)
				}
			}
			upload(3, planText(true)+`
:::plan_task{#extra role="implementer" merges="false"}
Extend the generated package.
:::
`)
			extra := map[string]any{"id": "extra", "role": "implementer", "merges": false}
			requireRefusedEdit(3, "extra", producer, setup, checker(true), extra)
			upload(4, planText(false))
			requireRefusedEdit(4, "generate", producer, setup, checker(false))
			const branch = "package-output"
			head := r.repo.Commit(t, branch, map[string]string{"package.txt": "generated output\n"}, "Generate the package")
			_, pull := attestationPull(r, branch, head, base)
			receipt := worker.submit(t, client, report.Facts{
				Summary: "Generated the package", Commit: head,
				PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull},
			})
			worker.worker.endTurn()
			check := takeAttestationTask(r, client, "check", claim.RoleReviewer, head, pull)
			requireAttestationInputs(t, readTypedPlan(t, client, r.key), check.start.Run, []dispatch.WorkflowInput{{Attempt: receipt.Run, Attests: true}})
			requireRefusedEdit(4, "generate", producer, setup, checker(false))
			kept, err := client.RunReportReceipt(t.Context(), r.key, worker.start.Run, receipt.ID)
			if err != nil || !reflect.DeepEqual(kept, receipt) {
				t.Fatalf("the refused version changed the producer receipt: %+v (%v), want %+v", kept, err, receipt)
			}
		})
	}
}

func TestAssignedCheckerKeepsItsLaunchAfterARoleEdit(t *testing.T) {
	t.Parallel()
	const model = "test-provider/listed"
	reference := githubtest.GitRepository(t, "example-org", "checker-input", "main")
	base := reference.Commit(t, "main", map[string]string{
		repositoryRolePath("package-builder"): "---\ntype: implementation\nmodel: " + model + "\n---\nGenerate the package.\n",
	}, "Define the package builder in the repository")
	head := reference.Commit(t, "checking-input", map[string]string{"result.txt": "work to check\n"}, "Build the change")
	for _, row := range []struct {
		name       string
		attribute  string
		definition string
		role       claim.Role
	}{
		{name: "omitted", role: claim.RoleReviewer},
		{name: "reviewer", attribute: ` role="reviewer"`, role: claim.RoleReviewer},
		{name: "implementer", attribute: ` role="implementer"`, role: claim.RoleImplementer},
		{name: "plan-defined-implementation", attribute: ` role="plan-builder"`, role: "plan-builder",
			definition: ":::plan_role{#plan-builder type=\"implementation\" model=\"" + model + "\"}\nGenerate the package.\n:::\n\n"},
		{name: "repository-implementation", attribute: ` role="package-builder"`, role: "package-builder"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const agent = "assigned-checker"
			r, client := newObservedAttestationRig(t, func(r *tasksRig) {
				r.cfg.Models = []string{model}
				r.git.Run(r.repo.Dir(), "git", "fetch", "--quiet", reference.Dir(),
					"+refs/heads/main:refs/heads/main", "refs/heads/checking-input:refs/heads/checking-input")
			}, nil)
			takeRefusalPlanGrant(r, client)
			ref := "dispatch://" + r.key + "/artifact/plan-md#b-work"
			planText := func(attribute string) string {
				return row.definition + fmt.Sprintf(`:::plan_task{#work role="implementer" agent="writer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#check%s agent=%q needs=%[3]q attests=%[3]q merges="false"}
Check the change.
:::
`, attribute, agent, ref)
			}
			checkerDefinition := func(view dispatch.WorkflowSnapshot) dispatch.WorkflowTask {
				t.Helper()
				if view.Plan != nil {
					for _, task := range view.Plan.Tasks {
						if task.ID == "check" {
							return task
						}
					}
				}
				t.Fatalf("no selected checker: %+v", view.Plan)
				return dispatch.WorkflowTask{}
			}
			architect := refusalPlanWriter(r)
			doc := publishRefusalPlan(r, architect, "", 1, planText(row.attribute))
			if status, body := r.registerPlan(doc, 1); status != http.StatusOK {
				t.Fatalf("select the assigned checker: HTTP %d %s", status, body)
			}
			selected := checkerDefinition(readTypedPlan(t, client, r.key))
			if selected.Role != string(row.role) || selected.Agent != agent || !slices.Equal(selected.Attests, []string{"work"}) ||
				row.definition != "" && selected.Type != "implementation" {
				t.Fatalf("the selected checker lost its role, agent or assigned input: %+v", selected)
			}
			approveTypedPlan(r)
			work := takeAttestationTask(r, client, "work", claim.RoleImplementer, base, 0)
			produced := work.submit(t, client, report.Facts{Summary: "Built the change", Commit: head, Body: `{}`})
			work.worker.endTurn()
			check := takeAttestationTask(r, client, "check", row.role, head, 0)
			view := readTypedPlan(t, client, r.key)
			original := attestationAttempt(t, view, check.start.Run)
			requireAttestationInputs(t, view, original.ID, []dispatch.WorkflowInput{{Attempt: produced.Run, Attests: true}})
			if len(original.Launches) != 1 || original.Launches[0].Agent != agent ||
				lastLaunch(t, r.rt, check.worker.token).Role != row.role || original.Report != nil ||
				len(original.Independent) != 0 {
				t.Fatalf("the runtime or Dispatch used a different checker before its report: %+v", original)
			}

			if got := publishRefusalPlan(r, architect, doc, 2, planText(` role="tester"`)); got != doc {
				t.Fatalf("the role edit changed its document to %s, want %s", got, doc)
			}
			if status, body := r.registerPlan(doc, 2); status != http.StatusOK {
				t.Fatalf("select the role edit: HTTP %d %s", status, body)
			}
			edited := readTypedPlan(t, client, r.key)
			if edited.Plan == nil || edited.Plan.Version == nil || *edited.Plan.Version != 2 ||
				checkerDefinition(edited).Role != "tester" ||
				!reflect.DeepEqual(original, attestationAttempt(t, edited, original.ID)) {
				t.Fatalf("the role edit did not select version 2 while retaining the original checking launch: %+v", edited.Plan)
			}
			facts := report.Facts{Summary: "The change passes", Commit: head, Verdict: "pass"}
			if row.role == claim.RoleReviewer || row.role == claim.RoleImplementer {
				facts.Body = `{}`
			}
			pass := check.submit(t, client, facts)
			check.worker.endTurn()
			finished := readTypedPlan(t, client, r.key)
			requireAttestationResult(t, finished, "check", pass)
			checked := attestationAttempt(t, finished, original.ID)
			if checked.Definition.Role != string(row.role) || !slices.Equal(checked.Independent, []string{attestationAttempt(t, finished, produced.Run).TaskKey}) ||
				taskRoleRuntimeStarts(r, claim.RoleTester) != 0 {
				t.Fatalf("the original agent's pass did not count on the assigned work after the edit: %+v", checked)
			}
		})
	}
}

// Each case of a custom role runs an attestation rig (a daemon, a Dispatch server and workers), side by side.
// Eight such rigs together outlast a shard of daemon_test, so the cases run as three tests of at most three
// cases, each in a part of its own: the plan's roles, the repository's roles that launch, and the repository's
// roles that Legion refuses to launch.
func TestSelectedCustomPlanRolesAttestTheImplementation(t *testing.T) {
	t.Parallel()
	requireSelectedCustomRolesAttest(t, []customRoleCase{
		{name: "plan/available", role: "prober", planModel: customRoleListed},
		{name: "plan/model unavailable", role: "prober", planModel: customRoleUnlisted, reason: `uses unavailable model "` + customRoleUnlisted + `"`},
		{name: "plan/undefined", role: "prober", reason: "is undefined"},
	})
}

func TestSelectedCustomRepositoryRolesAttestTheImplementation(t *testing.T) {
	t.Parallel()
	requireSelectedCustomRolesAttest(t, []customRoleCase{
		{name: "repository/available", role: "checker", repoModel: customRoleListed},
		{name: "repository implementation attester", role: "checker", repoModel: customRoleListed, repoType: "implementation"},
	})
}

func TestSelectedCustomRepositoryRolesThatCannotLaunchAreRefused(t *testing.T) {
	t.Parallel()
	requireSelectedCustomRolesAttest(t, []customRoleCase{
		{name: "repository/undefined checker", role: "checker", repoModel: customRoleListed, removeRole: true, reason: "is undefined"},
		{name: "repository/model unavailable", role: "checker", repoModel: customRoleUnlisted, reason: `uses unavailable model "` + customRoleUnlisted + `"`},
		{name: "repository/undefined prober", role: "prober", repoModel: customRoleListed, reason: "is undefined"},
	})
}

const customRoleListed, customRoleUnlisted = "test-provider/listed", "test-provider/unlisted"

type customRoleCase struct {
	name       string
	role       claim.Role
	planModel  string
	repoModel  string
	repoType   string
	removeRole bool
	reason     string
}

func requireSelectedCustomRolesAttest(t *testing.T, cases []customRoleCase) {
	t.Helper()
	const listed = customRoleListed
	const checkerPrompt = "Check the implementation using the repository's procedure."
	const taskText = "Inspect the output of the build."
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
				r.cfg.Models = []string{listed}
				r.cfg.LaunchFailureLimit = 1
				if tc.repoModel != "" {
					body := fmt.Sprintf("---\ntype: %s\nmodel: %s\n---\n%s\n", cmp.Or(tc.repoType, "testing"), tc.repoModel, checkerPrompt)
					r.repo.Commit(t, "main", map[string]string{repositoryRolePath("checker"): body}, "Define the repository checker")
				}
				if tc.removeRole {
					dir := t.TempDir()
					r.git.Run(dir, "git", "clone", "--quiet", "--branch", "main", r.repo.Dir(), ".")
					r.git.Run(dir, "git", "rm", "--", repositoryRolePath(tc.role))
					r.git.Run(dir, "git", "commit", "--quiet", "-m", "Remove the repository checker")
					r.git.Run(dir, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
				}
			})
			base := r.repo.Head(t, "main")
			build := "dispatch://" + r.key + "/artifact/plan-md#b-build"
			markdown := fmt.Sprintf(`:::plan_task{#build role="implementer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#check role=%[1]q needs=%[2]q attests=%[2]q}
%[3]s
:::
`, tc.role, build, taskText)
			if tc.planModel != "" {
				markdown = fmt.Sprintf(":::plan_role{#prober type=\"testing\" model=%q}\n%s\n:::\n\n", tc.planModel, planProberPrompt) + markdown
			}
			artifact := r.document("plan.md", markdown)
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("select the %s plan = %d %s, want 200", tc.role, status, body)
			}
			view := readTypedPlan(t, client, r.key)
			if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != artifact ||
				view.Plan.Version == nil || *view.Plan.Version != 1 || len(view.Plan.Tasks) != 2 {
				t.Fatalf("Dispatch did not select the exact two-task plan: %+v", view.Plan)
			}
			index := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "check" })
			if index < 0 {
				t.Fatalf("the selected plan lacks check: %+v", view.Plan.Tasks)
			}
			definition := view.Plan.Tasks[index]
			if definition.Role != string(tc.role) || !slices.Equal(definition.Needs, []string{"build"}) ||
				!slices.Equal(definition.Attests, []string{"build"}) {
				t.Fatalf("the selected %s task must both need and attest build: %+v", tc.role, definition)
			}
			if build := slices.IndexFunc(view.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "build" }); build < 0 {
				t.Fatalf("the selected plan lacks build: %+v", view.Plan.Tasks)
			}
			requireTaskNotStarted(r, view, "check")
			approveTypedPlan(r)

			work := takeAttestationTask(r, client, "build", claim.RoleImplementer, base, 0)
			requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "check")
			head := r.repo.Commit(t, "checked-build", map[string]string{"work.txt": "built change\n"}, "Build the change")
			workFacts := report.Facts{Summary: "The build produced the expected output.", Commit: head, Body: "{}"}
			if tc.reason == "" && tc.repoType != "implementation" {
				approveAttestationCheck(r)
				_, pull := attestationPull(r, "checked-build", head, base)
				workFacts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: pull}
				recordAttestationCheck(r, head, "pass")
				awaitAttestationCheck(r, client, head, "yes", "")
			}
			finished := work.submit(t, client, workFacts)
			work.worker.endTurn()

			if tc.reason != "" {
				topic := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
				testwait.Eventually(t, "the architect to receive the failed launch", func() bool {
					for _, call := range r.rt.Calls() {
						if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == tc.role {
							t.Fatalf("refused role %s started process %s", tc.role, call.Spec.Claim)
						}
					}
					for _, message := range r.notices.acceptedOn(topic) {
						if message.Message != "worker-died on "+r.key {
							continue
						}
						var notice record.Notice
						if err := json.Unmarshal([]byte(message.Payload), &notice); err != nil {
							t.Fatal(err)
						}
						if notice.Role != tc.role || notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) ||
							!strings.Contains(notice.Failure.Detail, fmt.Sprintf("task role %q %s", tc.role, tc.reason)) {
							t.Fatalf("unexpected failed-launch notice: %+v with failure %+v", notice, notice.Failure)
						}
						return true
					}
					return false
				})
				view = readTypedPlan(t, client, r.key)
				requireAttestationInputs(t, view, typedPlanSlot(t, view, "check").Attempt, []dispatch.WorkflowInput{{Attempt: finished.Run, Attests: true}})
				return
			}

			check := takeAttestationTask(r, client, "check", tc.role, head, 0)
			view = readTypedPlan(t, client, r.key)
			requireAttestationInputs(t, view, check.start.Run, []dispatch.WorkflowInput{{Attempt: finished.Run, Attests: true}})
			attempt := attestationAttempt(t, view, check.start.Run)
			if roleType := cmp.Or(attempt.RoleType, attempt.Definition.Type); tc.repoType == "" && roleType != "testing" {
				t.Fatalf("recorded role type = %q for %s, want testing", roleType, tc.role)
			}
			launch := lastLaunch(t, r.rt, check.worker.token)
			prompt, err := runtime.ComposePrompt(launch.Prompt)
			wantPrompt := checkerPrompt
			if tc.planModel != "" {
				wantPrompt = planProberPrompt
				if got := launch.Env[runtime.RoleTypeVariable]; got != "testing" {
					t.Fatalf("runtime role type = %q for %s, want testing", got, tc.role)
				}
			}
			if launch.Model != listed || err != nil || !strings.Contains(prompt, wantPrompt) {
				t.Fatalf("%s model = %q and prompt = %q (%v), want %q and %q", tc.role, launch.Model, prompt, err, listed, wantPrompt)
			}
			if !strings.Contains(check.message, " of "+r.key+" as "+string(tc.role)+".") ||
				!strings.Contains(check.message, taskText) || !strings.Contains(check.message, finished.Summary) {
				t.Fatalf("%s task prompt lacks the issue, task text or implementation report: %q", tc.role, check.message)
			}
			facts := report.Facts{Summary: "The implementation passes", Commit: head, Verdict: "pass"}
			if tc.repoType == "implementation" {
				saved, found, err := r.st.ReadClaim(t.Context(), check.worker.token)
				if err != nil || !found || saved.SessionRun.RoleType != "implementation" {
					t.Fatalf("the session lost its repository role type: %+v, found %t, error %v", saved.SessionRun, found, err)
				}
				_, pull := attestationPull(r, "checked-build", head, base)
				facts.PullRequest = &report.ResultPullRequest{Repository: liveRepo, Number: pull}
			}
			receipt := check.submit(t, client, facts)
			check.worker.endTurn()
			view = readTypedPlan(t, client, r.key)
			requireAttestationResult(t, view, "check", receipt)
			checked := attestationAttempt(t, view, check.start.Run)
			wantType := string(stepplan.TypeTesting)
			if tc.repoType == "implementation" {
				wantType = string(stepplan.TypeReview)
			}
			if len(attempt.Launches) != 1 || attempt.Launches[0].RoleType != wantType || checked.RoleType != attempt.Launches[0].RoleType {
				t.Fatalf("checker types at launch and settlement = %+v and %q, want %q at both", attempt.Launches, checked.RoleType, wantType)
			}
			if want := []string{attestationAttempt(t, view, finished.Run).TaskKey}; !slices.Equal(checked.Independent, want) {
				t.Fatalf("checker independently passed %v, want %v", checked.Independent, want)
			}
			for _, slot := range view.Tasks {
				if slot.Role == "merger" && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
					t.Fatalf("custom plan without a merge started or offered a merger: %+v", slot)
				}
			}
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role == claim.RoleMerger {
					t.Fatalf("custom plan without a merge launched a merger: %+v", call.Spec)
				}
			}
		})
	}
}

func TestATaskWhoseRoleCannotLaunchTellsTheArchitectWhileOtherTasksStart(t *testing.T) {
	t.Parallel()
	const listed, unlisted = "test-provider/listed", "test-provider/unlisted"
	const checkAttempt, buildAttempt = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	const correctedAttempt = "00000000-0000-4000-8000-000000000003"
	probe := "Probe the build."
	definedProber := dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: listed, RolePrompt: &probe}
	lookupFailed := errors.New("the role source could not be read")
	for _, tc := range []struct {
		name      string
		task      dispatch.WorkflowTask
		roleModel string
		reason    string
		corrected dispatch.WorkflowTask
		acp       bool
		retained  supervise.ClaimState
		wantRole  claim.Role
		wantType  string
		transient bool
	}{
		{name: "a repository role whose model the deployment lists", roleModel: listed, wantRole: "checker", wantType: "testing",
			task: dispatch.WorkflowTask{ID: "check", Role: "checker"}},
		{name: "a repository role whose model the deployment does not list", roleModel: unlisted,
			task:      dispatch.WorkflowTask{ID: "check", Role: "checker"},
			reason:    `task role "checker" uses unavailable model "` + unlisted + `"`,
			corrected: dispatch.WorkflowTask{ID: "check", Role: "checker", Model: listed}},
		{name: "a plan role whose model the deployment does not list", roleModel: listed,
			task:      dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason:    `task role "prober" uses unavailable model "` + unlisted + `"`,
			corrected: definedProber},
		{name: "an unavailable plan model with an ACP tester", roleModel: listed, acp: true,
			task:      dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason:    `task role "prober" uses unavailable model "` + unlisted + `"`,
			corrected: definedProber},
		{name: "an unavailable plan model with a stopped retained ACP tester", roleModel: listed, acp: true, retained: supervise.StateQueued,
			task:   dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason: `task role "prober" uses unavailable model "` + unlisted + `"`, corrected: definedProber},
		{name: "an unavailable plan model cannot attach to a live ACP tester", roleModel: listed, acp: true, retained: supervise.StateIdle,
			task:   dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason: `task role "prober" uses unavailable model "` + unlisted + `"`},
		{name: "an undefined plan role with a stopped retained ACP tester", roleModel: listed, acp: true, retained: supervise.StateQueued,
			task:   dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing"},
			reason: `task role "prober" is undefined for ` + custodyTestIssue},
		{name: "an undefined plan role cannot attach to a live ACP tester", roleModel: listed, acp: true, retained: supervise.StateIdle,
			task:   dispatch.WorkflowTask{ID: "check", Role: "prober"},
			reason: `task role "prober" is undefined for ` + custodyTestIssue},
		{name: "a role read failure is not a launch refusal", roleModel: listed, retained: supervise.StateIdle, transient: true,
			task: dispatch.WorkflowTask{ID: "check", Role: "checker"}},
		{name: "an authored joiner serves its plan role", roleModel: listed, wantRole: "joiner",
			task: dispatch.WorkflowTask{ID: "check", Role: "joiner", Type: "testing", Model: listed, RolePrompt: &probe}},
		{name: "a legacy joiner still serves as implementer", roleModel: listed, wantRole: claim.RoleImplementer,
			task: dispatch.WorkflowTask{ID: "check", Role: "joiner", Type: "joining", Model: listed}},
		{name: "an authored joiner without its prompt is undefined", roleModel: listed,
			task:      dispatch.WorkflowTask{ID: "check", Role: "joiner", Type: "testing", Model: listed},
			reason:    `task role "joiner" is undefined for ` + custodyTestIssue,
			corrected: dispatch.WorkflowTask{ID: "check", Role: "joiner", Type: "testing", Model: listed, RolePrompt: &probe}},
		{name: "a role neither the plan nor the repository defines", roleModel: listed,
			task:      dispatch.WorkflowTask{ID: "check", Role: "prober"},
			reason:    `task role "prober" is undefined for ` + custodyTestIssue,
			corrected: definedProber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Limits.LaunchFailures = 1
			stateDir := t.TempDir()
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			repo := ghrepo.MustParse("acme/widgets")
			r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer, models: []string{listed},
				repository: func(context.Context, string) (launchRepository, error) {
					return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
				},
				repositoryRoles: func(context.Context, ghrepo.Repository, string) ([]stepplan.PlanRole, error) {
					if tc.transient {
						return nil, lookupFailed
					}
					return []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeTesting, Model: tc.roleModel, Prompt: "Check the build."}}, nil
				}}
			client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
			w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
				dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
			if tc.acp {
				w.agentProgramOf = agentPrograms(func(role claim.Role) bool { return role == claim.RoleTester }, onClaudeCode)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			slots := map[string]dispatch.WorkflowTaskSlot{}
			for key, attempt := range map[string]struct {
				id   string
				task dispatch.WorkflowTask
			}{"check": {checkAttempt, tc.task}, "build": {buildAttempt, dispatch.WorkflowTask{ID: "build", Role: "implementer"}}} {
				take, err := st.ReserveTaskTake(ctx, custodyTestIssue, key, 5)
				if err != nil {
					t.Fatal(err)
				}
				if err := st.RecordTaskTake(ctx, take, attempt.id); err != nil {
					t.Fatal(err)
				}
				snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: attempt.id, TaskKey: key, TeamRun: take.TeamRun,
					Definition: attempt.task, Current: true})
				slots[key] = dispatch.WorkflowTaskSlot{Key: key, TeamRun: take.TeamRun, Attempt: attempt.id, LaunchReady: true, ReadinessRevision: 6}
				snapshot.Tasks = append(snapshot.Tasks, slots[key])
			}

			client.snapshots = map[string]dispatch.WorkflowSnapshot{custodyTestIssue: snapshot}
			const session = "ses_retained_checker"
			if tc.retained != "" {
				role := claim.Role(tc.task.Role)
				token := mustClaimToken(t, custodyTestIssue, role)
				identity := claim.TaskLaunch{Issue: custodyTestIssue, Task: "check", Attempt: checkAttempt, Launch: 1}
				if _, err := st.ReserveTaskLaunch(ctx, identity, slots["check"].TeamRun, token); err != nil {
					t.Fatal(err)
				}
				held := supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue, Tree: custodyTestIssue,
					Role: role, State: tc.retained, Session: session, Generation: 1,
					SessionRun: supervise.SessionRun{Role: role, RoleType: "testing", WorkerModel: listed}}
				held.Locator = workingPane(token)
				if tc.retained == supervise.StateQueued {
					held.ProcessEnded = supervise.EndedProcess{At: time.Now(), Generation: held.Generation, Incarnation: held.Locator.Incarnation}
				}
				if _, err := st.PutClaim(ctx, held); err != nil {
					t.Fatal(err)
				}
				if _, err := r.sup.restore(ctx, []supervise.Claim{held}); err != nil {
					t.Fatal(err)
				}
			}

			launchErr := w.launchSelectedTask(ctx, snapshot, slots["check"])
			spawned := r.rt.CallsOf("Spawn")
			if tc.transient {
				if !errors.Is(launchErr, lookupFailed) || len(spawned) != 0 || len(client.sent(checkAttempt)) != 0 {
					t.Fatalf("the failed role read returned %v, started %d processes or confirmed the task; want a retryable read failure", launchErr, len(spawned))
				}
				var notices int
				if err := st.Pool().QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'notice'`, custodyTestIssue).Scan(&notices); err != nil || notices != 0 {
					t.Fatalf("the failed role read left %d notices, %v; want no refusal notice", notices, err)
				}
				return
			}
			if tc.reason == "" {
				if launchErr != nil || len(spawned) != 1 || spawned[0].Spec.Role != tc.wantRole ||
					spawned[0].Spec.Model != listed || spawned[0].Spec.RoleType != tc.wantType {
					t.Fatalf("the worker started %d processes (%+v), error %v; want one %s on %s with role type %q",
						len(spawned), spawned, launchErr, tc.wantRole, listed, tc.wantType)
				}
				if sent := client.sent(checkAttempt); len(sent) == 0 || sent[len(sent)-1] != tc.wantType {
					t.Fatalf("the launch confirmations sent role types %q, want the last to be %q", sent, tc.wantType)
				}
				return
			}
			if len(spawned) != 0 {
				t.Fatalf("the refused role started %d processes, want none: %+v", len(spawned), spawned)
			}
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "check", checkAttempt)
			if err != nil || !found {
				t.Fatalf("read the refused launch: found %t, %v", found, err)
			}
			failed, found, err := st.ReadClaim(ctx, launch.Claim)
			if tc.retained == supervise.StateIdle {
				if err != nil || !found || launchErr != nil || failed.State != supervise.StateIdle || failed.Session != session ||
					failed.Generation != 1 || failed.Budgets.LaunchFailures != 0 || len(r.rt.CallsOf("Stop")) != 0 ||
					len(client.sent(checkAttempt)) != 0 {
					t.Fatalf("the refusal changed or attached to the live worker %+v (found %t, %v), launch error %v", failed, found, err, launchErr)
				}
			} else if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseLaunchRefused ||
				!strings.Contains(failed.Failure, tc.reason) || tc.retained == supervise.StateQueued && failed.Budgets.LaunchFailures != 1 {
				t.Fatalf("the refused launch left claim %+v (found %t, %v), launch error %v; want it exhausted as launch_refused naming %q",
					failed, found, err, launchErr, tc.reason)
			}
			if tc.retained != "" {
				var notices int
				if err := st.Pool().QueryRow(ctx, `select count(*) from outbox
					where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'`, custodyTestIssue).Scan(&notices); err != nil || notices != 1 {
					t.Fatalf("the retained role left %d refusal notices before other work started, error %v; want one", notices, err)
				}
			}

			if err := w.launchSelectedTask(ctx, snapshot, slots["build"]); err != nil {
				t.Fatalf("start the unrelated implementer after the refusal: %v", err)
			}
			if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 1 || spawned[0].Spec.Role != claim.RoleImplementer {
				t.Fatalf("after the refusal the runtime started %+v, want only the unrelated implementer", spawned)
			}

			if err := w.launchSelectedTask(ctx, snapshot, slots["check"]); err != nil {
				t.Fatalf("observe the refused launch: %v", err)
			}
			var payload []byte
			if err := st.Pool().QueryRow(ctx, `select min(payload::text) from outbox
				where issue = $1 and kind = 'notice' and payload->>'kind' = 'worker-died'
				having count(*) = 1`, custodyTestIssue).Scan(&payload); err != nil {
				t.Fatalf("expected one failed-launch notice for the architect: %v", err)
			}
			var notice record.Notice
			if err := json.Unmarshal(payload, &notice); err != nil {
				t.Fatal(err)
			}
			if notice.Role != claim.Role(tc.task.Role) || notice.Reason != "Task check, attempt "+checkAttempt+", launch 1." ||
				notice.Failure == nil || notice.Failure.Cause != string(supervise.CauseLaunchRefused) ||
				!strings.Contains(notice.Failure.Detail, tc.reason) {
				t.Fatalf("the architect's notice is %+v with failure %+v, want the %s launch of task check refused for %q",
					notice, notice.Failure, tc.task.Role, tc.reason)
			}
			if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 1 {
				t.Fatalf("the observation started %d processes, want the implementer's alone", len(spawned))
			}
			if tc.retained != "" {
				return
			}

			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "check", 7)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, correctedAttempt); err != nil {
				t.Fatal(err)
			}
			for i := range snapshot.Attempts {
				snapshot.Attempts[i].Current = snapshot.Attempts[i].TaskKey != "check"
			}
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: correctedAttempt, TaskKey: "check", TeamRun: take.TeamRun,
				Definition: tc.corrected, Current: true})
			corrected := dispatch.WorkflowTaskSlot{Key: "check", TeamRun: take.TeamRun, Attempt: correctedAttempt, LaunchReady: true, ReadinessRevision: 7}
			if err := w.launchSelectedTask(ctx, snapshot, corrected); err != nil {
				t.Fatalf("start the corrected task: %v", err)
			}
			if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 2 || spawned[1].Spec.Claim != launch.Claim || spawned[1].Spec.Model != listed {
				t.Fatalf("after the correction the runtime started %+v, want the corrected %s task on %s", spawned, tc.corrected.Role, listed)
			}
		})
	}
}

func TestATaskAnotherTeamTookWhoseRoleCannotLaunchTellsOnlyThatTeamsArchitect(t *testing.T) {
	t.Parallel()
	const listed, unlisted = "test-provider/listed", "test-provider/unlisted"
	probe := "Probe the build."
	for _, tc := range []struct {
		name   string
		task   dispatch.WorkflowTask
		reason string
	}{
		{name: "a role neither the plan nor the repository defines", task: dispatch.WorkflowTask{ID: "check", Role: "prober"},
			reason: `task role "prober" is undefined for ` + custodyTestIssue},
		{name: "a role whose model the launcher does not list",
			task:   dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason: `task role "prober" uses unavailable model "` + unlisted + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st, take := newOutsideTakeOf(t, "check")
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Limits.LaunchFailures = 1
			stateDir := t.TempDir()
			composer, err := prompts.New(stateDir)
			if err != nil {
				t.Fatal(err)
			}
			r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer, models: []string{listed}}
			const planAttempt = "9b0a6d5e-1d6c-4b8e-9b1e-0f3c2a7d4e51"
			team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
				PlanTask: &dispatch.WorkflowTaskSlot{Key: "@plan", Attempt: planAttempt, TeamRun: take.TeamRun},
				Attempts: []dispatch.WorkflowAttempt{{ID: planAttempt, TaskKey: "@plan", TeamProject: "LEGION", TeamRun: take.TeamRun, Current: true}}}
			client := &roleLaunchDispatch{roleTypes: map[string][]string{}, snapshots: map[string]dispatch.WorkflowSnapshot{custodyTestIssue: team}}
			w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
				dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
			source := dispatch.WorkflowSnapshot{Issue: take.Issue, Project: "SOURCE", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: take.Task, TeamIssue: custodyTestIssue, TeamProject: "LEGION",
					TeamRun: take.TeamRun, Definition: tc.task, Current: true}}}
			client.snapshots[take.Issue] = source
			slot := dispatch.WorkflowTaskSlot{Key: take.Task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true,
				ReadinessRevision: take.ReadinessRevision}

			launchErr := w.applyOutsideTask(ctx, source, slot, source.Attempts[0], client, nil)
			if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 0 {
				t.Fatalf("the refused role started %d processes, want none: %+v", len(spawned), spawned)
			}
			launch, found, err := st.LatestTaskLaunch(ctx, take.Issue, take.Task, custodyTestAttempt)
			if err != nil || !found {
				t.Fatalf("read the refused launch (launch error %v): found %t, %v", launchErr, found, err)
			}
			failed, found, err := st.ReadClaim(ctx, launch.Claim)
			if issue, _ := launch.Claim.Issue(); err != nil || !found || issue != custodyTestIssue || failed.State != supervise.StateExhausted ||
				failed.FailureCause != supervise.CauseLaunchRefused || !strings.Contains(failed.Failure, tc.reason) {
				t.Fatalf("the refused launch left claim %s %+v (found %t, %v), launch error %v; want the taking team's claim exhausted as launch_refused naming %q",
					launch.Claim, failed, found, err, launchErr, tc.reason)
			}
			notices := func() map[string][]record.Notice {
				t.Helper()
				told := map[string][]record.Notice{}
				rows, err := st.Pool().Query(ctx, `select issue, payload from outbox where kind = 'notice' order by id`)
				if err != nil {
					t.Fatal(err)
				}
				defer rows.Close()
				for rows.Next() {
					var issue string
					var payload []byte
					if err := rows.Scan(&issue, &payload); err != nil {
						t.Fatal(err)
					}
					var notice record.Notice
					if err := json.Unmarshal(payload, &notice); err != nil {
						t.Fatal(err)
					}
					told[issue] = append(told[issue], notice)
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				return told
			}
			wantOneNotice := func(when string) {
				t.Helper()
				all := notices()
				told := all[custodyTestIssue]
				if len(all) != 1 || len(told) != 1 || told[0].Kind != "worker-died" || told[0].Role != claim.Role(tc.task.Role) ||
					told[0].Reason != "Task "+take.Task+", attempt "+custodyTestAttempt+", launch 1." ||
					told[0].Failure == nil || told[0].Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(told[0].Failure.Detail, tc.reason) {
					t.Fatalf("%s the notices are %+v; want one worker-died to %s, the team that took task %s, naming launch 1 and %q, and none to %s, which holds the plan",
						when, all, custodyTestIssue, take.Task, tc.reason, take.Issue)
				}
			}
			if err := w.applyOutsideTask(ctx, source, slot, source.Attempts[0], client, nil); err != nil {
				t.Fatalf("observe the refused launch: %v", err)
			}
			wantOneNotice("after a second pass")
			if _, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = now() where binding_id = $1::uuid`, launch.BindingID); err != nil {
				t.Fatal(err)
			}
			if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 2},
				take.TeamRun, launch.Claim); err != nil {
				t.Fatal(err)
			}
			if err := w.applyOutsideTask(ctx, source, slot, source.Attempts[0], client, nil); err != nil {
				t.Fatalf("pass over the unstarted launch 2 of the gone claim: %v", err)
			}
			wantOneNotice("after launch 2 waits unstarted on the claim that launch 1 left gone")
		})
	}
}

type roleLaunchDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskPlanClient
	mu        sync.Mutex
	roleTypes map[string][]string
	snapshots map[string]dispatch.WorkflowSnapshot
}

func (d *roleLaunchDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if snapshot, found := d.snapshots[issue]; found {
		return snapshot, nil
	}
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (d *roleLaunchDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.roleTypes[attempt] = append(d.roleTypes[attempt], binding.RoleType)
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}, nil
}

func (d *roleLaunchDispatch) sent(attempt string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.roleTypes[attempt]
}
