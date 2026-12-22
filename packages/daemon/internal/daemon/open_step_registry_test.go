package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Check v-controller's registry points (amendment R42, under the rule that a role or model the
// deployment drops fails only the start that comes due). Both cases register a plan whose task a
// runs `implementer prober`, b `implementer reviewer`, and c, `tester`, needs a and b, so the plan
// has the one last task this release takes (plan.Supported's single sink). Only a's step 2 names
// prober. The first case deploys prober and then drops it; the second defines prober in the plan
// on prober-model and then drops that model from the deployment's list. Both deployments still list
// retained-model.
//
// In each case the daemon restarts under the new deployment while the first steps of a and b run,
// and the boot stops no task: both keep their processes. Once a's implementer completes, a.2 is
// due, and the workflow core's door refuses its start alone (workflow's refuseLostStart): one start
// error on record against the owed start (core_start_errors) and one core-obligation notice to the
// controller, each naming the step, the role and the setting; no agent of prober launches, no
// claim fails and the controller gets no worker-died. The owner's next version of the plan defines
// prober on retained-model, and that same step starts on it (definesRefusedRole, the core's
// HandBack) while b keeps its process, with no second notice.
//
// Its controls, each one patch of scripts/e2e/v-controller.sh: the boot's stop of a task whose
// later step names a lost role or model put back, as Agents A2 had it (stopLostRoles,
// v-controller-lost-role-boot-stop.patch), fails `boot with missing role` at the tasks it reads;
// and a boot that refuses such a plan (v-controller-registry-boot-refusal.patch) fails `boot with
// missing role` at the boot that never applies.
func TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	keepDaemonLog(t, "v-controller-registry-daemon.log", logs)
	for _, missing := range []string{"role", "model"} {
		checkOpenStepRegistry(t, logs, missing)
	}
}

func checkOpenStepRegistry(t *testing.T, logs *syncBuffer, missing string) {
	t.Helper()
	const model = "retained-model"
	var roles []config.Role
	models := []string{model}
	if missing == "role" {
		roles = slices.DeleteFunc(deploymentRoles(t), func(r config.Role) bool { return r.Name != planProber })
		if len(roles) != 1 {
			t.Fatalf("registry fixture: expected to deploy %s before removing it; got %v", planProber, roles)
		}
	} else {
		models = append(models, planProberModel)
	}
	r := newTasksRigWith(t, tasksRigOptions{dispatchEvents: true, roles: roles, models: models, logs: logs})
	defer func() { r.d.stop() }()
	(&planRolesRig{ownerStepsRig: r.ownerStepsRig}).requirePlanRoleCreatable()
	plan := tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}}, steps: map[string]string{
		"a": "implementer prober", "b": "implementer reviewer", "c": "tester",
	}}
	steps := r.planText(plan)
	withRole := func(model string) string {
		return fmt.Sprintf(":::plan_role{#prober type=\"testing\" model=%q}\n%s\n:::\n\n%s", model, planProberPrompt, steps)
	}
	initial := steps
	if missing == "model" {
		initial = withRole(planProberModel)
	}
	artifact := r.document("plan.md", initial)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("registry fixture: register the original plan = %d %s, want 200", status, body)
	}
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	firstA, firstB := starts["a"].agent, starts["b"].agent
	aStep, _ := taskStepOf(starts["a"].prompt)
	firstA.endTurn()
	firstA.waitState(supervise.StateIdle)
	firstB.endTurn()
	firstB.waitState(supervise.StateIdle)
	w := openStepWalk{tasksRig: r, open: map[string]claim.Token{"a": firstA.token, "b": firstB.token}}
	original := map[claim.Token]string{
		firstA.token: incarnationOf(r.d.claim(firstA.token)),
		firstB.token: incarnationOf(r.d.claim(firstB.token)),
	}
	w.keptRunning("registry fixture before restart", original)

	point := "boot with missing " + missing
	w.point(point, "in_progress", func() {
		boots := r.bootsApplied()
		r.d.stop()
		rebindHeldPorts(t, &r.cfg)
		r.cfg.Roles, r.cfg.Models = nil, []string{model}
		if !t.Run("boot-missing-"+missing, func(boot *testing.T) { r.bootFor(boot) }) {
			t.Fatalf("%s: the daemon refused to boot with two registered open steps", point)
		}
		for _, c := range r.claims {
			if c.issue == r.key && r.d.claim(c.token).Locator != nil {
				c.reconnect()
			}
		}
		// The boot's own fact (intake.DaemonBooted) is where a boot would stop a task, so the
		// tasks are read once it is applied.
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return r.bootsApplied() > boots }) {
			t.Fatalf("%s: the daemon applied no boot fact within %s of its restart with two registered open steps", point, stepRecordsWait)
		}
		if got := r.taskStates(); got["a"] != record.TaskRunning || got["b"] != record.TaskRunning {
			t.Fatalf("%s: tasks = %v, want both open steps running", point, got)
		}
		if held := r.d.state().Issues[r.key].HoldReason; held != "" {
			t.Fatalf("%s: %s is held (%s) after the boot, want no hold", point, r.key, held)
		}
		w.keptRunning(point, original)
	})

	const session = "v-controller-registry-controller"
	controller := claim.ControllerToken(r.project)
	registerProjectControllerAs(t, r.cfg.PostgresDSN, r.project, session)
	r.notices.holds(string(controller), session)
	topic := notify.RoleTopicPrefix + string(controller)
	told := func(kind record.NoticeKind) []record.Notice {
		var found []record.Notice
		for _, p := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(p.Payload), &notice); err != nil {
				t.Fatalf("decode the controller's notice: %v", err)
			}
			if notice.Kind == kind {
				found = append(found, notice)
			}
		}
		return found
	}
	const workerDied record.NoticeKind = "worker-died"
	if died, refused := told(workerDied), told(record.CoreObligationControllerNotice); len(died) != 0 || len(refused) != 0 {
		t.Fatalf("before step a.2: the controller got the worker-died notices %+v and the core-obligation notices %+v, want none", died, refused)
	}
	why, setting, again := "step 2 names the role prober, which the deployment no longer defines", "roles", "defines the role again"
	if missing == "model" {
		why, setting, again = "step 2 names the role prober, whose model prober-model the deployment no longer lists; it lists retained-model", "models", "lists the model again"
	}
	refusal := fmt.Sprintf("%s; no agent starts for it until the deployment's `%s` setting %s, or the owner gives the step another role", why, setting, again)
	// Only a controller notice the outbox still holds for the project could reach the controller
	// later, so a watch of what it was told lasts until the outbox holds none of the two kinds read.
	queued := func(name string) func() bool {
		return func() bool {
			var rows int
			if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox
				where kind = 'controller_notice' and split_part(issue, '-', 1) = split_part($1, '-', 1)
				and payload->>'kind' = any($2)`, r.key, []string{string(workerDied), string(record.CoreObligationControllerNotice)}).Scan(&rows); err != nil {
				t.Fatalf("%s: read the queued controller notices of %s's project: %v", name, r.key, err)
			}
			return rows == 0
		}
	}
	// toldOnce holds that the controller got the one core-obligation notice of a.2's refused start
	// and no worker-died.
	toldOnce := func(name string) {
		t.Helper()
		if died := told(workerDied); len(died) != 0 {
			t.Fatalf("%s: the controller got the worker-died notices %+v, want none: no claim failed", name, died)
		}
		got := told(record.CoreObligationControllerNotice)
		if len(got) != 1 || got[0].Reason != refusal || got[0].Obligation == nil || got[0].Obligation.Kind != "step" {
			t.Fatalf("%s: the controller's core-obligation notices = %+v, want one of the step obligation with reason %q", name, got, refusal)
		}
	}

	point = "step due with missing " + missing
	w.point(point, "in_progress", func() {
		mark := len(r.rt.Calls())
		w.openOwnTurn(firstA)
		r.implement(firstA, aStep)
		w.closeOwnTurn(firstA)
		var refused []string
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
			refused = startErrorsOfIssue(t, r.st.Pool(), r.key)
			return len(refused) > 0
		}) {
			t.Fatalf("%s: step a.2 recorded no refused start within %s; the daemon records %v", point, stepRecordsWait, w.recordTexts())
		}
		if len(refused) != 1 || refused[0] != refusal {
			t.Fatalf("%s: the start errors of %s = %q, want the one refusal %q", point, r.key, refused, refusal)
		}
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return len(told(record.CoreObligationControllerNotice)) > 0 }) {
			t.Fatalf("%s: the controller got no core-obligation notice of step a.2's refused start within %s", point, stepRecordsWait)
		}
		w.watch(point, "the publish of every queued controller notice of "+r.key+"'s project", queued(point), func() {
			toldOnce(point)
			for _, c := range w.records() {
				if c.Failure != nil || c.State == string(api.ClaimFailedToStart) || c.Role == planProber && c.Locator != nil {
					t.Fatalf("%s: the daemon records %s (failure %+v), want no failed claim and no process of %s", point, recordText(c), c.Failure, planProber)
				}
			}
			for _, call := range r.rt.Calls()[mark:] {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == planProber {
					t.Fatalf("%s: the runtime was asked to %s %s of role %s, want no launch of the lost role", point, call.Method, call.Spec.Claim, planProber)
				}
			}
		})
		if got := r.taskStates(); got["a"] != record.TaskRunning || got["b"] != record.TaskRunning {
			t.Fatalf("%s: tasks = %v, want a running at its refused step and b running", point, got)
		}
		if held := r.d.state().Issues[r.key].HoldReason; held != "" {
			t.Fatalf("%s: %s is held (%s) once step a.2's start was refused, want no hold", point, r.key, held)
		}
		w.note("step a.2's start refused on record: %s", refusal)
	})

	point = "repair missing " + missing
	w.point(point, "in_progress", func() {
		var version struct {
			Artifact struct{ ID string }  `json:"artifact"`
			Version  struct{ Number int } `json:"version"`
		}
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/artifacts", map[string]string{"name": "plan.md", "content": withRole(model)}, http.StatusCreated, &version)
		if version.Artifact.ID != artifact || version.Version.Number != 2 {
			t.Fatalf("%s: Dispatch wrote version %+v, want version 2 of %s", point, version, artifact)
		}
		if status, body := r.registerPlan(artifact, version.Version.Number); status != http.StatusOK {
			t.Fatalf("%s: register the repaired plan = %d %s, want 200", point, status, body)
		}
		agent, next := r.nextStep("the repaired step a.2")
		got := r.d.claim(agent.token)
		launch := lastLaunch(t, r.rt, agent.token)
		if next.task != "a" || next.place != 2 || got.Role != planProber || got.State != wordRunning || got.Locator == nil ||
			got.Failure != nil || launch.Model != model {
			t.Fatalf("%s: started task %s step %d with %s on model %q, want a.2 running on %s using %s", point, next.task, next.place,
				recordText(got), launch.Model, planProber, model)
		}
		if other := r.d.claim(firstB.token); other.State != wordRunning || incarnationOf(other) != original[firstB.token] {
			t.Fatalf("%s: repairing a.2 replaced the other task's process: %s", point, recordText(other))
		}
		w.watch(point, "the publish of every queued controller notice of "+r.key+"'s project", queued(point), func() { toldOnce(point) })
	})
}
