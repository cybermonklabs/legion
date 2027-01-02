package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	correctedPlanWait  = 20 * time.Second
	correctedPlanQuiet = 1500 * time.Millisecond
	correctedPlanPoll  = 100 * time.Millisecond
	correctedPlanText  = "Inspect the output of the build."
	correctedPlanAgain = "Inspect the output of the build again."
)

// TestACorrectedPlanStartsTheRefusedTaskOnceUnderItsNewDefinition checks a task whose launch Legion
// refused because the repository lost its role, or because the deployment does not list its model.
// Other work starts, and the architect alone hears the reason once. A plan version that changes only
// the task's text, and a replay of a version, start nothing. The version that corrects the task's role
// or model gives it a new attempt after the refused one, which stays with its reason, and Legion starts
// that attempt once under the corrected definition, also when the version is replayed. A task whose
// agent runs when the correction also changes its model keeps that agent and its attempt.
func TestACorrectedPlanStartsTheRefusedTaskOnceUnderItsNewDefinition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		removeRole bool
		roleModel  string
		reason     string
		correction string
		corrected  claim.Role
	}{
		{name: "the role is gone", removeRole: true, roleModel: customRoleListed,
			reason: `task role "checker" is undefined for `, correction: `role="auditor"`, corrected: "auditor"},
		{name: "the model is gone", roleModel: customRoleUnlisted,
			reason:     `task role "checker" uses unavailable model "` + customRoleUnlisted + `"`,
			correction: `role="checker" model="` + customRoleListed + `"`, corrected: "checker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
				r.cfg.Models = []string{customRoleListed}
				r.cfg.LaunchFailureLimit = 1
				role := func(model string) string {
					return "---\ntype: testing\nmodel: " + model + "\n---\nInspect the build with the repository's procedure.\n"
				}
				r.repo.Commit(t, "main", map[string]string{
					repositoryRolePath("checker"): role(tc.roleModel),
					repositoryRolePath("auditor"): role(customRoleListed),
				}, "Define the repository checker and auditor")
				if tc.removeRole {
					dir := t.TempDir()
					r.git.Run(dir, "git", "clone", "--quiet", "--branch", "main", r.repo.Dir(), ".")
					r.git.Run(dir, "git", "rm", "--quiet", "--", repositoryRolePath("checker"))
					r.git.Run(dir, "git", "commit", "--quiet", "-m", "Remove the repository checker")
					r.git.Run(dir, "git", "push", "--quiet", "origin", "HEAD:refs/heads/main")
				}
			})
			build := "dispatch://" + r.key + "/artifact/plan-md#b-build"
			planText := func(check, text, test string) string {
				return fmt.Sprintf(`:::plan_task{#build role="implementer" merges="false" workspace="worktree"}
Build the change.
:::

:::plan_task{#test role="tester" needs=%[1]q merges="false"%[4]s}
Test the build.
:::

:::plan_task{#check %[2]s needs=%[1]q attests=%[1]q}
%[3]s
:::
`, build, check, text, test)
			}
			artifact := r.document("plan.md", planText(`role="checker"`, correctedPlanText, ""))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("select the plan = %d %s, want 200", status, body)
			}
			selectVersion := func(markdown string) int {
				t.Helper()
				uploaded := r.upload("plan.md", markdown, r.live(artifact).Token)
				if uploaded.id != artifact {
					t.Fatalf("the plan's version %d wrote document %s, want %s", uploaded.version, uploaded.id, artifact)
				}
				if status, body := r.registerPlan(artifact, uploaded.version); status != http.StatusOK {
					t.Fatalf("select version %d of the plan = %d %s, want 200", uploaded.version, status, body)
				}
				return uploaded.version
			}
			replay := func(version int) {
				t.Helper()
				if status, body := r.registerPlan(artifact, version); status != http.StatusOK {
					t.Fatalf("select version %d of the plan again = %d %s, want 200", version, status, body)
				}
			}
			checkStarts := func() int {
				return taskRoleRuntimeStarts(r, "checker") + taskRoleRuntimeStarts(r, "auditor")
			}
			architect := notify.RoleTopicPrefix + string(r.token(claim.RoleArchitect))
			controller := notify.RoleTopicPrefix + string(claim.ControllerToken(r.project))
			told := func() ([]record.Notice, int) {
				t.Helper()
				var notices []record.Notice
				for _, message := range r.notices.acceptedOn(architect) {
					var notice record.Notice
					if message.Message != "worker-died on "+r.key || json.Unmarshal([]byte(message.Payload), &notice) != nil ||
						notice.Role != "checker" {
						continue
					}
					notices = append(notices, notice)
				}
				copies := 0
				for _, message := range slices.Concat(r.notices.acceptedOn(controller), r.notices.refusedOn(controller)) {
					if strings.Contains(message.Payload, "checker") {
						copies++
					}
				}
				var queued int
				if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and strpos(payload::text, 'checker') > 0`,
					string(record.OutboxKindControllerNotice)).Scan(&queued); err != nil {
					t.Fatalf("count the controller notices of the check: %v", err)
				}
				return notices, copies + queued
			}
			requireToldOnce := func(stage string) {
				t.Helper()
				notices, copies := told()
				if len(notices) != 1 || copies != 0 || notices[0].Failure == nil ||
					notices[0].Failure.Cause != string(supervise.CauseLaunchRefused) || !strings.Contains(notices[0].Failure.Detail, tc.reason) {
					t.Fatalf("%s: the architect heard of %d refused check launches %+v and the controller got %d copies; want one notice naming %q and no copy",
						stage, len(notices), notices, copies, tc.reason)
				}
			}
			approveTypedPlan(r)

			base := r.repo.Head(t, "main")
			work := takeAttestationTask(r, client, "build", claim.RoleImplementer, base, 0)
			head := r.repo.Commit(t, "checked-build", map[string]string{"work.txt": "built change\n"}, "Build the change")
			approveAttestationCheck(r)
			_, pull := attestationPull(r, "checked-build", head, base)
			recordAttestationCheck(r, head, "pass")
			awaitAttestationCheck(r, client, head, "yes", "")
			finished := work.submit(t, client, report.Facts{Summary: "The build produced the expected output.", Commit: head, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: pull}})
			work.worker.endTurn()

			var refused string
			var failed supervise.Claim
			testwait.WithinPolling(t, correctedPlanWait, correctedPlanPoll, "Legion to refuse the check's launch", func() bool {
				slot := typedPlanSlot(t, readTypedPlan(t, client, r.key), "check")
				if slot.Attempt == "" {
					return false
				}
				launch, found, err := r.st.LatestTaskLaunch(t.Context(), r.key, slot.Key, slot.Attempt)
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					return false
				}
				c, held, err := r.st.ReadClaim(t.Context(), launch.Claim)
				if err != nil {
					t.Fatal(err)
				}
				refused, failed = slot.Attempt, c
				return held && c.State == supervise.StateExhausted
			})
			if failed.FailureCause != supervise.CauseLaunchRefused || !strings.Contains(failed.Failure, tc.reason) ||
				launchesOfToken(r.rt, failed.Token) != 0 || checkStarts() != 0 {
				t.Fatalf("the check's launch of attempt %s left claim %s with failure %s %q after %d starts; want it exhausted before any start as launch_refused naming %q",
					refused, failed.State, failed.FailureCause, failed.Failure, checkStarts(), tc.reason)
			}
			testwait.WithinPolling(t, correctedPlanWait, correctedPlanPoll, "the architect to hear of the refused launch", func() bool {
				notices, _ := told()
				return len(notices) != 0
			})
			requireToldOnce("the refusal")

			test := takeAttestationTask(r, client, "test", claim.RoleTester, "", 0, pull)
			test.worker.endTurn()
			if starts := taskRoleRuntimeStarts(r, claim.RoleTester); starts != 1 {
				t.Fatalf("the unrelated tester started %d times while the check was refused, want once", starts)
			}

			requireKept := func(stage string) {
				t.Helper()
				if testwait.Holds(correctedPlanQuiet, correctedPlanPoll, func() bool {
					return checkStarts() != 0 || typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt != refused
				}) {
					t.Fatalf("%s: the check holds attempt %s after %d starts, want the refused attempt %s and no start",
						stage, typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt, checkStarts(), refused)
				}
				requireToldOnce(stage)
			}
			textOnly := selectVersion(planText(`role="checker"`, correctedPlanAgain, ""))
			requireKept("a version that changes only the check's text")
			replay(textOnly)
			requireKept("a replay of the version that changes only the check's text")

			correction := selectVersion(planText(tc.correction, correctedPlanAgain, ` model="`+customRoleListed+`"`))
			var corrected string
			if !testwait.Holds(correctedPlanWait, correctedPlanPoll, func() bool {
				corrected = typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt
				return corrected != refused && checkStarts() != 0
			}) {
				t.Fatalf("the corrected plan started no launch of the later task: the check holds attempt %s, the refused attempt is %s, and the check started %d times",
					corrected, refused, checkStarts())
			}
			check := takeAttestationTask(r, client, "check", tc.corrected, head, 0)
			view := readTypedPlan(t, client, r.key)
			next, former := attestationAttempt(t, view, check.start.Run), attestationAttempt(t, view, refused)
			launch := lastLaunch(t, r.rt, check.worker.token)
			if check.start.Run != corrected || check.start.Launch != 1 || next.Previous != refused ||
				next.Definition.Role != string(tc.corrected) || launch.Role != tc.corrected || launch.Model != customRoleListed {
				t.Fatalf("the corrected check started attempt %s launch %d after %q as %s on %s (definition %+v); want attempt %s launch 1 after %s as %s on %s",
					check.start.Run, check.start.Launch, next.Previous, launch.Role, launch.Model, next.Definition, corrected, refused, tc.corrected, customRoleListed)
			}
			if former.Current || former.Report != nil || slices.ContainsFunc(former.Launches, func(l dispatch.WorkflowLaunch) bool { return l.Session != "" }) {
				t.Fatalf("the refused attempt %s changed with the correction: %+v", refused, former)
			}
			requireAttestationInputs(t, view, corrected, []dispatch.WorkflowInput{{Attempt: finished.Run, Attests: true}})
			if starts := checkStarts(); starts != 1 {
				t.Fatalf("the correction started the check %d times, want once", starts)
			}
			requireToldOnce("the correction")

			replay(correction)
			if testwait.Holds(correctedPlanQuiet, correctedPlanPoll, func() bool {
				return checkStarts() != 1 || typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt != corrected
			}) {
				t.Fatalf("a replay of the correction left the check at attempt %s after %d starts, want attempt %s started once",
					typedPlanSlot(t, readTypedPlan(t, client, r.key), "check").Attempt, checkStarts(), corrected)
			}
			view = readTypedPlan(t, client, r.key)
			checkAttempts := 0
			for _, attempt := range view.Attempts {
				if attempt.Definition.ID == "check" {
					checkAttempts++
				}
			}
			if checkAttempts != 2 {
				t.Fatalf("the check holds %d attempts after the correction and its replay, want the refused one and the corrected one", checkAttempts)
			}
			if slot := typedPlanSlot(t, view, "test"); slot.Attempt != test.start.Run || taskRoleRuntimeStarts(r, claim.RoleTester) != 1 ||
				launchesOfToken(r.rt, test.worker.token) != 1 || len(attestationAttempt(t, view, test.start.Run).Launches) != 1 {
				t.Fatalf("the correction of the running tester's model moved it to attempt %s after %d starts, want attempt %s and its one start",
					slot.Attempt, taskRoleRuntimeStarts(r, claim.RoleTester), test.start.Run)
			}
			requireToldOnce("the replay of the correction")

			receipt := check.submit(t, client, report.Facts{Summary: "The implementation passes", Commit: head, Verdict: "pass"})
			check.worker.endTurn()
			view = readTypedPlan(t, client, r.key)
			requireAttestationResult(t, view, "check", receipt)
			if former := attestationAttempt(t, view, refused); former.Report != nil || checkStarts() != 1 {
				t.Fatalf("the check's report went to attempt %+v after %d starts, want only the corrected attempt's one receipt", former, checkStarts())
			}
		})
	}
}
