package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAnOperatorsSpawnIntoAPodThatCarriesNoExchangeIdentityWaitsForThePodsRound(t *testing.T) {
	t.Parallel()
	const (
		pod  = "pod-legion-208"
		role = claim.RoleImplementer
	)
	h := newHarness(t)
	clock := &turnClock{}
	h.supervisor.deps.Clock = clock
	body := spawnBody()
	body.Role = role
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
	if answered.State != string(ClaimStarting) {
		t.Fatalf("the spawn answered the %s %s, want it starting (written launching)", role, answered.State)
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
	h.ready(token, "ses_"+string(role), launched.Generation)
}

// An operator's spawn of the implementer whose launch GitHub refuses the role's token for
// (runtime.CredentialRefused) or cannot mint it for yet (runtime.CredentialWaits, here a rate limit
// that asks for a minute). The machine holds or waits the launch, charging nothing, and its decision
// answers no error, so the route answers a start that waits: 201 with the claim launching. The
// minute's retry launches the claim once GitHub mints the token.
func TestAnOperatorsSpawnWhoseGitHubTokenIsHeldOrWaitsIsLaunchedLater(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"refused": &runtime.CredentialRefused{Err: errors.New("the implement App's github_apps.implement.token_command released no installation on acme")},
		"waits":   &runtime.CredentialWaits{Err: errors.New("you have exceeded a secondary rate limit"), RetryAfter: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			const (
				role = claim.RoleImplementer
			)
			h := newHarness(t)
			clock := &turnClock{}
			h.supervisor.deps.Clock = clock
			body := spawnBody()
			body.Role = role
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
			if answered.State != string(ClaimStarting) {
				t.Fatalf("the spawn answered the %s %s, want it starting (written launching)", role, answered.State)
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
			h.ready(answered.Token, "ses_"+string(role), launched.Generation)
		})
	}
}
