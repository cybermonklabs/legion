package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// noEarlyAnswer is the delivery of a registration whose machine is expected to decide before it answers.
func noEarlyAnswer(t *testing.T) func(error) {
	t.Helper()
	return func(answer error) {
		t.Helper()
		t.Errorf("the machine answered early, with %v, where the decision was expected to end first", answer)
	}
}

func TestTheHarnessRegistersThroughTheRegistrationRoutesDecision(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, _ := h.launch("LEGION-208", claim.RoleImplementer)
	const session = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	registrations := NewRegistrations()
	if _, err := registrations.Register(t.Context(), token, 1, session, DaemonAPIVersion(), noEarlyAnswer(t)); err == nil || !strings.Contains(err.Error(), "does not serve") {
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
		if _, err := registrations.Register(t.Context(), tc.token, tc.generation, session, DaemonAPIVersion(), noEarlyAnswer(t)); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%s: Register = %v, want a refusal that says %q", tc.name, err, tc.says)
		}
	}
	// sessionId is required on the route, so a session of spaces refuses there; the harness's link must
	// not be able to register one instead.
	for _, blank := range []string{"", "   ", "\t"} {
		if _, err := registrations.Register(t.Context(), token, 1, blank, DaemonAPIVersion(), noEarlyAnswer(t)); err == nil || !strings.Contains(err.Error(), "carries no session") {
			t.Errorf("a registration of the session %q = %v, want a refusal that it carries no session", blank, err)
		}
	}
	if _, err := registrations.Register(t.Context(), token, 1, session, DaemonAPIVersion(), nil); err == nil || !strings.Contains(err.Error(), "answer early") {
		t.Errorf("a registration with no delivery = %v, want a refusal that the caller cannot answer early", err)
	}
	if got := registered(); len(got) != 0 {
		t.Fatalf("a refused registration registered %v", got)
	}
	answer, err := registrations.Register(t.Context(), token, 1, session, DaemonAPIVersion(), noEarlyAnswer(t))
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

// The registration route and the harness's link take one decision: two equivalent claims, one registered
// over HTTP and the other through Registrations, answer with the same fields and leave the same session
// and capability under their claims.
func TestTheHarnessAndTheRegistrationRouteDecideARegistrationAlike(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	overHTTP, httpBoot := h.launch("LEGION-301", claim.RoleImplementer)
	overLink, _ := h.launch("LEGION-302", claim.RoleImplementer)
	// A session is one claim's: the daemon refuses to register one session under two claims.
	sessions := map[claim.Token]string{
		overHTTP: "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f",
		overLink: "2b0d4e6f-8a1c-4d3e-9f5a-7b2c4d6e8f0a",
	}
	registrations := NewRegistrations()
	opts := Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(h.store), Project: testProject, Controller: h.store,
		ControllerLaunched: true, Registrations: registrations}
	opts.AgentRun = func(got claim.Token, generation uint64) bool {
		return (got == overHTTP || got == overLink) && generation == 1
	}
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler

	recorder := h.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: httpBoot, SessionID: sessions[overHTTP], AgentID: "agent-" + sessions[overHTTP], PluginContract: DaemonAPIVersion(),
	}, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("the route answered %d: %s", recorder.Code, recorder.Body)
	}
	var route claim.RegisterResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &route); err != nil {
		t.Fatal(err)
	}
	link, err := registrations.Register(t.Context(), overLink, 1, sessions[overLink], DaemonAPIVersion(), noEarlyAnswer(t))
	if err != nil {
		t.Fatalf("the harness's registration = %v", err)
	}

	if route.Generation != link.Generation || route.Role != link.Role ||
		route.Replaces != link.Replaces || !slices.Equal(route.PromptAgents, link.PromptAgents) {
		t.Fatalf("the route answered %+v and the harness's link %+v; want the same decision beside their own claims", route, link)
	}
	if route.ClaimToken != overHTTP || link.ClaimToken != overLink {
		t.Fatalf("the answers name %s and %s, want each its own claim", route.ClaimToken, link.ClaimToken)
	}
	if route.Secret == link.Secret {
		t.Fatal("the two registrations were given one secret")
	}
	for token, answer := range map[claim.Token]claim.RegisterResponse{overHTTP: route, overLink: link} {
		m, supervised := h.supervisor.Machine(token)
		if !supervised {
			t.Fatalf("%s is not supervised after its registration", token)
		}
		c := m.Claim()
		if answer.Tree != c.Tree || answer.Issue != c.Issue {
			t.Errorf("%s's registration answered the tree %q and issue %q, want its own claim's %q and %q",
				token, answer.Tree, answer.Issue, c.Tree, c.Issue)
		}
		if c.Session != sessions[token] {
			t.Errorf("%s holds the session %q, want %q", token, c.Session, sessions[token])
		}
		if !bytes.Equal(c.CapabilityHash, capabilityHash(answer.Secret)) {
			t.Errorf("%s holds no capability for the secret its registration was given", token)
		}
	}
}

// A machine that answers before its decision ends gives the harness's link its answer through deliver,
// as the route writes and flushes its early answer, and Register says that it was delivered. A
// relaunchable daemon answers a registration from a plugin of an older contract that way: it refuses
// the registration and relaunches the claim once the refusal is sent.
func TestAnEarlyAnswerReachesTheHarnessBeforeItsDecisionEnds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, _ := h.launch("LEGION-303", claim.RoleImplementer)
	stale := DaemonAPIVersion() - 1
	registrations := NewRegistrations()
	var registered []claim.Token
	opts := Options{Supervisor: h.supervisor, BootTokens: NewBootTokens(h.store), Project: testProject, Controller: h.store,
		ControllerLaunched: true, Registrations: registrations}
	opts.AgentRun = func(got claim.Token, generation uint64) bool { return got == token && generation == 1 }
	opts.ClaimRegistered = func(c supervise.Claim) { registered = append(registered, c.Token) }
	h.handler = NewServer("127.0.0.1", 8437, opts).Handler

	var delivered []error
	_, err := registrations.Register(t.Context(), token, 1, "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f", stale,
		func(answer error) { delivered = append(delivered, answer) })
	want := claim.StalePluginContract(stale, DaemonAPIVersion())
	switch {
	case err == nil:
		t.Fatalf("a registration from a plugin of contract %d registered, want the machine's early refusal", stale)
	case len(delivered) != 1:
		t.Fatalf("the machine's answer was delivered %d times, want once; Register = %v", len(delivered), err)
	case !errors.Is(delivered[0], want):
		t.Fatalf("the delivered answer = %v, want the refusal %v", delivered[0], want)
	case !errors.Is(err, ErrAnswered):
		t.Fatalf("Register = %v, want an error that wraps ErrAnswered, so that the caller sends nothing more", err)
	case !errors.Is(err, want):
		t.Fatalf("Register = %v, want it to carry the delivered answer %v", err, want)
	}
	if len(registered) != 0 {
		t.Fatalf("a refused registration reached ClaimRegistered: %v", registered)
	}
}
