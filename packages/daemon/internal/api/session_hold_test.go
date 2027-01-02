package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const sessionHeldSentence = "is recorded for another claim of this daemon; a claim registers only a session it recorded itself, or one no claim has recorded"

func TestAReclaimRegistersANewIdNoOtherClaimHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		holderIssue string
		leave       func(h *harness, holder claim.Token, registered claim.RegisterResponse)
	}{
		{
			name:        "an ended claim's id, reported by another claim of the project",
			holderIssue: "LEGION-902",
			leave: func(h *harness, holder claim.Token, registered claim.RegisterResponse) {
				if recorder := h.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
					ClaimToken: holder, SessionID: "ses_holder", Secret: registered.Secret,
					Generation: registered.Generation, Reason: "phase complete",
				}, nil); recorder.Code != http.StatusNoContent {
					h.t.Fatalf("exit %s = %d; body %s", holder, recorder.Code, recorder.Body)
				}
				h.wantRecords(holder, supervise.StateQueued, "ses_holder")
			},
		},
		{
			name:        "an ended claim's id",
			holderIssue: "LEGION-901",
			leave: func(h *harness, holder claim.Token, _ claim.RegisterResponse) {
				h.end(holder)
				h.wantRecords(holder, supervise.StateQueued, "ses_holder")
			},
		},
		{
			name:        "two claims of one issue, the second reporting the first's id",
			holderIssue: "LEGION-901",
			leave: func(h *harness, holder claim.Token, _ claim.RegisterResponse) {
				h.wantRecords(holder, supervise.StateReady, "ses_holder")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := sessionHoldHarness(t)
			holder, holderBoot := h.podRole(tc.holderIssue, claim.RoleImplementer, 1)
			registered := h.registered(holderBoot, "ses_holder")
			h.readyAt(holder, "ses_holder", registered)
			tc.leave(h, holder, registered)
			settled(h, holder)

			taker, takerBoot := h.podRole("LEGION-901", claim.RoleTester, 1)
			h.wantSessionRefused(taker, takerBoot, "ses_holder", holder)
		})
	}

	t.Run("a fresh id, admitted for the first claim that reports it and then refused to a second", func(t *testing.T) {
		h := sessionHoldHarness(t)
		first, firstBoot := h.podRole("LEGION-901", claim.RoleImplementer, 1)
		h.registered(firstBoot, "ses_new")
		h.wantRecords(first, supervise.StateRegistered, "ses_new")

		second, secondBoot := h.podRole("LEGION-901", claim.RoleTester, 1)
		h.wantSessionRefused(second, secondBoot, "ses_new", first)
	})

	t.Run("this claim's own earlier id, after a new session, is admitted", func(t *testing.T) {
		h := sessionHoldHarness(t)
		owner, boot := h.podRole("LEGION-901", claim.RoleImplementer, 1)
		h.readyAt(owner, "ses_first", h.registered(boot, "ses_first"))

		boot = h.freshSession(owner, 2)
		h.readyAt(owner, "ses_second", h.registered(boot, "ses_second"))

		boot = h.freshSession(owner, 3)
		h.registered(boot, "ses_first")
		h.wantRecords(owner, supervise.StateRegistered, "ses_first")
	})

	t.Run("a relaunch registers this claim's own id again", func(t *testing.T) {
		h := sessionHoldHarness(t)
		owner, boot := h.podRole("LEGION-901", claim.RoleImplementer, 1)
		registered := h.registered(boot, "ses_own")
		h.readyAt(owner, "ses_own", registered)

		h.runtime.ScriptResume(fake.SpawnResult{Locator: podLocator(owner, "pod-legion-901", 2)})
		relaunchBoot := h.relaunch(owner)
		h.hello(owner, "pod-legion-901", "thumbprint-"+string(owner))
		again := h.registered(relaunchBoot, "ses_own")
		if again.ClaimToken != owner || again.Generation != registered.Generation+1 {
			t.Fatalf("the relaunch registered as %+v, want %s at generation %d", again, owner, registered.Generation+1)
		}
	})
}

func (h *harness) wantSessionRefused(token claim.Token, boot, session string, holder claim.Token) {
	h.t.Helper()
	before := h.stored(token)
	recorder := h.register(boot, session)
	if recorder.Code != http.StatusConflict {
		h.t.Errorf("%s registering %s, which %s recorded first, = %d, want 409; body %s", token, session, holder, recorder.Code, recorder.Body)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, session+" "+sessionHeldSentence) {
		h.t.Errorf("the refusal %s does not say that %s is another claim's", body, session)
	}
	if strings.Contains(body, string(holder)) {
		h.t.Errorf("the refusal %s names %s, the claim that holds the session", body, holder)
	}
	got := h.stored(token)
	if got.State != before.State || got.Session != "" || got.SessionFile != "" || len(got.CapabilityHash) != 0 {
		h.t.Errorf("the refused claim is %s recording session %q, file %q and a capability %t; want it %s with none of them",
			got.State, got.Session, got.SessionFile, len(got.CapabilityHash) != 0, before.State)
	}
}

func (h *harness) wantRecords(token claim.Token, state supervise.ClaimState, session string) {
	h.t.Helper()
	if got := h.stored(token); got.State != state || got.Session != session {
		h.t.Fatalf("%s is %s recording %q, want it %s recording %s", token, got.State, got.Session, state, session)
	}
}

func (h *harness) end(token claim.Token) {
	h.t.Helper()
	m, _ := h.supervisor.Machine(token)
	if err := m.Handle(h.ctx, supervise.RequestEnd{Claim: token, Reason: "the daemon ended the session"}); err != nil {
		h.t.Fatalf("end the session of %s: %v", token, err)
	}
}

func (h *harness) freshSession(token claim.Token, generation uint64) string {
	h.t.Helper()
	m, _ := h.supervisor.Machine(token)
	h.runtime.ScriptSpawn(fake.SpawnResult{Locator: podLocator(token, "pod-legion-901", generation)})
	if err := m.Handle(h.ctx, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}); err != nil {
		h.t.Fatalf("fresh session of %s: %v", token, err)
	}
	h.hello(token, "pod-legion-901", "thumbprint-"+string(token))
	return h.bootToken(token)
}

func sessionHoldHarness(t *testing.T) *harness {
	t.Helper()
	return newHarness(t)
}

func (h *harness) podRole(issue string, role claim.Role, generation uint64) (claim.Token, string) {
	h.t.Helper()
	token, err := claim.NewToken(testProject, issue, role)
	if err != nil {
		h.t.Fatalf("token: %v", err)
	}
	h.runtime.ScriptSpawn(fake.SpawnResult{Locator: podLocator(token, "pod-"+strings.ToLower(issue), generation)})
	launched, boot := h.launch(issue, role)
	if launched != token {
		h.t.Fatalf("launched %s, want %s", launched, token)
	}
	h.hello(token, "pod-"+strings.ToLower(issue), "thumbprint-"+string(token))
	return token, boot
}

func (h *harness) readyAt(token claim.Token, session string, registered claim.RegisterResponse) {
	h.t.Helper()
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
	}, nil); recorder.Code != http.StatusNoContent {
		h.t.Fatalf("ready %s = %d; body %s", token, recorder.Code, recorder.Body)
	}
}

func podLocator(token claim.Token, podUID string, generation uint64) runtime.Locator {
	return runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(podUID, generation),
		Sandbox: &runtime.SandboxLocator{
			Namespace: "legion", Name: "legion-" + podUID, PodUID: podUID, Container: runtime.IssuePodContainer, Generation: generation,
		},
	}
}
