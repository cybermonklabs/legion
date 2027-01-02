package api

import (
	"bytes"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheHarnessRegistersThroughTheRegistrationRoutesDecision(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, _ := h.launch("LEGION-208", claim.RoleImplementer)
	const session = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	registrations := NewRegistrations()
	if _, err := registrations.Register(t.Context(), token, 1, session, DaemonAPIVersion()); err == nil || !strings.Contains(err.Error(), "does not serve") {
		t.Fatalf("a registration before the server = %v, want a refusal that the API does not serve yet", err)
	}
	var seen struct {
		sync.Mutex
		tokens []claim.Token
	}
	registered := func() []claim.Token {
		seen.Lock()
		defer seen.Unlock()
		return slices.Clone(seen.tokens)
	}
	opts := Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(h.store), Project: testProject, Controller: h.store,
		ControllerLaunched: true, Registrations: registrations}
	opts.AgentRun = func(got claim.Token, generation uint64) bool { return got == token && generation == 1 }
	opts.ClaimRegistered = func(c supervise.Claim) {
		seen.Lock()
		defer seen.Unlock()
		seen.tokens = append(seen.tokens, c.Token)
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler
	for _, tc := range []struct {
		name       string
		token      claim.Token
		generation uint64
		says       string
	}{
		{"a generation the daemon does not hold", token, 2, "does not hold agent run generation 2"},
		{"a claim the daemon does not hold", "legion-legion-legion-209-implementer", 1, "does not hold agent run generation 1"},
	} {
		if _, err := registrations.Register(t.Context(), tc.token, tc.generation, session, DaemonAPIVersion()); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: Register = %v, want a refusal that says %q", tc.name, err, tc.says)
		}
	}
	if got := registered(); len(got) != 0 {
		t.Fatalf("a refused registration registered %v", got)
	}
	answer, err := registrations.Register(t.Context(), token, 1, session, DaemonAPIVersion())
	if err != nil {
		t.Fatalf("Register = %v", err)
	}
	m, _ := h.supervisor.Machine(token)
	c := m.Claim()
	if answer.ClaimToken != token || answer.Generation != 1 || answer.Tree != c.Tree || answer.Issue != c.Issue || answer.Role != c.Role ||
		answer.Secret == "" || answer.PromptAgents == nil {
		t.Fatalf("Register answered %+v, want the route's answer for %s generation 1", answer, token)
	}
	if !bytes.Equal(c.CapabilityHash, capabilityHash(answer.Secret)) {
		t.Fatal("the claim holds no capability for the secret that the harness was given")
	}
	if got := registered(); len(got) != 1 || got[0] != token {
		t.Fatalf("ClaimRegistered saw %v, want %s once", got, token)
	}
}
