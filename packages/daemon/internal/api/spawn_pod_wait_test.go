package api

import (
	"context"
	"errors"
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

// An operator's spawn of the implementer into its issue's pod while the runtime refuses the
// launch with the wait for the pod's update round, naming the pod (runtime.ErrAwaitingPodRound
// with the pod): the pod carries no exchange identity under dispatch_token_broker with no
// transition token (the Sandbox runtime's dispatchCredential). The machine charges nothing and
// tries the launch again every minute. The route answers that wait as a start that waits, 201
// with the claim launching on the pod it waits on, and queues the spawn's task on that claim. A
// second spawn of it finds the claim launching. Once the pod can run the role, the minute's retry
// launches the claim, and its agent, at its ready, is sent the task the spawn carried. The control
// is the route as it stood: it answered the wait 500, as a launch that failed, and returned before
// the task, so the claim waited with no task and its agent was sent nothing.
func TestAnOperatorsSpawnIntoAPodThatCarriesNoExchangeIdentityKeepsItsTask(t *testing.T) {
	const (
		pod  = "pod-legion-208"
		task = "Check the change against its plan and report pass or fail."
		role = claim.RoleImplementer
	)
	h := newHarness(t)
	clock := &turnClock{}
	h.supervisor.deps.Clock = clock
	body := spawnBody()
	body.Role, body.Task = role, task
	noDraw := func(context.Context, pgx.Tx) error { return nil }
	if _, err := h.store.OpenOperatorTreeLifecycle(t.Context(), testProject, body.Tree, noDraw); err != nil {
		t.Fatalf("open the tree for the %s: %v", role, err)
	}
	var refused atomic.Bool
	refused.Store(true)
	h.runtime.OnSpawn = func(context.Context) error {
		if !refused.Load() {
			return nil
		}
		spawns := h.runtime.CallsOf("Spawn")
		spec := spawns[len(spawns)-1].Spec
		locator := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim,
			Incarnation: runtime.SandboxIncarnation(pod, spec.Generation), Sandbox: &runtime.SandboxLocator{Namespace: "legion",
				Name: "sandbox-legion-208", PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}}
		return fmt.Errorf("launch %s: %w", locator.Claim, &runtime.AwaitingPodRound{Pod: locator,
			Reason: "pod sandbox-legion-208 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it"})
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("the spawn of the %s into a pod that carries no exchange identity = %d, want 201: the launch waits for the pod's round; body %s",
			role, recorder.Code, recorder.Body)
	}
	var answered OperatorClaim
	decodeInto(t, recorder, &answered)
	if answered.State != string(supervise.StateLaunching) || answered.Pending == nil || answered.Pending.Task != task {
		t.Fatalf("the spawn answered the %s %s holding %+v, want it launching and holding the spawn's task", role, answered.State, answered.Pending)
	}
	token := answered.Token
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("the spawn left no machine of %s", token)
	}
	waiting := m.View().Claim
	if waiting.Budgets.LaunchFailures != 0 || waiting.Locator != nil || waiting.AwaitsPod == nil || waiting.AwaitsPod.Sandbox.PodUID != pod {
		t.Fatalf("after the spawn the %s has %d launch failures, process %+v, waiting on %+v; want nothing charged, no process and the pod %s",
			role, waiting.Budgets.LaunchFailures, waiting.Locator, waiting.AwaitsPod, pod)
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
			role, launched.State, launched.Locator, launched.Budgets.LaunchFailures)
	}
	conn := connected(h, token)
	h.ready(token, "ses_"+string(role), launched.Generation)
	settled(h, token)
	prompts := conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, task) {
		t.Fatalf("the %s's agent was sent %#v at its ready, want the one task the spawn carried", role, prompts)
	}
}

// An operator's spawn of the implementer whose launch GitHub refuses the role's token for
// (runtime.CredentialRefused) or cannot mint it for yet (runtime.CredentialWaits, here a rate limit
// that asks for a minute). The machine holds or waits the launch, charging nothing, and its decision
// answers no error, so the route answers a start that waits: 201 with the claim launching, holding
// the spawn's task. The minute's retry launches the claim once GitHub mints the token, and its
// agent, at its ready, is sent the task the spawn carried. The control is the decision that
// answered GitHub's answer as its error: the route answered 500 and returned before the task.
func TestAnOperatorsSpawnWhoseGitHubTokenIsHeldOrWaitsKeepsItsTask(t *testing.T) {
	for name, refusal := range map[string]error{
		"refused": &runtime.CredentialRefused{Err: errors.New("the implement App's github_apps.implement.token_command released no installation on acme")},
		"waits":   &runtime.CredentialWaits{Err: errors.New("you have exceeded a secondary rate limit"), RetryAfter: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			const (
				task = "Implement the change and open its pull request."
				role = claim.RoleImplementer
			)
			h := newHarness(t)
			clock := &turnClock{}
			h.supervisor.deps.Clock = clock
			body := spawnBody()
			body.Role, body.Task = role, task
			noDraw := func(context.Context, pgx.Tx) error { return nil }
			if _, err := h.store.OpenOperatorTreeLifecycle(t.Context(), testProject, body.Tree, noDraw); err != nil {
				t.Fatalf("open the tree for the %s: %v", role, err)
			}
			var minted atomic.Bool
			h.runtime.OnSpawn = func(context.Context) error {
				if minted.Load() {
					return nil
				}
				spawns := h.runtime.CallsOf("Spawn")
				return fmt.Errorf("spawn %s: write the github credential: %w", spawns[len(spawns)-1].Spec.Claim, refusal)
			}

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
			if recorder.Code != http.StatusCreated {
				t.Fatalf("the spawn whose GitHub token is %s = %d, want 201: the launch waits; body %s", name, recorder.Code, recorder.Body)
			}
			var answered OperatorClaim
			decodeInto(t, recorder, &answered)
			if answered.State != string(supervise.StateLaunching) || answered.Pending == nil || answered.Pending.Task != task {
				t.Fatalf("the spawn answered the %s %s holding %+v, want it launching and holding the spawn's task", role, answered.State, answered.Pending)
			}
			m, ok := h.supervisor.Machine(answered.Token)
			if !ok {
				t.Fatalf("the spawn left no machine of %s", answered.Token)
			}
			if waiting := m.View().Claim; waiting.Budgets.LaunchFailures != 0 || waiting.Locator != nil {
				t.Fatalf("the claim whose GitHub token is %s has %d launch failures and process %v, want none charged and no process", name, waiting.Budgets.LaunchFailures, waiting.Locator)
			}

			minted.Store(true)
			if fired := clock.fire(time.Minute); fired == 0 {
				t.Fatal("no minute's retry of the launch was armed")
			}
			launched := m.View().Claim
			if launched.Locator == nil || launched.Budgets.LaunchFailures != 0 {
				t.Fatalf("the minute's retry left the claim with process %v and %d launch failures, want it launched, charged nothing", launched.Locator, launched.Budgets.LaunchFailures)
			}
			conn := connected(h, answered.Token)
			h.ready(answered.Token, "ses_"+string(role), launched.Generation)
			settled(h, answered.Token)
			if prompts := conn.Prompts(); len(prompts) != 1 || !strings.Contains(prompts[0].Message, task) {
				t.Fatalf("the %s's agent was sent %#v at its ready, want the one task the spawn carried", role, prompts)
			}
		})
	}
}

// An operator's spawn of the checker, a role the deployment defines, into its issue's pod built
// before the deployment defined it: the runtime refuses the launch with the wait for the pod's
// update round, naming the pod (runtime.AwaitsPodUpdate, an AwaitingPodRound too). The machine
// charges nothing and tries the launch again every minute. The route answers that wait as a start
// that waits, 201 with the claim launching on the pod it waits on, and queues the spawn's task on
// that claim. A second spawn of it finds the claim launching. Once the pod can run the role, the
// minute's retry launches the claim, and its agent, at its ready, is sent the task the spawn
// carried. The control is the route without waitsForPodRound: it answers the wait 500, as a
// launch that failed, and returns before the task, so the claim waits with no task and its agent
// is sent nothing. TestAnOperatorsSpawnIntoAPodThatCarriesNoExchangeIdentityKeepsItsTask holds the
// other way the runtime refuses such a launch.
func TestAnOperatorsSpawnIntoAPodBuiltBeforeItsRoleWaitsAndKeepsItsTask(t *testing.T) {
	const (
		pod  = "pod-legion-208"
		task = "Check the change against its plan and report pass or fail."
		role = claim.Role("checker")
	)
	h := newHarnessIn(t, true, checkerDeployment())
	clock := &turnClock{}
	h.supervisor.deps.Clock = clock
	body := spawnBody()
	body.Role, body.Task = role, task
	noDraw := func(context.Context, pgx.Tx) error { return nil }
	if _, err := h.store.OpenOperatorTreeLifecycle(t.Context(), testProject, body.Tree, noDraw); err != nil {
		t.Fatalf("open the tree for the %s: %v", role, err)
	}
	var refused atomic.Bool
	refused.Store(true)
	h.runtime.OnSpawn = func(context.Context) error {
		if !refused.Load() {
			return nil
		}
		spawns := h.runtime.CallsOf("Spawn")
		spec := spawns[len(spawns)-1].Spec
		return runtime.AwaitsPodUpdate(runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: spec.Claim,
			Incarnation: runtime.SandboxIncarnation(pod, spec.Generation), Sandbox: &runtime.SandboxLocator{Namespace: "legion",
				Name: "sandbox-legion-208", PodUID: pod, Container: runtime.IssuePodContainer, Generation: spec.Generation}},
			body.Issue, string(role))
	}

	recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", body)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("the spawn of the %s into a pod built before the deployment defined it = %d, want 201: the launch waits for the pod's round; body %s",
			role, recorder.Code, recorder.Body)
	}
	var answered OperatorClaim
	decodeInto(t, recorder, &answered)
	if answered.State != string(supervise.StateLaunching) || answered.Pending == nil || answered.Pending.Task != task {
		t.Fatalf("the spawn answered the %s %s holding %+v, want it launching and holding the spawn's task", role, answered.State, answered.Pending)
	}
	token := answered.Token
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("the spawn left no machine of %s", token)
	}
	waiting := m.View().Claim
	if waiting.Budgets.LaunchFailures != 0 || waiting.Locator != nil || waiting.AwaitsPod == nil || waiting.AwaitsPod.Sandbox.PodUID != pod {
		t.Fatalf("after the spawn the %s has %d launch failures, process %+v, waiting on %+v; want nothing charged, no process and the pod %s",
			role, waiting.Budgets.LaunchFailures, waiting.Locator, waiting.AwaitsPod, pod)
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
			role, launched.State, launched.Locator, launched.Budgets.LaunchFailures)
	}
	conn := connected(h, token)
	h.ready(token, "ses_"+string(role), launched.Generation)
	settled(h, token)
	prompts := conn.Prompts()
	if len(prompts) != 1 || !strings.Contains(prompts[0].Message, task) {
		t.Fatalf("the %s's agent was sent %#v at its ready, want the one task the spawn carried", role, prompts)
	}
}
