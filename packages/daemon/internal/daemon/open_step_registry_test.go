package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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

// Both registered plans name a role that only the second step of task a needs.
// The first case drops a deployment role; the second drops a listed model of a
// plan role. In neither case should a task fail before that step is due. Task c,
// `tester`, needs a and b, so the plan has the one last task this release takes
// (plan.Supported's single sink).
func TestTheDaemonKeepsOpenStepsWhenADeploymentDropsARoleOrModel(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	t.Cleanup(func() {
		if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
			if err := os.WriteFile(filepath.Join(dir, "v-controller-registry-daemon.log"), []byte(logs.String()), 0o644); err != nil {
				t.Errorf("keep the registry proof's daemon log: %v", err)
			}
		}
	})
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
		if got := r.taskStates(); got["a"] != record.TaskRunning || got["b"] != record.TaskRunning {
			t.Fatalf("%s: tasks = %v, want both open steps running", point, got)
		}
		w.keptRunning(point, original)
	})

	const session = "v-controller-registry-controller"
	controller := claim.ControllerToken(r.project)
	registerProjectControllerAs(t, r.cfg.PostgresDSN, r.project, session)
	r.notices.holds(string(controller), session)
	topic := notify.RoleTopicPrefix + string(controller)
	failures := func() []record.Notice {
		var found []record.Notice
		for _, p := range r.notices.acceptedOn(topic) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(p.Payload), &notice); err != nil {
				t.Fatalf("decode the controller's notice: %v", err)
			}
			if notice.Kind == "worker-died" && notice.Role == planProber {
				found = append(found, notice)
			}
		}
		return found
	}
	if got := failures(); len(got) != 0 {
		t.Fatalf("before step a.2: the controller got %v, want no start failure", got)
	}
	point = "step due with missing " + missing
	w.point(point, "in_progress", func() {
		w.openOwnTurn(firstA)
		r.implement(firstA, aStep)
		w.closeOwnTurn(firstA)
		var failed api.OperatorClaim
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
			for _, c := range w.records() {
				if c.Role == planProber && c.State == "failed to start" {
					failed = c
					return true
				}
			}
			return false
		}) {
			t.Fatalf("%s: step a.2 did not record failed to start: %v", point, w.recordTexts())
		}
		detail := "the deployment no longer defines the role prober"
		why := "step 2 names the role prober, which the deployment no longer defines"
		if missing == "model" {
			detail = "the deployment no longer lists model prober-model for role prober"
			why = "step 2 names the role prober, whose model prober-model the deployment no longer lists; it lists retained-model"
		}
		if failed.Locator != nil || failed.Failure == nil || failed.Failure.Cause != "launch_refused" || failed.Failure.Detail != detail {
			t.Fatalf("%s: claim %s failure = %+v, want launch_refused %q and no process", point, failed.Token, failed.Failure, detail)
		}
		if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return len(failures()) > 0 }) {
			t.Fatalf("%s: the controller got no worker-died notice for step a.2", point)
		}
		want := r.key + " cannot start task a at step 2: " + why
		if got := failures(); len(got) != 1 || got[0].Reason != want || got[0].Failure == nil ||
			got[0].Failure.Cause != "launch_refused" || got[0].Failure.Detail != detail {
			t.Fatalf("%s: controller notices = %+v, want one launch refusal with reason %q", point, got, want)
		}
		w.note("%s failed to start: %s; controller notice: %s", failed.Token, detail, want)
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
		// Only a worker-died controller notice the outbox still holds for the project could reach
		// the controller as a second notice, so the watch lasts until the outbox holds none.
		queued := func() bool {
			var rows int
			if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from outbox
				where kind = 'controller_notice' and split_part(issue, '-', 1) = split_part($1, '-', 1)
				and payload->>'kind' = 'worker-died'`, r.key).Scan(&rows); err != nil {
				t.Fatalf("%s: read the queued worker-died notices of %s's project: %v", point, r.key, err)
			}
			return rows == 0
		}
		w.watch(point, "the publish of every queued worker-died controller notice of "+r.key+"'s project", queued, func() {
			if got := failures(); len(got) != 1 {
				t.Fatalf("%s: the controller got %d notices of one failed start, want one", point, len(got))
			}
		})
	})
}
