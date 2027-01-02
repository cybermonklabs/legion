package daemon

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAnEditedCustomPlanStartsItsMergeTaskAndRetroTogether selects a custom plan of an implementation and a
// repository checker, directly in Dispatch or through the daemon. The original plan starts those two tasks in
// order and no merger. An edit that names the implementation's merge keeps the checker's sole independent
// pass, and the merge task and the retrospective then start together, each once.
func TestAnEditedCustomPlanStartsItsMergeTaskAndRetroTogether(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"direct", "daemon"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			const checkerPrompt = "Check the implementation using the repository's procedure."
			const buildText, checkText = "Build the change.", "Inspect the output of the build."
			r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
				r.cfg.Models = []string{customRoleListed}
				body := fmt.Sprintf("---\ntype: testing\nmodel: %s\n---\n%s\n", customRoleListed, checkerPrompt)
				r.repo.Commit(t, "main", map[string]string{repositoryRolePath("checker"): body}, "Define the repository checker")
			})
			startedAt := recordProcessStarts(r)
			starts := func() []claim.Role {
				var roles []claim.Role
				for _, call := range r.rt.Calls() {
					if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == r.key && call.Spec.Role != claim.RoleArchitect {
						roles = append(roles, call.Spec.Role)
					}
				}
				return roles
			}
			taskIDs := func(plan *dispatch.WorkflowPlan) []string {
				var ids []string
				if plan != nil {
					for _, task := range plan.Tasks {
						ids = append(ids, task.ID)
					}
				}
				slices.Sort(ids)
				return ids
			}
			planTask := func(plan *dispatch.WorkflowPlan, id string) dispatch.WorkflowTask {
				t.Helper()
				index := slices.IndexFunc(plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id })
				if index < 0 {
					t.Fatalf("the selected plan lacks %s: %+v", id, plan.Tasks)
				}
				return plan.Tasks[index]
			}

			takeRefusalPlanGrant(r, client)
			architect := refusalPlanWriter(r)
			build := "dispatch://" + r.key + "/artifact/plan-md#b-build"
			planText := func(merges bool) string {
				return fmt.Sprintf(`:::plan_task{#build role="implementer" merges="%t" workspace="worktree"}
%s
:::

:::plan_task{#check role="checker" needs=%[3]q attests=%[3]q}
%s
:::
`, merges, buildText, build, checkText)
			}
			doc := publishRefusalPlan(r, architect, "", 1, planText(false))
			planID := uuid.NewString()
			selectPlan := func(version int, merges bool) {
				t.Helper()
				if route == "daemon" {
					if status, body := r.registerPlan(doc, version); status != http.StatusOK {
						t.Fatalf("select version %d of the custom plan through the daemon: HTTP %d %s", version, status, body)
					}
					return
				}
				status, body := architect(http.MethodPut, "/api/v2/issues/"+r.key+"/plans/"+planID, map[string]any{
					"source": "owner", "plan_group": "owner", "generation": 1, "artifact_id": doc, "version": version,
					"tasks": []map[string]any{
						{"id": "build", "role": "implementer", "merges": merges, "workspace": "worktree", "text": buildText},
						{"id": "check", "role": "checker", "needs": []string{"build"}, "attests": []string{"build"}, "text": checkText},
					},
				})
				if status != http.StatusOK {
					t.Fatalf("select version %d of the custom plan directly in Dispatch: HTTP %d %s", version, status, body)
				}
			}

			selectPlan(1, false)
			if plan := readTypedPlan(t, client, r.key).Plan; plan != nil && plan.ArtifactID != nil && *plan.ArtifactID == doc &&
				slices.ContainsFunc(taskIDs(plan), func(id string) bool { return id != "build" && id != "check" }) {
				t.Fatalf("the original custom plan holds tasks %v, want no task beyond build and check", taskIDs(plan))
			}
			base := r.repo.Head(t, "main")
			approveTypedPlan(r)
			var first []claim.Role
			if !testwait.Holds(20*time.Second, testwait.Poll, func() bool { first = starts(); return len(first) != 0 }) ||
				!slices.Equal(first, []claim.Role{claim.RoleImplementer}) {
				t.Fatalf("the custom plan's task sequence began with %v, want the implementer of build alone", first)
			}
			view := readTypedPlan(t, client, r.key)
			if view.Plan == nil || view.Plan.ArtifactID == nil || *view.Plan.ArtifactID != doc || view.Plan.Version == nil ||
				*view.Plan.Version != 1 || !slices.Equal(taskIDs(view.Plan), []string{"build", "check"}) {
				t.Fatalf("Dispatch did not select the exact two-task custom plan: %+v", view.Plan)
			}
			if check := planTask(view.Plan, "check"); check.Role != "checker" || !slices.Equal(check.Needs, []string{"build"}) ||
				!slices.Equal(check.Attests, []string{"build"}) {
				t.Fatalf("the selected checker must both need and attest build: %+v", check)
			}

			work := takeAttestationTask(r, client, "build", claim.RoleImplementer, base, 0)
			requireTaskNotStarted(r, readTypedPlan(t, client, r.key), "check")
			head := r.repo.Commit(t, "checked-build", map[string]string{"work.txt": "built change\n"}, "Build the change")
			approveAttestationCheck(r)
			_, pull := attestationPull(r, "checked-build", head, base)
			recordAttestationCheck(r, head, "pass")
			awaitAttestationCheck(r, client, head, "yes", "")
			built := work.submit(t, client, report.Facts{Summary: "The build produced the expected output.", Commit: head, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
			work.worker.endTurn()

			check := takeAttestationTask(r, client, "check", "checker", head, 0)
			view = readTypedPlan(t, client, r.key)
			requireAttestationInputs(t, view, check.start.Run, []dispatch.WorkflowInput{{Attempt: built.Run, Attests: true}})
			launch := lastLaunch(t, r.rt, check.worker.token)
			prompt, err := runtime.ComposePrompt(launch.Prompt)
			if attempt := attestationAttempt(t, view, check.start.Run); cmp.Or(attempt.RoleType, attempt.Definition.Type) != "testing" ||
				launch.Model != customRoleListed || err != nil || !strings.Contains(prompt, checkerPrompt) {
				t.Fatalf("the repository checker resolved to type %q, model %q and prompt %q (%v), want testing, %q and its repository prompt",
					cmp.Or(attempt.RoleType, attempt.Definition.Type), launch.Model, prompt, err, customRoleListed)
			}
			if !strings.Contains(check.message, " of "+r.key+" as checker.") || !strings.Contains(check.message, checkText) ||
				!strings.Contains(check.message, built.Summary) {
				t.Fatalf("the checker's assignment lacks the issue, its task text or the implementer's report: %q", check.message)
			}
			passed := check.submit(t, client, report.Facts{Summary: "The implementation passes", Commit: head, Verdict: "pass"})
			check.worker.endTurn()
			view = readTypedPlan(t, client, r.key)
			requireAttestationResult(t, view, "check", passed)
			buildKey := typedPlanSlot(t, view, "build").Key
			checked := attestationAttempt(t, view, passed.Run)
			if !slices.Equal(checked.Independent, []string{buildKey}) {
				t.Fatalf("the checker's pass counts independently for %v, want only %s", checked.Independent, buildKey)
			}
			if len(checked.Launches) != 1 || checked.Launches[0].RoleType != "testing" || checked.RoleType != "testing" {
				t.Fatalf("the checker's types at launch and settlement are %+v and %q, want testing at both", checked.Launches, checked.RoleType)
			}

			mergerStarted := func() bool { return taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 }
			offered := func() []dispatch.WorkflowTaskSlot {
				var slots []dispatch.WorkflowTaskSlot
				for _, slot := range readTypedPlan(t, client, r.key).Tasks {
					if (slot.Role == "merger" || slot.Role == "retro") && (slot.Ready || slot.LaunchReady || slot.Attempt != "") {
						slots = append(slots, slot)
					}
				}
				return slots
			}
			if testwait.Holds(3*time.Second, testwait.Poll, mergerStarted) ||
				len(offered()) != 0 && testwait.Holds(20*time.Second, testwait.Poll, mergerStarted) {
				t.Fatalf("custom plan without a merge launched a merger: process starts %v", starts())
			}
			if slots := offered(); len(slots) != 0 {
				t.Fatalf("custom plan without a merge offered %+v", slots)
			}
			if got := starts(); !slices.Equal(got, []claim.Role{claim.RoleImplementer, "checker"}) {
				t.Fatalf("the original custom plan started %v, want the implementer and then the checker", got)
			}

			if got := publishRefusalPlan(r, architect, doc, 2, planText(true)); got != doc {
				t.Fatalf("the edit published document %s, want %s", got, doc)
			}
			edited := time.Now()
			selectPlan(2, true)
			view = readTypedPlan(t, client, r.key)
			if view.Plan == nil || view.Plan.Version == nil || *view.Plan.Version != 2 || !slices.Equal(taskIDs(view.Plan), []string{"build", "check"}) {
				t.Fatalf("the edit did not select version 2 with only build and check: %+v", view.Plan)
			}
			if merges := planTask(view.Plan, "build").Merges; merges == nil || !*merges {
				t.Fatalf("version 2 does not name build's merge: %+v", planTask(view.Plan, "build"))
			}
			if slot := typedPlanSlot(t, view, "check"); slot.Attempt != check.start.Run {
				t.Fatalf("the edit replaced the original checker %s: %+v", check.start.Run, slot)
			}
			requireAttestationResult(t, view, "check", passed)
			duties := map[claim.Role][]string{}
			for _, slot := range view.Tasks {
				if (slot.Role == "merger" || slot.Role == "retro") && slot.Serves != nil && *slot.Serves == buildKey {
					duties[claim.Role(slot.Role)] = append(duties[claim.Role(slot.Role)], slot.ID)
				}
			}
			if len(duties[claim.RoleMerger]) != 1 || len(duties[claim.RoleRetro]) != 1 {
				t.Fatalf("after the edit build has merge tasks %v and retros %v, want one of each", duties[claim.RoleMerger], duties[claim.RoleRetro])
			}

			merger := takeAttestationTask(r, client, duties[claim.RoleMerger][0], claim.RoleMerger, head, pull)
			retro := takeAttestationTask(r, client, duties[claim.RoleRetro][0], claim.RoleRetro, head, pull)
			together := readTypedPlan(t, client, r.key)
			for role, duty := range map[claim.Role]attestationTask{claim.RoleMerger: merger, claim.RoleRetro: retro} {
				attempt := attestationAttempt(t, together, duty.start.Run)
				if attempt.Report != nil || !attempt.Current || len(attempt.Launches) != 1 || duty.start.Launch != 1 {
					t.Fatalf("the %s did not hold its one launch while the other started: %+v", role, attempt)
				}
				for _, input := range []string{built.Run, passed.Run} {
					if !slices.ContainsFunc(attempt.Inputs, func(edge dispatch.WorkflowInput) bool { return edge.Attempt == input }) {
						t.Fatalf("the %s started without input %s: %+v", role, input, attempt.Inputs)
					}
				}
				if at, found := startedAt(duty.worker.token); !found || at.Before(edited) {
					t.Fatalf("the launcher started the %s at %v (found %t), before the edit at %v", role, at, found, edited)
				}
			}
			for _, role := range []claim.Role{claim.RoleMerger, claim.RoleRetro} {
				if n := taskRoleRuntimeStarts(r, role); n != 1 {
					t.Fatalf("the launcher started the %s %d times, want once", role, n)
				}
			}
			if got := starts(); len(got) != 4 || !slices.Equal(got[:2], []claim.Role{claim.RoleImplementer, "checker"}) ||
				!slices.Contains(got[2:], claim.RoleMerger) || !slices.Contains(got[2:], claim.RoleRetro) {
				t.Fatalf("the edited custom plan started %v, want the implementer, the checker, then the merger and the retro", got)
			}
		})
	}
}

func recordProcessStarts(r *tasksRig) func(claim.Token) (time.Time, bool) {
	var mu sync.Mutex
	started := map[claim.Token]time.Time{}
	r.pod.holdEffects(func(_ context.Context, method string, token claim.Token) error {
		mu.Lock()
		defer mu.Unlock()
		if _, seen := started[token]; !seen && method != "Stop" {
			started[token] = time.Now()
		}
		return nil
	})
	return func(token claim.Token) (time.Time, bool) {
		mu.Lock()
		defer mu.Unlock()
		at, found := started[token]
		return at, found
	}
}
