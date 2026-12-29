package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

var (
	causeRecordedAt = time.Date(2026, 11, 21, 4, 3, 34, 0, time.UTC)
	causeReadyAt    = causeRecordedAt.Add(time.Hour)
)

type steppedClock struct {
	stillClock
	mu  sync.Mutex
	now time.Time
}

func (c *steppedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *steppedClock) set(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = now
}

func newSteppedHarness(t *testing.T) (*harness, *steppedClock) {
	t.Helper()
	h := newHarness(t)
	clock := &steppedClock{now: causeRecordedAt}
	h.supervisor.deps.Clock = clock
	return h, clock
}

func servedClaimView(t *testing.T, c supervise.Claim) map[string]any {
	t.Helper()
	state := State{Issues: map[string]Issue{"LEGION-209": {
		Key: "LEGION-209", Tree: "LEGION-209",
		Workers: map[claim.Role]PhaseView{claim.RoleImplementer: {Claim: ClaimViewOf(c)}},
	}}}
	views := claimViews(t, stateFrom(t, state, "192.0.2.1:41000", []supervise.Claim{c}))
	if len(views) != 1 {
		t.Fatalf("the state of one claim carries %d claim views, want 1: %v", len(views), views)
	}
	return views[0]
}

func listedClaimKeys(t *testing.T, h *harness, token claim.Token) map[string]any {
	t.Helper()
	recorder := h.operator(http.MethodGet, "/legion/v1/operator/claims", nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("list the claims = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var list struct {
		Claims []map[string]any `json:"claims"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the claim listing %s: %v", recorder.Body, err)
	}
	for _, c := range list.Claims {
		if c["token"] == string(token) {
			return c
		}
	}
	t.Fatalf("the listing carries no %s: %s", token, recorder.Body)
	return nil
}

func wantTimeKey(t *testing.T, what string, view map[string]any, key string, want time.Time) {
	t.Helper()
	raw, carried := view[key]
	if !carried {
		t.Errorf("%s carries no %s, want %s: %v", what, key, want.Format(time.RFC3339), view)
		return
	}
	text, _ := raw.(string)
	got, err := time.Parse(time.RFC3339, text)
	if err != nil || !got.Equal(want) {
		t.Errorf("%s carries %s %v, want the RFC 3339 time %s", what, key, raw, want.Format(time.RFC3339))
	}
}

func wantNoKeys(t *testing.T, what string, view map[string]any, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if value, carried := view[key]; carried {
			t.Errorf("%s carries %s %v, want no such key", what, key, value)
		}
	}
}

func TestALastDeathCarriesItsTime(t *testing.T) {
	t.Parallel()
	h, clock := newSteppedHarness(t)
	token, _ := h.launch("LEGION-209", claim.RoleImplementer)
	h.ready(token, "ses_implementer", 1)
	m, _ := h.supervisor.Machine(token)
	const detail = "pod legion-legion-209 (uid 8fdd52cc) ended: init container workspace-init exited 1"
	if err := m.Handle(h.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *m.Claim().Locator, Kind: runtime.Gone, At: causeRecordedAt.Add(-time.Minute), Detail: detail}}); err != nil {
		t.Fatalf("the death of %s: %v", token, err)
	}
	relaunched := m.Claim().Generation
	if relaunched < 2 {
		t.Fatalf("the dead claim is at generation %d, want the relaunch the death raised", relaunched)
	}

	clock.set(causeReadyAt)
	h.ready(token, "ses_implementer", relaunched)

	stored := h.stored(token)
	if stored.LastDeathCause == "" {
		t.Fatalf("the stored claim records no death cause after the death: %+v", stored)
	}
	for what, view := range map[string]map[string]any{
		"the state's claim view":    servedClaimView(t, stored),
		"the operator's claim view": listedClaimKeys(t, h, token),
	} {
		if view["lastDeathCause"] != stored.LastDeathCause {
			t.Errorf("%s carries lastDeathCause %v, want %q", what, view["lastDeathCause"], stored.LastDeathCause)
		}
		wantTimeKey(t, what, view, "lastDeathAt", causeRecordedAt)
		wantTimeKey(t, what, view, "lastReady", causeReadyAt)
		wantNoKeys(t, what, view, "lastStartFailure", "lastStartFailureAt")
	}
}

func TestALastStartFailureCarriesItsTimeUntilReady(t *testing.T) {
	t.Parallel()
	h, clock := newSteppedHarness(t)
	token, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, "LEGION-209", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of LEGION-209: %v", err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	h.runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("the launcher refused the start: the pod was not ready within the worker boot timeout")})
	if err := m.Handle(h.ctx, supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("spawn %s: %v", token, err)
	}

	waiting := h.stored(token)
	if waiting.State != supervise.StateLaunching || waiting.LastStartFailure == "" {
		t.Fatalf("%s is %s with start failure %q, want it launching after the refused try, the refusal kept", token, waiting.State, waiting.LastStartFailure)
	}
	for what, view := range map[string]map[string]any{
		"the state's claim view":    servedClaimView(t, waiting),
		"the operator's claim view": listedClaimKeys(t, h, token),
	} {
		if view["lastStartFailure"] != waiting.LastStartFailure {
			t.Errorf("%s carries lastStartFailure %v, want %q", what, view["lastStartFailure"], waiting.LastStartFailure)
		}
		wantTimeKey(t, what, view, "lastStartFailureAt", causeRecordedAt)
		wantNoKeys(t, what, view, "lastDeathCause", "lastDeathAt")
	}

	clock.set(causeReadyAt)
	h.ready(token, "ses_implementer", waiting.Generation)

	up := h.stored(token)
	for what, view := range map[string]map[string]any{
		"the state's claim view":    servedClaimView(t, up),
		"the operator's claim view": listedClaimKeys(t, h, token),
	} {
		wantTimeKey(t, what+" after the ready", view, "lastReady", causeReadyAt)
		wantNoKeys(t, what+" after the ready", view, "lastStartFailure", "lastStartFailureAt")
	}
}

// A launch whose GitHub token GitHub refused is held, not failed (runtime.CredentialRefused,
// supervise's credentialHeld): past the launch budget's three tries the claim is still launching,
// charged no launch failure, and both claim views serve GitHub's refusal as its
// `lastStartFailure`, with its time, and carry no `failure`.
func TestAHeldLaunchServesGitHubsRefusalAsItsLastStartFailure(t *testing.T) {
	t.Parallel()
	h, _ := newSteppedHarness(t)
	token, err := claim.NewToken(testProject, "LEGION-209", claim.RoleImplementer)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, "LEGION-209", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of LEGION-209: %v", err)
	}
	m, _, _, err := h.supervisor.Create(h.ctx, supervise.Claim{
		Token: token, Project: testProject, Tree: "LEGION-209", Issue: "LEGION-209", Role: claim.RoleImplementer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	const refusal = "the implement App's github_apps.implement.token_command released no installation on acme"
	refused := fake.SpawnResult{Err: &runtime.CredentialRefused{Err: errors.New(refusal)}}
	h.runtime.ScriptSpawn(refused, refused, refused, refused)
	_ = m.Handle(h.ctx, supervise.RequestSpawn{Claim: token})

	held := h.stored(token)
	if held.State != supervise.StateLaunching || held.Budgets.LaunchFailures != 0 || held.LastStartFailure != refusal {
		t.Fatalf("%s is %s with %d launch failures and start failure %q, want it launching, charged nothing, GitHub's refusal kept",
			token, held.State, held.Budgets.LaunchFailures, held.LastStartFailure)
	}
	for what, view := range map[string]map[string]any{
		"the state's claim view":    servedClaimView(t, held),
		"the operator's claim view": listedClaimKeys(t, h, token),
	} {
		if view["state"] != string(ClaimStarting) || view["lastStartFailure"] != refusal {
			t.Errorf("%s carries state %v and lastStartFailure %v, want starting (written launching) with %q", what, view["state"], view["lastStartFailure"], refusal)
		}
		wantTimeKey(t, what, view, "lastStartFailureAt", causeRecordedAt)
		wantNoKeys(t, what, view, "failure")
	}
}
