package api

import (
	"context"
	"crypto/ecdsa"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const testDaemonURL = "http://daemon.example:8437"

type quietBroker struct{}

func (quietBroker) Enroll(context.Context, supervise.PodEnrollment) (string, error) {
	return "enr-1", nil
}
func (quietBroker) Revoke(context.Context, string) error { return nil }
func (quietBroker) Carried(context.Context, []string) ([]supervise.CarriedEnrollment, error) {
	return nil, nil
}
func (quietBroker) KeepPodSession(context.Context, supervise.PodSession) (func(), error) {
	return func() {}, nil
}
func (quietBroker) ReleasePodSessions(context.Context, []string) error { return nil }

type provingAgent struct {
	t     *testing.T
	h     *harness
	key   *ecdsa.PrivateKey
	thumb string
	nonce string
	// origin is the daemon address the agent calls and signs its proofs for: testDaemonURL when empty.
	origin string
}

func newProvingAgent(t *testing.T, h *harness) *provingAgent {
	t.Helper()
	key, err := ciphertest.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	thumb, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return &provingAgent{t: t, h: h, key: key, thumb: thumb}
}

func (a *provingAgent) hello(token claim.Token) {
	a.t.Helper()
	m, ok := a.h.supervisor.Machine(token)
	if !ok {
		a.t.Fatalf("no machine for %s", token)
	}
	if err := m.Handle(context.Background(), supervise.StreamHello{Claim: token, Generation: m.Claim().Generation,
		AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: a.thumb, PodToken: "pod-token"}}); err != nil {
		a.t.Fatalf("hello of %s: %v", token, err)
	}
}

func (a *provingAgent) sign(method, path string) http.Header {
	a.t.Helper()
	origin := a.origin
	if origin == "" {
		origin = testDaemonURL
	}
	proof, err := ciphertest.SignDPoP(a.key, method, origin+path, a.nonce, "")
	if err != nil {
		a.t.Fatal(err)
	}
	return http.Header{"Dpop": {proof}}
}

func (a *provingAgent) ask(method, path string, body any) *httptest.ResponseRecorder {
	a.t.Helper()
	answer := a.h.request(method, path, body, a.sign(method, path))
	if nonce := answer.Header().Get("DPoP-Nonce"); nonce != "" {
		a.nonce = nonce
		answer = a.h.request(method, path, body, a.sign(method, path))
	}
	return answer
}

var takeBuild = map[string]string{"issue": "SOURCE-12", "task": "build"}

func newProofHarness(t *testing.T) (h *harness, opts *Options, taken *int, during *func()) {
	t.Helper()
	taken, during = new(int), new(func())
	h, _, _ = newArchitectHarnessGating(t, nil, nil, nil, func(o *Options) {
		o.DaemonURL = testDaemonURL
		o.TakeTask = func(_ context.Context, _ supervise.Claim, issue, task string, current func() error) (TaskTakeResponse, error) {
			if *during != nil {
				(*during)()
			}
			if err := current(); err != nil {
				return TaskTakeResponse{}, err
			}
			*taken++
			return TaskTakeResponse{Issue: issue, Task: task, Attempt: "24ba7cc0-9418-4c22-9ce0-52148a4bd885"}, nil
		}
		opts = o
	})
	h.supervisor.deps.Secrets, h.supervisor.deps.Registrar = quietBroker{}, quietBroker{}
	seedTree(t, h, "LEGION-208", "LEGION-209")
	return h, opts, taken, during
}

func wantTakes(t *testing.T, taken *int, want int) {
	t.Helper()
	if *taken != want {
		t.Fatalf("the daemon took %d tasks, want %d", *taken, want)
	}
}

func TestAnArchitectActsWithTheKeyOfItsProcessAndHoldsNoGrant(t *testing.T) {
	t.Parallel()
	h, _, taken, _ := newProofHarness(t)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	agent := newProvingAgent(t, h)
	agent.hello(architect.token)
	if answer := agent.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
		t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
	}
	wantTakes(t, taken, 1)

	used := agent.sign(http.MethodPost, taskTakePath)
	if answer := h.request(http.MethodPost, taskTakePath, takeBuild, used); answer.Code != http.StatusOK {
		t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
	}
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, used), http.StatusForbidden, "AGENT_PROOF_REFUSED")
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, agent.sign(http.MethodPost, "/legion/v1/roots/close")), http.StatusForbidden, "AGENT_PROOF_REFUSED")
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, agent.sign(http.MethodGet, taskTakePath)), http.StatusForbidden, "AGENT_PROOF_REFUSED")
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, nil), http.StatusBadRequest, "MISSING_FIELD")
	wantTakes(t, taken, 2)
}

// A role in an actor calls the daemon at the worker stream's name, not at the daemon's own address,
// and signs its request's proof for the address it calls. The daemon takes a proof signed for
// either address, and for no other. Control: a daemon told no actor address refuses the proof
// signed for the worker stream's name.
func TestAnAgentInAnActorProvesItsRequestForTheAddressItCalls(t *testing.T) {
	t.Parallel()
	const actorURL = "https://stream.legion.example"
	for _, c := range []struct {
		name, actorURL string
		want           int
	}{
		{"a daemon told the actor address", actorURL, http.StatusOK},
		{"control: a daemon told no actor address", "", http.StatusForbidden},
	} {
		taken := 0
		h, _, _ := newArchitectHarnessGating(t, nil, nil, nil, func(o *Options) {
			o.DaemonURL, o.ActorDaemonURL = testDaemonURL, c.actorURL
			o.TakeTask = func(_ context.Context, _ supervise.Claim, issue, task string, current func() error) (TaskTakeResponse, error) {
				if err := current(); err != nil {
					return TaskTakeResponse{}, err
				}
				taken++
				return TaskTakeResponse{Issue: issue, Task: task, Attempt: "24ba7cc0-9418-4c22-9ce0-52148a4bd885"}, nil
			}
		})
		h.supervisor.deps.Secrets, h.supervisor.deps.Registrar = quietBroker{}, quietBroker{}
		seedTree(t, h, "LEGION-208", "LEGION-209")
		architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
		agent := newProvingAgent(t, h)
		agent.hello(architect.token)
		agent.origin = actorURL
		if answer := agent.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != c.want {
			t.Fatalf("%s: a take signed for %s = %d %s, want %d", c.name, actorURL, answer.Code, answer.Body, c.want)
		}
		if c.want != http.StatusOK {
			wantTakes(t, &taken, 0)
			continue
		}
		agent.origin = testDaemonURL
		if answer := agent.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
			t.Fatalf("%s: a take signed for the daemon's own address = %d %s, want 200", c.name, answer.Code, answer.Body)
		}
		agent.origin = "https://other.legion.example"
		refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, agent.sign(http.MethodPost, taskTakePath)), http.StatusForbidden, "AGENT_PROOF_REFUSED")
		wantTakes(t, &taken, 2)
	}
}

func provenArchitect(t *testing.T, h *harness) (agent *provingAgent, token claim.Token) {
	t.Helper()
	h.supervisor.deps.Secrets, h.supervisor.deps.Registrar = quietBroker{}, quietBroker{}
	architect := newLiveClaim(t, h, "LEGION-208", claim.RoleArchitect)
	agent = newProvingAgent(t, h)
	agent.hello(architect.token)
	return agent, architect.token
}

func TestAnArchitectRegistersItsPlanWithTheKeyOfItsProcess(t *testing.T) {
	t.Parallel()
	h, _, client := taskRegistrationHarness(t, func(o *Options) { o.DaemonURL = testDaemonURL })
	client.givePlan(planDoc, 1, dispatch.DocumentBlock{ID: "build", BlockID: "LEGION-208/plan-md#build@1", Type: plan.TaskBlockType,
		Attributes: map[string]string{"role": "implementer"}, Text: "Build the widget."})
	agent, _ := provenArchitect(t, h)
	register := map[string]any{"issue": "LEGION-208", "artifactId": planDoc, "version": 1}
	refused(t, newProvingAgent(t, h).ask(http.MethodPost, "/legion/v1/plans/register", register), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	if client.writes != 0 {
		t.Fatalf("the refused registration wrote %d plans, want none", client.writes)
	}
	if answer := agent.ask(http.MethodPost, "/legion/v1/plans/register", register); answer.Code != http.StatusOK {
		t.Fatalf("register = %d %s, want 200", answer.Code, answer.Body)
	}
	if selected := client.snapshot.Plan; client.writes != 1 || selected == nil || selected.Version == nil || *selected.Version != 1 ||
		len(selected.Tasks) != 1 || selected.Tasks[0].ID != "build" {
		t.Errorf("Dispatch selected %+v in %d writes, want version 1 with the task build once", selected, client.writes)
	}
}

func TestAnArchitectClosesItsRootWithTheKeyOfItsProcess(t *testing.T) {
	t.Parallel()
	h, facts, _ := newArchitectHarnessGating(t, nil, nil, nil, func(o *Options) { o.DaemonURL = testDaemonURL })
	seedTree(t, h, "LEGION-208")
	agent, token := provenArchitect(t, h)
	closing := map[string]any{"issue": "LEGION-208", "reason": "The human decided no change is needed."}
	refused(t, newProvingAgent(t, h).ask(http.MethodPost, "/legion/v1/roots/close", closing), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the refused close left the facts %#v, want none", got)
	}
	if answer := agent.ask(http.MethodPost, "/legion/v1/roots/close", closing); answer.Code != http.StatusOK {
		t.Fatalf("close = %d %s, want 200", answer.Code, answer.Body)
	}
	want := intake.CloseRoot{Issue: "LEGION-208", Reason: "The human decided no change is needed.", By: token, Generation: treeGeneration}
	if got := facts.recorded(); len(got) != 1 || got[0] != want {
		t.Errorf("the close left the facts %#v, want %#v", got, want)
	}
}

func TestARouteThatTakesNoProofStillWantsItsGrant(t *testing.T) {
	t.Parallel()
	h, _, _, _ := newProofHarness(t)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	agent := newProvingAgent(t, h)
	agent.hello(architect.token)
	refused(t, agent.ask(http.MethodPost, "/legion/v1/signoff", map[string]string{"issue": "LEGION-209"}), http.StatusBadRequest, "MISSING_FIELD")
	if answer := agent.ask(http.MethodGet, "/legion/v1/state", nil); answer.Code != http.StatusForbidden {
		t.Errorf("the state with a proof alone = %d %s, want 403", answer.Code, answer.Body)
	}
}

func TestOnlyAnArchitectsKeyOpensTheArchitectsRoutes(t *testing.T) {
	t.Parallel()
	h, _, taken, _ := newProofHarness(t)
	worker := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleImplementer)
	agent := newProvingAgent(t, h)
	agent.hello(worker.token)
	refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "ARCHITECT_REQUIRED")
	refused(t, newProvingAgent(t, h).ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	wantTakes(t, taken, 0)
}

func TestAProcessThatWasReplacedGetsNothingWithItsKey(t *testing.T) {
	t.Parallel()
	h, _, taken, _ := newProofHarness(t)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	before, after := newProvingAgent(t, h), newProvingAgent(t, h)
	before.hello(architect.token)
	if answer := before.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
		t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
	}
	boot := h.relaunch(architect.token)
	after.nonce = before.nonce
	refused(t, before.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	refused(t, after.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	after.hello(architect.token)
	refused(t, after.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_NOT_REGISTERED")
	h.registered(boot, architect.session)
	refused(t, before.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	wantTakes(t, taken, 1)
	if answer := after.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
		t.Fatalf("take of the new process = %d %s, want 200", answer.Code, answer.Body)
	}
	wantTakes(t, taken, 2)
}

func TestAnArchitectWhoseWorkEndedGetsNothingWithItsKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, issue, set string }{
		{"its root closed done and lingers", "LEGION-208", "phase = 'done', status = 'done', dispatch_status = 'done', linger_until = $2"},
		{"its own issue left the workflow", "LEGION-209", "phase = 'done', status = 'done', dispatch_status = 'done', moved_at = $2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h, _, taken, _ := newProofHarness(t)
			architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
			agent := newProvingAgent(t, h)
			agent.hello(architect.token)
			if answer := agent.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
				t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
			}
			setIssueColumns(t, h, tc.issue, tc.set, time.Now().Add(time.Hour))
			refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "INVALID_SESSION_SECRET")
			wantTakes(t, taken, 1)
		})
	}
}

func TestAProcessThatIsReplacedDuringItsRequestChangesNothing(t *testing.T) {
	t.Parallel()
	h, _, taken, during := newProofHarness(t)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	agent := newProvingAgent(t, h)
	agent.hello(architect.token)
	*during = func() { h.registered(h.relaunch(architect.token), architect.session) }
	refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "GRANT_REVOKED")
	wantTakes(t, taken, 0)
}

func TestTheProofThatADaemonTookDoesNotPassAtTheNextOne(t *testing.T) {
	t.Parallel()
	h, opts, taken, _ := newProofHarness(t)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	agent := newProvingAgent(t, h)
	agent.hello(architect.token)
	agent.ask(http.MethodPost, taskTakePath, takeBuild)
	used := agent.sign(http.MethodPost, taskTakePath)
	if answer := h.request(http.MethodPost, taskTakePath, takeBuild, used); answer.Code != http.StatusOK {
		t.Fatalf("take = %d %s, want 200", answer.Code, answer.Body)
	}
	wantTakes(t, taken, 2)

	h.serveWith(*opts)
	h.supervisor.restart(t, architect.token)
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, used), http.StatusUnauthorized, "USE_DPOP_NONCE")
	refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_KEY_UNKNOWN")
	agent.hello(architect.token)
	refused(t, h.request(http.MethodPost, taskTakePath, takeBuild, used), http.StatusUnauthorized, "USE_DPOP_NONCE")
	wantTakes(t, taken, 2)
	if answer := agent.ask(http.MethodPost, taskTakePath, takeBuild); answer.Code != http.StatusOK {
		t.Fatalf("take after the daemon's start = %d %s, want 200", answer.Code, answer.Body)
	}
	wantTakes(t, taken, 3)
}

func TestAProofIsRefusedWhenItsTimeIsFarFromTheDaemonsClock(t *testing.T) {
	t.Parallel()
	h, opts, taken, _ := newProofHarness(t)
	var apart atomic.Int64
	opts.Now = func() time.Time { return time.Now().Add(time.Duration(apart.Load())) }
	h.serveWith(*opts)
	architect := newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect)
	agent := newProvingAgent(t, h)
	agent.hello(architect.token)
	for _, far := range []time.Duration{-90 * time.Second, 90 * time.Second} {
		apart.Store(int64(far))
		refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusForbidden, "AGENT_PROOF_REFUSED")
	}
	wantTakes(t, taken, 0)
}

func TestAKeyThatTwoAgentsHoldNamesNeither(t *testing.T) {
	t.Parallel()
	h, _, taken, _ := newProofHarness(t)
	agent := newProvingAgent(t, h)
	agent.hello(newLiveClaimIn(t, h, "LEGION-208", "LEGION-209", claim.RoleArchitect).token)
	agent.hello(newLiveClaimIn(t, h, "LEGION-208", "LEGION-208", claim.RoleArchitect).token)
	refused(t, agent.ask(http.MethodPost, taskTakePath, takeBuild), http.StatusConflict, "AGENT_KEY_AMBIGUOUS")
	wantTakes(t, taken, 0)
}
