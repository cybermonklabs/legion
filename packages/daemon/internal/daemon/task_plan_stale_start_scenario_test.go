package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestALaunchNeedsTheCurrentPassAndTheTeamsAuthorityWhenItIsConfirmed follows one issue through the
// real daemon, the scratch Dispatch and a controlled runtime. The daemon reads an eligible task, and
// its launch confirmation is held before it reaches Dispatch. First the prerequisite's pass stops
// counting while the plan and the input attempt stay the same: Dispatch refuses the held confirmation
// and no process starts; once the pass counts again, the held attempt starts once. Then the next
// launch is held and the taking team loses its authority: Dispatch refuses it, and no process starts
// and no launch is recorded.
func TestALaunchNeedsTheCurrentPassAndTheTeamsAuthorityWhenItIsConfirmed(t *testing.T) {
	t.Parallel()
	gate := &staleStartGate{parked: make(chan string, 1), resume: make(chan struct{}, 1), answer: make(chan int, 2)}
	r, client := newObservedAttestationRig(t, gate.install, nil)
	takeRefusalPlanGrant(r, client)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(`:::plan_task{#inspect role="reviewer" merges="false"}
Inspect the starting revision.
:::

:::plan_task{#follow role="tester" needs=%q merges="false"}
Run the dependent checks.
:::

:::plan_task{#later role="reviewer" needs=%q merges="false"}
Read the dependent checks.
:::
`, block+"inspect", block+"follow"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	head := r.repo.Head(t, "main")
	inspect := takeAttestationTask(r, client, "inspect", claim.RoleReviewer, "", 0)
	selected := readTypedPlan(t, client, r.key)
	requireTaskNotStarted(r, selected, "follow")
	requireTaskNotStarted(r, selected, "later")

	gate.armed.Store(true)
	pass := inspect.submit(t, client, report.Facts{Summary: "The prerequisite passes", Commit: head, Verdict: "pass", Body: `{}`})
	inspect.worker.endTurn()
	held := testwait.Receive(t, "the dependent's launch confirmation before it reaches Dispatch", gate.parked)
	before := readTypedPlan(t, client, r.key)
	follow := typedPlanSlot(t, before, "follow")
	t.Run("the daemon read the dependent as eligible on the standing pass", func(t *testing.T) {
		if follow.Attempt != held || !follow.LaunchReady || len(attestationAttempt(t, before, held).Launches) != 0 ||
			!attestationAttempt(t, before, pass.Run).PassStands {
			t.Fatalf("the held confirmation does not name the eligible dependent: slot %+v, attempt %+v", follow, attestationAttempt(t, before, held))
		}
		requireAttestationInputs(t, before, held, []dispatch.WorkflowInput{{Attempt: pass.Run}})
	})
	if t.Failed() {
		t.FailNow()
	}
	changePass := func(from, to string) {
		t.Helper()
		result, err := attestationProvider(r).Exec(t.Context(), `update workflow_run_reports set task_decision = $1
			where issue_key = $2 and run_id = $3 and id = $4 and task_decision = $5`, to, r.key, pass.Run, pass.ID, from)
		if err != nil || result.RowsAffected() != 1 {
			t.Fatalf("change the prerequisite's stored verdict from %s to %s: %v, %v", from, to, result, err)
		}
	}
	changePass("pass", "waiting")
	t.Run("only the required pass stopped counting", func(t *testing.T) {
		changed := readTypedPlan(t, client, r.key)
		input, slot := attestationAttempt(t, changed, pass.Run), typedPlanSlot(t, changed, "follow")
		if !reflect.DeepEqual(before.Plan, changed.Plan) || slot.Attempt != held || slot.ReadinessRevision != follow.ReadinessRevision ||
			input.Report == nil || input.Report.ID != pass.ID || input.PassStands || slot.LaunchReady {
			t.Fatalf("the revocation changed more than the standing pass: plan %+v, dependent %+v, input %+v", changed.Plan, slot, input)
		}
	})
	t.Run("a start after the required pass stops counting is refused and starts nothing", func(t *testing.T) {
		gate.requireRefused(t, r, client, "the stale prerequisite", held, claim.RoleTester, 0)
	})
	if t.Failed() {
		t.FailNow()
	}
	r.d.stop()
	changePass("waiting", "pass")
	r.restartAttestation()
	dependent := takeAttestationTask(r, client, "follow", claim.RoleTester, "", 0)
	t.Run("the restored pass starts the held attempt once", func(t *testing.T) {
		restored := readTypedPlan(t, client, r.key)
		if dependent.start.Run != held || !attestationAttempt(t, restored, pass.Run).PassStands ||
			len(attestationAttempt(t, restored, held).Launches) != 1 || taskRoleRuntimeStarts(r, claim.RoleTester) != 1 {
			t.Fatalf("the restored pass started %s with %d tester processes, want the held attempt %s started once: %+v",
				dependent.start.Run, taskRoleRuntimeStarts(r, claim.RoleTester), held, dependent.saved)
		}
	})
	if t.Failed() {
		t.FailNow()
	}

	reviewers := taskRoleRuntimeStarts(r, claim.RoleReviewer)
	gate.armed.Store(true)
	dependent.submit(t, client, report.Facts{Summary: "The dependent checks pass", Commit: head, Verdict: "pass", Body: `{}`})
	dependent.worker.endTurn()
	next := testwait.Receive(t, "the next launch confirmation before it reaches Dispatch", gate.parked)
	eligible := readTypedPlan(t, client, r.key)
	later := typedPlanSlot(t, eligible, "later")
	owner := eligible.PlanTask
	if later.Attempt != next || !later.LaunchReady || owner == nil || owner.Attempt == "" ||
		owner.TeamRun != attestationAttempt(t, eligible, next).TeamRun {
		t.Fatalf("the held confirmation does not name the eligible task of the plan's team: slot %+v, grant %+v", later, owner)
	}
	closed, err := client.CloseTaskRelease(t.Context(), r.key, owner.Key, dispatch.TaskReleaseClose{TeamRun: owner.TeamRun, Attempt: owner.Attempt})
	if err != nil || closed.ClosedAt == nil {
		t.Fatalf("remove the taking team's authority: %+v (%v)", closed, err)
	}
	t.Run("only the team's authority was removed", func(t *testing.T) {
		removed := readTypedPlan(t, client, r.key)
		slot := typedPlanSlot(t, removed, "later")
		if !reflect.DeepEqual(eligible.Plan, removed.Plan) || slot.Attempt != next || slot.ReadinessRevision != later.ReadinessRevision ||
			removed.PlanTask == nil || removed.PlanTask.ClosedAt == nil {
			t.Fatalf("the removal changed more than the team's authority: plan %+v, task %+v, grant %+v", removed.Plan, slot, removed.PlanTask)
		}
	})
	t.Run("a start after the team lost its authority is refused and starts nothing", func(t *testing.T) {
		gate.requireRefused(t, r, client, "the lost authority", next, claim.RoleReviewer, reviewers)
	})
}

type staleStartGate struct {
	armed  atomic.Bool
	parked chan string
	resume chan struct{}
	answer chan int
}

func (g *staleStartGate) install(r *tasksRig) {
	t := r.t
	issue := r.key
	target, err := url.Parse(r.dispatch.base)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	paused := httputil.NewSingleHostReverseProxy(target)
	paused.ModifyResponse = func(response *http.Response) error {
		g.answer <- response.StatusCode
		return nil
	}
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		runPath, matches := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"+issue+"/runs/")
		attempt, launch, confirmation := strings.Cut(runPath, "/launches/")
		if req.Method != http.MethodPut || !matches || !confirmation || attempt == "" ||
			launch == "" || strings.Contains(launch, "/") || !g.armed.CompareAndSwap(true, false) {
			forward.ServeHTTP(w, req)
			return
		}
		g.parked <- attempt
		select {
		case <-g.resume:
			paused.ServeHTTP(w, req)
		case <-req.Context().Done():
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(proxy.Close)
	r.dispatch.acceptProofsAt(proxy.URL)
	r.cfg.DispatchURL = proxy.URL
}

func (g *staleStartGate) requireRefused(t *testing.T, r *tasksRig, client *dispatch.HTTPClient, lost, attempt string, role claim.Role, starts int) {
	t.Helper()
	g.resume <- struct{}{}
	if got := testwait.Receive(t, "Dispatch's answer to the held confirmation", g.answer); got != http.StatusConflict {
		t.Errorf("Dispatch answered HTTP %d to the held confirmation of %s after %s, want 409", got, attempt, lost)
	}
	testwait.Eventually(t, "the daemon to settle the held confirmation of "+attempt, func() bool {
		if taskRoleRuntimeStarts(r, role) != starts {
			return true
		}
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, "Dispatch refused a task launch") && strings.Contains(line, attempt) {
				return true
			}
		}
		return false
	})
	r.d.stop()
	if got := taskRoleRuntimeStarts(r, role); got != starts {
		t.Errorf("the runtime started %d %s processes after %s, want %d", got-starts, role, lost, 0)
	}
	if launches := attestationAttempt(t, readTypedPlan(t, client, r.key), attempt).Launches; len(launches) != 0 {
		t.Errorf("Dispatch recorded a launch of attempt %s after %s: %+v", attempt, lost, launches)
	}
}
