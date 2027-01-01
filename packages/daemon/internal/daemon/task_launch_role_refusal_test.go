package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSelectedCustomRolesAttestTheImplementation(t *testing.T) {
	t.Parallel()
	const listed, unlisted = "test-provider/listed", "test-provider/unlisted"
	const checkerPrompt = "Check the implementation using the repository's procedure."
	const taskText = "Inspect the output of the build."
	for _, tc := range []struct {
		name       string
		role       claim.Role
		planModel  string
		repoModel  string
		repoType   string
		removeRole bool
		reason     string
	}{
		{name: "plan/available", role: "prober", planModel: listed},
		{name: "plan/model unavailable", role: "prober", planModel: unlisted, reason: `uses unavailable model "` + unlisted + `"`},
		{name: "plan/undefined", role: "prober", reason: "is undefined"},
		{name: "repository/available", role: "checker", repoModel: listed},
		{name: "repository implementation attester", role: "checker", repoModel: listed, repoType: "implementation"},
		{name: "repository/undefined checker", role: "checker", repoModel: listed, removeRole: true, reason: "is undefined"},
		{name: "repository/model unavailable", role: "checker", repoModel: unlisted, reason: `uses unavailable model "` + unlisted + `"`},
		{name: "repository/undefined prober", role: "prober", repoModel: listed, reason: "is undefined"},
	} {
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
	for _, tc := range []struct {
		name      string
		task      dispatch.WorkflowTask
		roleModel string
		reason    string
		corrected dispatch.WorkflowTask
	}{
		{name: "a repository role whose model the deployment lists", roleModel: listed,
			task: dispatch.WorkflowTask{ID: "check", Role: "checker"}},
		{name: "a repository role whose model the deployment does not list", roleModel: unlisted,
			task:      dispatch.WorkflowTask{ID: "check", Role: "checker"},
			reason:    `task role "checker" uses unavailable model "` + unlisted + `"`,
			corrected: dispatch.WorkflowTask{ID: "check", Role: "checker", Model: listed}},
		{name: "a plan role whose model the deployment does not list", roleModel: listed,
			task:      dispatch.WorkflowTask{ID: "check", Role: "prober", Type: "testing", Model: unlisted, RolePrompt: &probe},
			reason:    `task role "prober" uses unavailable model "` + unlisted + `"`,
			corrected: definedProber},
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
					return []stepplan.PlanRole{{Name: "checker", Type: stepplan.TypeTesting, Model: tc.roleModel, Prompt: "Check the build."}}, nil
				}}
			client := &roleLaunchDispatch{roleTypes: map[string][]string{}}
			w := &workflowRuntime{bootStore: st, pool: taskImportGatedOutboxPool(t, st.Pool()), records: record.NewStore(), dispatch: client,
				dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}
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
			}

			launchErr := w.launchSelectedTask(ctx, snapshot, slots["check"])
			spawned := r.rt.CallsOf("Spawn")
			if tc.reason == "" {
				if launchErr != nil || len(spawned) != 1 || spawned[0].Spec.Model != listed || spawned[0].Spec.RoleType != "testing" {
					t.Fatalf("the checker started %d processes (%+v), error %v; want one on %s with role type testing", len(spawned), spawned, launchErr, listed)
				}
				if sent := client.sent(checkAttempt); len(sent) == 0 || sent[len(sent)-1] != "testing" {
					t.Fatalf("the launch confirmations sent role types %q, want the last to be testing", sent)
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
			if err != nil || !found || failed.State != supervise.StateExhausted || failed.FailureCause != supervise.CauseLaunchRefused ||
				!strings.Contains(failed.Failure, tc.reason) {
				t.Fatalf("the refused launch left claim %+v (found %t, %v), launch error %v; want it exhausted as launch_refused naming %q",
					failed, found, err, launchErr, tc.reason)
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
