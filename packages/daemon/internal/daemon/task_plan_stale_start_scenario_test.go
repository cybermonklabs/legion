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
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestALaunchNeedsTheCurrentPassAndTheTeamsAuthorityWhenItIsConfirmed follows two issues through
// the real daemon, the scratch Dispatch and a controlled runtime. In each, the daemon reads the
// dependent task as eligible on its prerequisite's pass, and its launch confirmation is held before
// it reaches Dispatch. In the first, the prerequisite's pass stops counting while the plan and the
// input attempt stay the same: Dispatch refuses the held confirmation and no process starts; once the
// pass counts again, the held attempt starts once. In the second, the taking team loses its
// authority: Dispatch refuses the held confirmation, no process starts and no launch is recorded.
func TestALaunchNeedsTheCurrentPassAndTheTeamsAuthorityWhenItIsConfirmed(t *testing.T) {
	t.Parallel()
	t.Run("the required pass stops counting", func(t *testing.T) {
		t.Parallel()
		s := newStaleStart(t)
		changePass := func(from, to string) {
			t.Helper()
			result, err := attestationProvider(s.r).Exec(t.Context(), `update workflow_run_reports set task_decision = $1
				where issue_key = $2 and run_id = $3 and id = $4 and task_decision = $5`, to, s.r.key, s.pass.Run, s.pass.ID, from)
			if err != nil || result.RowsAffected() != 1 {
				t.Fatalf("change the prerequisite's stored verdict from %s to %s: %v, %v", from, to, result, err)
			}
		}
		changePass("pass", "waiting")
		t.Run("only the required pass stopped counting", func(t *testing.T) {
			changed := readTypedPlan(t, s.client, s.r.key)
			input, slot := attestationAttempt(t, changed, s.pass.Run), typedPlanSlot(t, changed, "follow")
			if !reflect.DeepEqual(s.before.Plan, changed.Plan) || slot.Attempt != s.held || slot.ReadinessRevision != s.follow.ReadinessRevision ||
				input.Report == nil || input.Report.ID != s.pass.ID || input.PassStands || slot.LaunchReady {
				t.Fatalf("the revocation changed more than the standing pass: plan %+v, dependent %+v, input %+v", changed.Plan, slot, input)
			}
		})
		t.Run("a start after the required pass stops counting is refused and starts nothing", func(t *testing.T) {
			s.gate.requireRefused(t, s.r, s.client, "the stale prerequisite", s.held, claim.RoleTester, 0)
		})
		if t.Failed() {
			t.FailNow()
		}
		changePass("waiting", "pass")
		s.r.restartAttestation()
		dependent := takeAttestationTask(s.r, s.client, "follow", claim.RoleTester, "", 0)
		t.Run("the restored pass starts the held attempt once", func(t *testing.T) {
			restored := readTypedPlan(t, s.client, s.r.key)
			if dependent.start.Run != s.held || !attestationAttempt(t, restored, s.pass.Run).PassStands ||
				len(attestationAttempt(t, restored, s.held).Launches) != 1 || taskRoleRuntimeStarts(s.r, claim.RoleTester) != 1 {
				t.Fatalf("the restored pass started %s with %d tester processes, want the held attempt %s started once: %+v",
					dependent.start.Run, taskRoleRuntimeStarts(s.r, claim.RoleTester), s.held, dependent.saved)
			}
		})
	})
	t.Run("the taking team loses its authority", func(t *testing.T) {
		t.Parallel()
		s := newStaleStart(t)
		owner := s.before.PlanTask
		if owner == nil || owner.Attempt == "" || owner.TeamRun != attestationAttempt(t, s.before, s.held).TeamRun {
			t.Fatalf("the held confirmation does not belong to the plan's team: grant %+v, attempt %+v", owner, attestationAttempt(t, s.before, s.held))
		}
		closed, err := s.client.CloseTaskRelease(t.Context(), s.r.key, owner.Key, dispatch.TaskReleaseClose{TeamRun: owner.TeamRun, Attempt: owner.Attempt})
		if err != nil || closed.ClosedAt == nil {
			t.Fatalf("remove the taking team's authority: %+v (%v)", closed, err)
		}
		t.Run("only the team's authority was removed", func(t *testing.T) {
			removed := readTypedPlan(t, s.client, s.r.key)
			slot := typedPlanSlot(t, removed, "follow")
			if !reflect.DeepEqual(s.before.Plan, removed.Plan) || slot.Attempt != s.held || slot.ReadinessRevision != s.follow.ReadinessRevision ||
				!attestationAttempt(t, removed, s.pass.Run).PassStands || removed.PlanTask == nil || removed.PlanTask.ClosedAt == nil {
				t.Fatalf("the removal changed more than the team's authority: plan %+v, task %+v, grant %+v", removed.Plan, slot, removed.PlanTask)
			}
		})
		t.Run("a start after the team lost its authority is refused and starts nothing", func(t *testing.T) {
			s.gate.requireRefused(t, s.r, s.client, "the lost authority", s.held, claim.RoleTester, 0)
		})
	})
}

type staleStart struct {
	r      *tasksRig
	client *dispatch.HTTPClient
	gate   *staleStartGate
	pass   report.Receipt
	held   string
	before dispatch.WorkflowSnapshot
	follow dispatch.WorkflowTaskSlot
}

func newStaleStart(t *testing.T) *staleStart {
	t.Helper()
	s := &staleStart{gate: &staleStartGate{parked: make(chan string, 1), resume: make(chan struct{}, 1), answer: make(chan int, 1)}}
	s.r, s.client = newObservedAttestationRig(t, s.gate.install, nil)
	r := s.r
	takeRefusalPlanGrant(r, s.client)
	artifact := publishRefusalPlan(r, refusalPlanWriter(r), "", 1, fmt.Sprintf(`:::plan_task{#inspect role="reviewer" merges="false"}
Inspect the starting revision.
:::

:::plan_task{#follow role="tester" needs=%q merges="false"}
Run the dependent checks.
:::
`, "dispatch://"+r.key+"/artifact/plan-md#b-inspect"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("select the plan: HTTP %d %s", status, body)
	}
	approveTypedPlan(r)
	head := r.repo.Head(t, "main")
	inspect := takeAttestationTask(r, s.client, "inspect", claim.RoleReviewer, "", 0)
	requireTaskNotStarted(r, readTypedPlan(t, s.client, r.key), "follow")
	s.gate.armed.Store(true)
	s.pass = inspect.submit(t, s.client, report.Facts{Summary: "The prerequisite passes", Commit: head, Verdict: "pass", Body: `{}`})
	inspect.worker.endTurn()
	s.held = testwait.Receive(t, "the dependent's launch confirmation before it reaches Dispatch", s.gate.parked)
	s.before = readTypedPlan(t, s.client, r.key)
	s.follow = typedPlanSlot(t, s.before, "follow")
	t.Run("the daemon read the dependent as eligible on the standing pass", func(t *testing.T) {
		if s.follow.Attempt != s.held || !s.follow.LaunchReady || len(attestationAttempt(t, s.before, s.held).Launches) != 0 ||
			!attestationAttempt(t, s.before, s.pass.Run).PassStands {
			t.Fatalf("the held confirmation does not name the eligible dependent: slot %+v, attempt %+v", s.follow, attestationAttempt(t, s.before, s.held))
		}
		requireAttestationInputs(t, s.before, s.held, []dispatch.WorkflowInput{{Attempt: s.pass.Run}})
	})
	if t.Failed() {
		t.FailNow()
	}
	return s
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
	if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
		if taskRoleRuntimeStarts(r, role) != starts {
			return true
		}
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, "Dispatch refused a task launch") && strings.Contains(line, attempt) {
				return true
			}
		}
		return false
	}) {
		t.Errorf("the daemon logged no refusal of the held confirmation of %s after %s within 15s", attempt, lost)
	}
	r.d.stop()
	if got := taskRoleRuntimeStarts(r, role); got != starts {
		t.Errorf("the runtime started %d %s processes after %s, want %d", got-starts, role, lost, 0)
	}
	if launches := attestationAttempt(t, readTypedPlan(t, client, r.key), attempt).Launches; len(launches) != 0 {
		t.Errorf("Dispatch recorded a launch of attempt %s after %s: %+v", attempt, lost, launches)
	}
}
