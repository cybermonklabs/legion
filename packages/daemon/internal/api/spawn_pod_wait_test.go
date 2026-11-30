package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// An operator's spawn into its issue's pod while the runtime refuses the launch with the wait for
// the pod's update round, naming the pod (runtime.ErrAwaitingPodRound with the pod), in each of
// the two ways it refuses one: the spawn of the checker, a role the deployment defines, into a
// pod built before the deployment defined it (runtime.AwaitsPodUpdate); and the spawn of the
// implementer into a pod that carries no exchange identity under dispatch_token_broker with no
// transition token (the Sandbox runtime's dispatchCredential), a path main had before this branch,
// where the route answered the refusal 500 and dropped the task. The machine charges nothing and
// tries the launch again every minute. The route answers that wait as a start that waits, 201
// with the claim launching on the pod it waits on, and queues the spawn's task on that claim. A
// second spawn of it finds the claim launching. Once the pod can run the role, the minute's retry
// launches the claim, and its agent, at its ready, is sent the task the spawn carried. The control
// is the route as it stood: it answered the wait 500, as a launch that failed, and returned before
// the task, so the claim waited with no task and its agent was sent nothing.
func TestAnOperatorsSpawnIntoAPodBuiltBeforeItsRoleWaitsAndKeepsItsTask(t *testing.T) {
	const (
		pod  = "pod-legion-208"
		task = "Check the change against its plan and report pass or fail."
	)
	for _, tc := range []struct {
		name   string
		role   claim.Role
		refuse func(locator runtime.Locator, issue string, role claim.Role) error
	}{
		{name: "a pod built before the deployment defined the role", role: "checker", refuse: runtime.AwaitsPodUpdate},
		{name: "a pod that carries no exchange identity", role: claim.RoleImplementer,
			refuse: func(locator runtime.Locator, _ string, _ claim.Role) error {
				return fmt.Errorf("launch %s: %w", locator.Claim, &runtime.AwaitingPodRound{Pod: locator,
					Reason: "pod sandbox-legion-208 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it"})
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessIn(t, true, checkerDeployment())
			clock := &turnClock{}
			h.supervisor.deps.Clock = clock
			body := spawnBody()
			body.Role, body.Task = tc.role, task
			noDraw := func(context.Context, pgx.Tx) error { return nil }
			if _, err := h.store.OpenOperatorTreeLifecycle(t.Context(), testProject, body.Tree, noDraw); err != nil {
				t.Fatalf("open the tree for the %s: %v", tc.role, err)
			}
			var refused atomic.Bool
			refused.Store(true)
			h.runtime.OnSpawn = func(context.Context) error {
				if !refused.Load() {
					return nil
				}
				spawns := h.runtime.CallsOf("Spawn")
				spec := spawns[len(spawns)-1].Spec
				return tc.refuse(runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim,
					Incarnation: runtime.SandboxIncarnation(pod, spec.Generation), Sandbox: &runtime.SandboxLocator{Namespace: "legion",
						Name: "sandbox-legion-208", PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}},
					body.Issue, tc.role)
			}

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("the spawn of the %s into %s = %d, want 201: the launch waits for the pod's round; body %s",
					tc.role, tc.name, recorder.Code, recorder.Body)
			}
			var answered OperatorClaim
			decodeInto(t, recorder, &answered)
			if answered.State != string(supervise.StateLaunching) || answered.Pending == nil || answered.Pending.Task != task {
				t.Fatalf("the spawn answered the %s %s holding %+v, want it launching and holding the spawn's task", tc.role, answered.State, answered.Pending)
			}
			token := answered.Token
			m, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatalf("the spawn left no machine of %s", token)
			}
			waiting := m.View().Claim
			if waiting.Budgets.LaunchFailures != 0 || waiting.Locator != nil || waiting.AwaitsPod == nil || waiting.AwaitsPod.Sandbox.PodUID != pod {
				t.Fatalf("after the spawn the %s has %d launch failures, process %+v, waiting on %+v; want nothing charged, no process and the pod %s",
					tc.role, waiting.Budgets.LaunchFailures, waiting.Locator, waiting.AwaitsPod, pod)
			}
			wantRefusal(t, h.operator(http.MethodPost, "/legion/v1/operator/claims", body), http.StatusConflict,
				"spawn refused: the claim is launching (the claim is already launched)")

			refused.Store(false)
			if fired := clock.fire(time.Minute); fired == 0 {
				t.Fatal("no minute's retry of the refused launch was armed")
			}
			launched := m.View().Claim
			if launched.Locator == nil || launched.Budgets.LaunchFailures != 0 {
				t.Fatalf("after the retry the %s is %s with process %+v and %d launch failures, want it launched and nothing charged",
					tc.role, launched.State, launched.Locator, launched.Budgets.LaunchFailures)
			}
			conn := connected(h, token)
			h.ready(token, "ses_"+string(tc.role), launched.Generation)
			settled(h, token)
			prompts := conn.Prompts()
			if len(prompts) != 1 || !strings.Contains(prompts[0].Message, task) {
				t.Fatalf("the %s's agent was sent %#v at its ready, want the one task the spawn carried", tc.role, prompts)
			}
		})
	}
}
