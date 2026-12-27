package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podSessionRetention = 24 * time.Hour

type expiringBroker struct {
	t     *testing.T
	clock *waveClock

	mu     sync.Mutex
	writes []podSessionWrite
}

type podSessionWrite struct {
	pod, session, thumbprint, bearer string
	at                               time.Time
}

func (b *expiringBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/exchange/pod-sessions" {
		http.NotFound(w, r)
		return
	}
	var body struct {
		PodToken   string `json:"pod_token"`
		Session    string `json:"session"`
		Thumbprint string `json:"thumbprint"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		b.t.Errorf("the registration's body does not decode: %v", err)
	}
	pod, named := strings.CutPrefix(body.PodToken, "token-of-")
	if !named {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"code":"POD_TOKEN_INVALID","error":"the pod's ServiceAccount token does not verify"}`))
		return
	}
	at := b.clock.Now()
	b.mu.Lock()
	b.writes = append(b.writes, podSessionWrite{pod: pod, session: body.Session, thumbprint: body.Thumbprint, bearer: r.Header.Get("Authorization"), at: at})
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"pod_uid": pod, "session": body.Session, "thumbprint": body.Thumbprint, "expires_at": at.Add(podSessionRetention)})
}

func (b *expiringBroker) exchangeAdmitted(pod, session string) bool {
	now := b.clock.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, write := range b.writes {
		if write.pod == pod && write.session == session && write.at.Add(podSessionRetention).After(now) {
			return true
		}
	}
	return false
}

func (b *expiringBroker) taken() []podSessionWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]podSessionWrite(nil), b.writes...)
}

type enrollsEveryPod struct{}

func (enrollsEveryPod) Enroll(_ context.Context, e supervise.PodEnrollment) (string, error) {
	return "enr-" + e.PodUID, nil
}

func (enrollsEveryPod) Revoke(context.Context, string) error { return nil }

func (enrollsEveryPod) Carried(context.Context, []string) ([]supervise.CarriedEnrollment, error) {
	return []supervise.CarriedEnrollment{}, nil
}

func TestRegistrationsAreRenewedBeforeTheyLapse(t *testing.T) {
	t.Parallel()
	const (
		pod        = "pod-uid-renewed"
		session    = "ses_renewed"
		thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	)
	clock := newWaveClock()
	broker := &expiringBroker{t: t, clock: clock}
	server := httptest.NewServer(broker)
	defer server.Close()
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	secrets := config.AgentSecretsConfig{URL: server.URL, TokenFile: tokenFile, Audience: "agent-secrets", ExchangeAudience: "legion-broker-exchange"}
	registrar := newRegistrar(secrets, &cipher.Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile, Log: quietLogger()})
	if registrar == nil {
		t.Fatal("newRegistrar answered no registrar with exchange_audience set")
	}

	project, _ := claim.ProjectToken("legion")
	token, _ := claim.NewToken(project, "LEGION-840", claim.RoleTester)
	rt, conns := fake.NewRuntime(), fake.NewConns()
	rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation(pod, 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-legion-840", PodUID: pod, Container: runtime.IssuePodContainer, Generation: 1},
	}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup := newSupervisor(ctx, nil, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: &outboxClaimStore{}, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: 5 * time.Second, Probe: time.Hour, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		Secrets:        enrollsEveryPod{},
		Registrar:      registrar,
		RefreshGate:    supervise.NewRefreshGate(0),
	}
	t.Cleanup(sup.stop)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: project, Tree: "LEGION-840", Issue: "LEGION-840",
		Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create %s: %v", token, err)
	}
	conn := fake.NewConn()
	conn.SetAgentSecretsToken("token-of-" + pod)
	conns.Register(token, conn)
	for _, ev := range []supervise.Event{
		supervise.RequestSpawn{Claim: token},
		supervise.StreamHello{Claim: token, Generation: 1, AgentSecrets: &supervise.AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.at-the-hello"}},
		supervise.RequestRegister{Claim: token, Generation: 1, Session: session, SessionFile: "/sessions/" + session + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: 1, Session: session},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	started := clock.Now()
	for range 25 {
		clock.advance(time.Hour)
	}

	writes := broker.taken()
	if !broker.exchangeAdmitted(pod, session) {
		t.Fatalf("at 25 hours the broker refuses the exchange of session %s for pod %s: its registration lapsed after %d writes", session, pod, len(writes))
	}
	if len(writes) < 4 {
		t.Fatalf("the broker took %d writes of session %s in 25 hours, want at least four", len(writes), session)
	}
	for i, write := range writes {
		if write.pod != pod || write.session != session || write.thumbprint != thumbprint || write.bearer != "Bearer the-daemon's-token" {
			t.Errorf("write %d registered pod %s for session %s bound to %q under %q, want pod %s for %s bound to the hello's thumbprint %q under the daemon's own token", i, write.pod, write.session, write.thumbprint, write.bearer, pod, session, thumbprint)
		}
		if gap := write.at.Sub(started); i > 0 && gap-writes[i-1].at.Sub(started) > cipher.RegistrationRenewal {
			t.Errorf("write %d came %s after the one before it, want at most %s", i, gap-writes[i-1].at.Sub(started), cipher.RegistrationRenewal)
		}
	}

	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("stop %s: %v", token, err)
	}
	for range 30 {
		clock.advance(time.Hour)
	}
	if after := broker.taken(); len(after) != len(writes) {
		t.Errorf("the broker took %d writes of session %s after the claim ended, want none", len(after)-len(writes), session)
	}
}

func TestReregistrationOrdersTheStreamWithoutFailingAnUnknownBarrier(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"ordered", "unknown", "streaming"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			unknown := mode == "unknown"
			sup, rt := newPluginSupervisor(t, api.DaemonAPIVersion(), true)
			listening, stop := context.WithCancel(t.Context())
			defer stop()
			c := staleIdleClaims(t, 1)[0]
			c.CapabilityHash = supervise.HashBootToken("previous-registration-secret")
			listener, err := stream.Listen(listening, "tcp://127.0.0.1:0",
				func(string) (claim.Token, uint64, bool, bool, error) {
					return c.Token, c.Generation, false, true, nil
				}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
			if err != nil {
				t.Fatal(err)
			}
			sup.deps.Conns = listener
			sup.deps.Clock = supervise.RealClock{}
			sup.deps.Timeouts.Probe = time.Hour
			c = reportedWith(t, sup, settledAt(time.Now().Add(-time.Second)), c)[0]
			if _, err := sup.restore(t.Context(), []supervise.Claim{c}); err != nil {
				t.Fatal(err)
			}
			pumped := make(chan struct{})
			s := &supervision{stream: listener, supervisor: sup, log: quietLogger()}
			go func() { defer close(pumped); s.pump() }()
			t.Cleanup(func() { stop(); testwait.Receive(t, "the stopped stream pump", pumped) })
			peer := dialWaveTurn(t, listener.Addr(), "registration-boot", c.Token)
			peer.mu.Lock()
			peer.running = mode == "streaming"
			peer.mu.Unlock()
			drain := func() {
				done := make(chan struct{})
				sup.drained(c.Token, done)
				testwait.Receive(t, "the registration member inbox", done)
			}
			testwait.Receive(t, "the initial stream hello", listener.Drain(c.Token))
			entered, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			letGo := func() { once.Do(func() { close(release) }) }
			t.Cleanup(letGo)
			sup.beforeDecision = func(_ claim.Token, ev supervise.Event) {
				if _, start := ev.(supervise.StreamTurnStart); start {
					close(entered)
					<-release
				}
			}
			peer.send(shimwire.AgentStart{})
			testwait.Receive(t, "the earlier start dequeued before its decision", entered)
			marked := make(chan struct{})
			var markerOnce sync.Once
			sup.streamOrdered = func(ctx context.Context) bool {
				markerOnce.Do(func() { close(marked) })
				return listener.PassOrdered(ctx)
			}
			if mode == "streaming" {
				markerOnce.Do(func() { close(marked) })
			}
			order := func(ctx context.Context, machine *supervise.Machine) *supervise.RegistrationProof {
				return sup.registrationOrdered(ctx, machine)
			}
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Supervisor: sup, BootTokens: api.NewBootTokens(fixedClaimStore{claim: c, found: true}),
				Project: "legion", PluginRelaunchable: true, RegistrationOrdered: order, Log: quietLogger(),
			}).Handler
			body, err := json.Marshal(claim.RegisterRequest{
				BootToken: "registration-boot", SessionID: c.Session, OmpSessionFile: c.SessionFile,
				AgentID: "registration-agent", PluginContract: c.PluginContract,
			})
			if err != nil {
				t.Fatal(err)
			}
			response := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/legion/v1/claims/register", bytes.NewReader(body)))
				response <- recorder
			}()
			testwait.Receive(t, "the registration stream marker", marked)
			if !unknown {
				letGo()
			}
			recorder := testwait.Receive(t, "the bounded registration answer", response)
			if recorder.Code != http.StatusOK {
				t.Fatalf("registration behind the earlier start = %d %s, want 200", recorder.Code, recorder.Body)
			}
			var answer claim.RegisterResponse
			if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
				t.Fatal(err)
			}
			machine, _ := sup.Machine(c.Token)
			after := machine.Published()
			if answer.Secret == "" || !bytes.Equal(after.CapabilityHash, supervise.HashBootToken(answer.Secret)) ||
				after.Generation != c.Generation || after.Locator == nil || after.Locator.Incarnation != c.Locator.Incarnation ||
				after.Budgets != c.Budgets || len(rt.CallsOf("Stop")) != 0 || len(rt.CallsOf("Resume")) != 0 {
				t.Fatalf("registration failed to renew the unchanged launch: answer %+v, claim %+v", answer, after)
			}
			if !unknown && after.State != supervise.StateWorking {
				t.Fatalf("ordered registration answered before applying the earlier start: %s", after.State)
			}
			letGo()
			drain()
			peer.endTurn()
			testwait.Receive(t, "the settled turn's end", listener.Drain(c.Token))
			reportedWith(t, sup, settledAt(time.Now()), machine.Published())
			s.plan.pluginRelaunchable = true
			s.refreshGate = supervise.NewRefreshGate(0)
			s.refreshStalePlugins(t.Context(), []supervise.Claim{machine.Published()}, "sweep")
			testwait.Eventually(t, "one later eligible refresh", func() bool { return len(rt.CallsOf("Resume")) == 1 })
			drain()
			if got := machine.Published(); got.Generation != c.Generation+1 || got.Budgets != c.Budgets {
				t.Fatalf("later settled refresh = %+v, want one uncharged replacement", got)
			}
		})
	}
}
