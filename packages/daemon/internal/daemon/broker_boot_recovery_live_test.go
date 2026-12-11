//go:build e2e

// TestBrokerBootRecoveryLive is K9's reproduction of a daemon boot against the secrets broker,
// which scripts/e2e/broker-boot-recovery.sh builds with -tags e2e and runs, once for each case,
// against the daemon packages of the head and of the base: the same driver both times, with one
// adapter for each side (bootRecoveryKeep), the same three external binaries, the same fixture and
// the same resources but for the nginx sidecars' CPU quota and worker count. scripts/e2e/docs/
// broker-boot-recovery.md says what each case drives and what each condition line holds.
//
// Nothing on the credential path is stood in for. The broker is two real cipherd processes on one
// Postgres database, each behind a real nginx sidecar in Docker with its own CPU quota; the
// identities are RS256 tokens of a real issuer (dev-oidc-issuer); Dispatch is the real server,
// introspecting every broker token at the broker; the registrations are the daemon's own
// registrar's (brokerRegistrar over cipher.Client), and every role trade is the real Go broker
// client's (cipherclient.Client). The run's own pieces are the dialer that sends one origin's
// calls directly to alternating TCP sidecars, the source-routed recording hop between each
// sidecar and its cipherd, the pass-through that gives Dispatch's broker calls Dispatch's own
// source address, and the clients that offer the fixture's load.
package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// The fixture's sizes and rates (K9's fixture and timeline).
const (
	bootSessions = 1900
	bootPods     = 630
	// bootUntaken is the first of the 20 sessions whose first registration A's context ended
	// before A sent it.
	bootUntaken    = 1880
	bootFresh      = 100
	bootRelaunched = 50
	bootReplaced   = 300
	// bootLoadRoles is how many live role tokens Dispatch's reads cycle through: at 29 reads a
	// second a token comes round every 6.2 s, past Dispatch's 5 s cache of a live answer, so
	// every read is an introspection.
	bootLoadRoles          = 180
	bootReadsPerSecond     = 29
	bootExchangesPerSecond = 15
	// bootWriteBound is the longest one registration write may take (PodSession.Bound).
	bootWriteBound = 5 * time.Second
	// bootLate is how far past its moment a step of the timeline may start before the run is no
	// longer K9's timeline.
	bootLate = 2 * time.Second
)

// The claims of --case upgrade: from bootYoung on, 140 processes first ready in the 30 minutes
// before B's start or not yet ready; among them, from bootUpgradeRelaunched, 6 roles relaunched
// with new keys whose rows still hold their old keys, and from bootUpgradeNewPods, 6 new pods, the
// 12 whose first write A's broker answered 503; then the 20 untaken sessions from bootUntaken.
const (
	bootYoung             = 1760
	bootUpgradeRelaunched = 1868
	bootUpgradeNewPods    = 1874
)

// bootRecoveryRegistration is one registration as the driver hands it to an adapter: the claim's
// record the candidate's BindingWrite reads (state, ready, marker, incarnation), the
// registration's fields, and the driver's hooks: classified hears the adapter's decision, taken
// records the first write the broker took, as the machine's PodSessionTaken does, and now is the
// candidate's clock, which its registrar reads once for each write it asks for.
type bootRecoveryRegistration struct {
	pod, session, thumbprint, incarnation, marker string
	state                                         supervise.ClaimState
	generation                                    uint64
	ready                                         time.Time
	bound                                         time.Duration
	token                                         func(context.Context) (string, error)
	after                                         func(time.Duration, func()) func() bool
	now                                           func() time.Time
	taken                                         func()
	classified                                    func(bool)
}

// bootRole is one role process: its pod, session, key and generation, its pod's two tokens (the
// broker's audience, which a registration presents, and the exchange's, which a trade presents),
// its pod's source address, and its claim's record, which the timeline moves.
type bootRole struct {
	pod, session, source, thumbprint, incarnation string
	generation                                    uint64
	key                                           *ecdsa.PrivateKey
	podToken, exchangeToken                       string
	token                                         atomic.Pointer[cipherclient.Token]

	mu                                    sync.Mutex
	state                                 supervise.ClaimState
	marker                                string
	ready                                 time.Time
	active, retired, trading, firstOutage bool
	cancel                                context.CancelFunc
}

// bootAttempt is one write a registrar asked for, by its number among its registration's writes.
type bootAttempt struct {
	number int
	asked  time.Time
}

// bootKeeper is one registration a registrar process keeps: the role, the process, when the
// call began and returned, whether the adapter made it a binding write, its stop, whether the
// timeline stopped it or ended its process, and each write it asked for.
type bootKeeper struct {
	role    *bootRole
	process string

	mu               sync.Mutex
	called, returned time.Time
	binding, ended   bool
	accelerated      bool
	stop             func()
	attempts         []bootAttempt
}

func (k *bootKeeper) asked(at time.Time) {
	k.mu.Lock()
	k.attempts = append(k.attempts, bootAttempt{number: len(k.attempts) + 1, asked: at})
	k.mu.Unlock()
}

func (k *bootKeeper) isEnded() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.ended
}

// end stops the registration, as the machine's stopRegistration does, and returns once a write in
// flight has been answered.
func (k *bootKeeper) end() {
	k.mu.Lock()
	k.ended = true
	stop := k.stop
	k.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// bootSwap is a role that replaces another in its session: a relaunch in the same pod with a new
// key, or a new pod.
type bootSwap struct{ old, next *bootRole }

type bootRun struct {
	t                *testing.T
	dir, scenario    string
	infra            *bootInfrastructure
	cpu              *bootCPUWatch
	traffic          *bootTraffic
	diagnostics      *bootDiagnostics
	dispatch         *scratchDispatch
	reader           http.RoundTripper
	baseTransport    *http.Transport
	transportOnce    sync.Once
	roleLog          *slog.Logger
	start            time.Time
	originals, fresh []*bootRole
	relaunches       []bootSwap
	replacements     []bootSwap
	loadRoles        []*bootRole

	mu      sync.Mutex
	roles   []*bootRole
	keepers []*bootKeeper
	events  []bootOutcome
	late    []string

	proxyErrorsMu            sync.Mutex
	passThrough502           map[string]int
	dispatchTransportErrors  map[string]int
	keepRuns, roleRuns, load sync.WaitGroup
	roleContext              context.Context
	endRoles, stopLoadNow    context.CancelFunc
	offered                  [2]atomic.Int64
	workloadErrors           atomic.Int64
	unansweredReads          atomic.Int64
	loadRefusals             atomic.Int64
	roleRefusals             atomic.Int64
	setup, complete          bool
	diagnosticRootsStopped   bool
}

func TestBrokerBootRecoveryLive(t *testing.T) {
	// Not parallel: its 32-minute timeline measures nginx sidecars a CPU quota holds, which any test beside it would load.
	if os.Getenv("BROKER_BOOT_RECOVERY_RUN") != "1" {
		t.Skip("scripts/e2e/broker-boot-recovery.sh runs this proof")
	}
	r := &bootRun{t: t, scenario: os.Getenv("BROKER_BOOT_RECOVERY_CASE"), dir: os.Getenv("BROKER_BOOT_RECOVERY_DIR"), traffic: &bootTraffic{}}
	switch r.scenario {
	case "restart", "replace", "all", "upgrade", "stall", "cancel":
	default:
		t.Fatalf("setup: BROKER_BOOT_RECOVERY_CASE=%q names no case", r.scenario)
	}
	if r.dir == "" {
		t.Fatal("setup: BROKER_BOOT_RECOVERY_DIR names no evidence directory")
	}
	defer func() {
		if r.diagnostics != nil {
			r.diagnostics.setPhase("cleanup")
		}
		if !r.setup {
			r.condition("setup", false, map[string]any{"reason": "the fixture was not prepared"})
		}
		if r.setup && !r.complete {
			r.condition("timeline-complete", false, map[string]any{"reason": "the timeline did not reach its end"})
		}
		r.traffic.save(t, filepath.Join(r.dir, "requests.csv"))
	}()
	r.startDiagnostics()
	t.Cleanup(r.reportPassThrough502)
	r.infra = newBootInfrastructure(t, r.dir, r.traffic, r.diagnostics)
	r.roleLog = slog.New(slog.NewJSONHandler(bootEvidenceFile(t, r.dir, "roles.log"), nil))
	r.startDispatch()
	t.Cleanup(r.stopDiagnosticRoots)
	r.prepare()
	r.setup = true
	pods := bootPods
	if r.scenario == "upgrade" {
		pods += bootUntaken - bootUpgradeNewPods
	}
	r.condition("setup", true, map[string]any{"pods": pods, "sessions": bootSessions, "load_role_tokens": len(r.loadRoles),
		"broker_processes": len(r.infra.brokers), "broker_pool_max_conns": 10, "sidecars": len(r.infra.containers)})
	r.start = time.Now()
	r.diagnostics.begin(r.start)
	// The timeline takes the sidecars' end CPU read at its end; every other case, and a run that
	// ends early, takes it with this deferred stop, before the sidecars' cleanup removes them.
	r.cpu = r.infra.watchCPU(t, r.dir, r.start)
	defer func() {
		r.cpu.stop()
		r.reportSidecarListen()
	}()
	r.assignReady()
	r.roleContext, r.endRoles = context.WithCancel(context.Background())
	defer r.endRoles()
	r.startLoad()
	defer r.stopLoad()
	defer r.diagnostics.setPhase("cleanup")
	switch r.scenario {
	case "stall":
		r.stallControl()
	case "cancel":
		r.cancelControl()
	default:
		r.timeline()
	}
	r.diagnostics.setPhase("cleanup")
	r.endRoles()
	r.roleRuns.Wait()
}

// condition prints one machine-readable condition line, which the script reads: its name, PASS
// or FAIL, and its details as one JSON object. A FAIL fails the test.
func (r *bootRun) condition(name string, pass bool, details any) {
	verdict := "FAIL"
	if pass {
		verdict = "PASS"
	}
	data, err := json.Marshal(details)
	if err != nil {
		r.t.Errorf("encode the details of %s: %v", name, err)
	}
	fmt.Printf("K9_CONDITION %s %s %s\n", name, verdict, data)
	if !pass {
		r.t.Fail()
	}
}

// startDispatch starts the real Dispatch with startBrokerDispatch, reading broker tokens back at
// the broker through a pass-through of the run's own that records each introspection as offered
// and gives it Dispatch's own source address, signs the operator in and makes the fixture's
// project. Dispatch reads a client's address from X-Forwarded-For only from 127.0.0.2, the address
// the load's reads come from, so each read is bounded by its pod's own address.
func (r *bootRun) startDispatch() {
	t := r.t
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		t.Fatalf("setup: %s is unset; broker-boot-recovery.sh names the head's checkout to both sides", testbuild.RootEnv)
	}
	target, err := url.Parse(r.infra.origin)
	if err != nil {
		t.Fatal(err)
	}
	front := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out = p.Out.WithContext(context.WithValue(p.Out.Context(), bootDiagnosticRequestIDKey{}, &atomic.Int64{}))
		},
		Transport: r.transport(bootTransport{caller: "dispatch", source: bootDispatchSource, limit: bootDispatchDeadline}),
		ErrorHandler: func(w http.ResponseWriter, request *http.Request, err error) {
			w.WriteHeader(http.StatusBadGateway)
			class := bootDescribeError(err).Class
			r.proxyErrorsMu.Lock()
			if r.passThrough502 == nil {
				r.passThrough502 = map[string]int{}
			}
			r.passThrough502[class]++
			r.proxyErrorsMu.Unlock()
			var id int64
			if requestID, ok := request.Context().Value(bootDiagnosticRequestIDKey{}).(*atomic.Int64); ok {
				id = requestID.Load()
			}
			side := bootDiagnosticErrorSide(request.Context(), err, "dispatch")
			r.diagnostics.record(bootDiagnostic{Component: "dispatch-proxy", Operation: "upstream", Side: side,
				Direction: "dispatch-to-broker", RequestID: id, Context: bootDiagnosticContext(request.Context())}, err)
		},
	})
	t.Cleanup(front.Close)
	var command *exec.Cmd
	t.Cleanup(func() {
		if command != nil {
			r.diagnostics.record(bootDiagnostic{Component: "dispatch", Operation: "exit", Side: "component",
				Direction: "process", CleanupRequested: true, Error: bootDiagnosticProcessState(command.ProcessState)}, nil)
		}
	})
	r.dispatch, _, _, _ = startBrokerDispatch(t, brokerDispatchSetup{
		root: root, binary: r.infra.binaries["dispatch"], brokerURL: front.URL, accountTokenFile: r.infra.dispatchToken,
		ownOrigin: true, log: bootEvidenceFile(t, r.dir, "dispatch.log"), extra: []string{"DISPATCH_TRUSTED_PROXY_RANGES=127.0.0.2/32"},
	})
	command = r.dispatch.command
	t.Cleanup(func() {
		r.diagnostics.record(bootDiagnostic{Component: "dispatch", Operation: "cleanup", Side: "harness",
			Direction: "process", Intentional: true, CleanupRequested: true}, nil)
	})
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 2)}, Timeout: 5 * time.Second}
	r.reader = &http.Transport{Proxy: nil, DialContext: dialer.DialContext, MaxIdleConns: 512, MaxIdleConnsPerHost: 512}
	r.direct(http.MethodGet, "/api/v1/whoami", true, nil, http.StatusOK)
	r.direct(http.MethodPost, "/api/v1/projects", false, map[string]any{
		"key": bootFixtureProject, "name": "The broker boot recovery fixture", "default_assignee": bootOperator, "actor": rigSetupActor,
	}, http.StatusCreated)
}

// direct is one setup request to Dispatch from 127.0.0.1, as the operator (person) or with the
// scratch server's shared agent token, which must answer want.
func (r *bootRun) direct(method, path string, person bool, body any, want int) {
	t := r.t
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(data))
	}
	request, err := http.NewRequest(method, r.dispatch.base+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if person {
		request.Header.Set("X-Dispatch-User", bootOperator)
	} else {
		request.Header.Set("Authorization", "Bearer "+r.dispatch.token)
	}
	response, err := (&http.Client{Transport: &http.Transport{Proxy: nil}, Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("setup: Dispatch %s %s: %v", method, path, err)
	}
	answer, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != want {
		t.Fatalf("setup: Dispatch %s %s = %d %s, want %d", method, path, response.StatusCode, answer, want)
	}
}

// transport is a caller's side of the broker, with the origin's URL and a TLS connection
// directly to an alternating sidecar for each call, as the sidecars close after one answer.
func (r *bootRun) transport(out bootTransport) http.RoundTripper {
	r.transportOnce.Do(func() {
		r.baseTransport = &http.Transport{Proxy: nil, TLSClientConfig: r.infra.tls, DisableKeepAlives: true, ForceAttemptHTTP2: false,
			TLSHandshakeTimeout: 30 * time.Second, DialContext: r.infra.dialer.DialContext}
		r.diagnostics.registerTransport(r.baseTransport)
	})
	out.base = r.baseTransport
	if out.caller == "dispatch" {
		out.failed = r.recordDispatchTransportError
	}
	out.traffic = r.traffic
	out.diagnostics = r.diagnostics
	return out
}

// bootFixtureKey is the role key a fixture name derives, so the head's run and the base's run
// register and trade with the same keys. Each is a public fixture key, a credential of nothing.
func bootFixtureKey(t *testing.T, name string) *ecdsa.PrivateKey {
	t.Helper()
	sum := sha256.Sum256([]byte("broker boot recovery fixture key " + name))
	order := new(big.Int).Sub(elliptic.P256().Params().N, big.NewInt(1))
	scalar := new(big.Int).Add(new(big.Int).Mod(new(big.Int).SetBytes(sum[:]), order), big.NewInt(1))
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), scalar.FillBytes(make([]byte, 32)))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// newRole is a role of session in the pod numbered podIndex, at generation, with its key and its
// pod's two tokens. Its pod has a source address of its own.
func (r *bootRun) newRole(podIndex int, session string, generation uint64, state supervise.ClaimState) *bootRole {
	pod := fmt.Sprintf("fixture-pod-%04d", podIndex)
	key := bootFixtureKey(r.t, fmt.Sprintf("%s/%s/%d", pod, session, generation))
	role := &bootRole{pod: pod, session: session, generation: generation, key: key, thumbprint: keyThumbprint(r.t, key),
		incarnation: fmt.Sprintf("%s/%d", pod, generation), source: fmt.Sprintf("198.19.%d.%d", podIndex/250, podIndex%250+1),
		state: state}
	role.podToken = r.infra.mint(r.t, bootWorkerAccount, bootBrokerAudience, pod)
	role.exchangeToken = r.infra.mint(r.t, bootWorkerAccount, bootExchangeAudience, pod)
	r.mu.Lock()
	r.roles = append(r.roles, role)
	r.mu.Unlock()
	return role
}

func (r *bootRun) rolesSnapshot() []*bootRole {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*bootRole(nil), r.roles...)
}

// registrar is one daemon process's registrar client: its calls come from the daemon's one
// address, and its log is the evidence's daemon-<process>.log, whose lines the run reads back as
// the registrar's outcomes (bootLogHandler).
func (r *bootRun) registrar(process string) *cipher.Client {
	sink := slog.NewJSONHandler(bootEvidenceFile(r.t, r.dir, "daemon-"+process+".log"), &slog.HandlerOptions{Level: slog.LevelDebug})
	return &cipher.Client{
		URL: r.infra.origin, TokenFile: r.infra.registrar,
		HTTP: &http.Client{Transport: r.transport(bootTransport{caller: "daemon", process: process, source: bootDaemonSource}), Timeout: bootWriteBound},
		Log:  slog.New(&bootLogHandler{run: r, process: process, sink: sink}),
	}
}

// prepare makes the fixture before timeline zero: 1,900 sessions in 630 pods (in --case upgrade,
// the 6 sessions from bootUpgradeNewPods are in 6 new pods of their own), the roles the
// timeline adds, the live rows the broker holds as a reconnecting boot finds them, written through
// the broker's own registration route by the daemon's account, and the live tokens Dispatch's
// reads present, traded through the broker's own exchange.
func (r *bootRun) prepare() {
	t := r.t
	for i := range bootSessions {
		pod := i
		if r.scenario == "upgrade" && i >= bootUpgradeNewPods && i < bootUntaken {
			// The 6 new pods, which no other role uses: each has a pod uid and a source address of
			// its own.
			pod = bootPods + bootFresh + bootReplaced + (i - bootUpgradeNewPods)
		} else if i >= bootPods {
			pod = 300 + (i-bootPods)%(bootPods-300)
		}
		state := supervise.StateWorking
		if i >= bootUntaken || r.scenario == "upgrade" && i >= bootUpgradeNewPods {
			state = supervise.StateRegistered
		}
		r.originals = append(r.originals, r.newRole(pod, fmt.Sprintf("fixture-session-%04d", i), 1, state))
	}
	for i := range bootFresh {
		r.fresh = append(r.fresh, r.newRole(bootPods+i, fmt.Sprintf("fixture-session-%04d", bootSessions+i), 1, supervise.StateRegistered))
	}
	for i, old := range r.originals[300 : 300+bootRelaunched] {
		// The relaunched role stays in its pod, one of the pod's roles: same pod, same address.
		r.relaunches = append(r.relaunches, bootSwap{old: old, next: r.newRole(300+i, old.session, 2, supervise.StateRegistered)})
	}
	for i, old := range r.originals[:bootReplaced] {
		r.replacements = append(r.replacements, bootSwap{old: old, next: r.newRole(bootPods+bootFresh+i, old.session, 2, supervise.StateRegistered)})
	}
	seed := r.registrar("fixture")
	for i, role := range r.originals {
		if i >= bootUntaken || r.scenario == "upgrade" && i >= bootUpgradeNewPods {
			continue
		}
		thumbprint, generation := role.thumbprint, int64(role.generation)
		if r.scenario == "upgrade" && i >= bootUpgradeRelaunched {
			thumbprint, generation = keyThumbprint(t, bootFixtureKey(t, "replaced key of "+role.session)), 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := seed.RegisterPodSession(ctx, role.pod, role.podToken, role.session, thumbprint, generation)
		cancel()
		if err != nil {
			t.Fatalf("setup: the fixture's row of %s: %v", role.session, err)
		}
		// Below the broker's per-address account bucket, which the fixture's writes share with
		// nothing.
		time.Sleep(21 * time.Millisecond)
	}
	for _, role := range r.originals[600 : 600+bootLoadRoles] {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		token, err := r.roleClient(role, "fixture-token").Token(ctx)
		cancel()
		if err != nil {
			t.Fatalf("setup: the live token of %s: %v", role.session, err)
		}
		role.token.Store(token)
		r.loadRoles = append(r.loadRoles, role)
	}
	r.saveFixture("fixture.json")
}

// assignReady gives each claim its process's first ready, as K9 places it against B's start at
// minute 2: two hours before it, or, for --case upgrade's young claims, 15 minutes before it.
// A claim not yet ready keeps none.
func (r *bootRun) assignReady() {
	bStart := r.start.Add(2 * time.Minute)
	for i, role := range r.originals {
		role.mu.Lock()
		switch {
		case role.state == supervise.StateRegistered:
		case r.scenario == "upgrade" && i >= bootYoung:
			role.ready = bStart.Add(-15 * time.Minute)
		default:
			role.ready = bStart.Add(-2 * time.Hour)
		}
		role.mu.Unlock()
	}
}

// saveFixture writes the fixture's metadata: each role's pod, session, key, generation, source
// and claim record. It holds no token.
func (r *bootRun) saveFixture(name string) {
	type row struct {
		Pod, Session, Key, Incarnation, Source string
		State                                  supervise.ClaimState
		Marker                                 string
		Generation                             uint64
		Ready                                  time.Time
		Active, Retired, Trading, FirstOutage  bool
	}
	roles := r.rolesSnapshot()
	var rows []row
	for _, role := range roles {
		role.mu.Lock()
		rows = append(rows, row{role.pod, role.session, role.thumbprint, role.incarnation, role.source, role.state, role.marker,
			role.generation, role.ready, role.active, role.retired, role.trading, role.firstOutage})
		role.mu.Unlock()
	}
	data, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		r.t.Error(err)
		return
	}
	bootWriteFile(r.t, r.dir, name, string(data)+"\n")
}

// bootSubject is a pod's exchange token as a role's broker client presents it, under the
// broker's Kubernetes subject token type, which this module cannot import.
type bootSubject struct{ token string }

func (s bootSubject) Token(context.Context) (string, string, error) {
	return s.token, "urn:envoy:params:oauth:token-type:kubernetes-service-account", nil
}

func (bootSubject) Describe() string { return "the fixture pod's exchange token" }

// roleClient is the real Go broker client of role, trading its pod's exchange token for a
// Dispatch access token of its session, proved with its own key, from its pod's address.
func (r *bootRun) roleClient(role *bootRole, caller string) *cipherclient.Client {
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.infra.origin), Key: role.key, Session: role.session, Subject: bootSubject{role.exchangeToken},
		NoLauncherCredential: true,
		HTTP:                 &http.Client{Transport: r.transport(bootTransport{caller: caller, source: role.source, session: role.session, key: role.thumbprint})},
		Log:                  r.roleLog.With("caller", caller, "pod", role.pod, "generation", role.generation),
	})
	if err != nil {
		// cipherclient.New refuses only a configuration with no broker, key or identity.
		panic(err)
	}
	return client
}

// startRole starts role's agent: its broker client's Run, from this moment until the role stops
// or the run ends. A final refusal ends Run, and is counted.
func (r *bootRun) startRole(role *bootRole) {
	role.mu.Lock()
	if role.trading || role.retired {
		role.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(r.roleContext)
	role.trading, role.cancel = true, cancel
	role.mu.Unlock()
	client := r.roleClient(role, "role-trade")
	r.roleRuns.Add(1)
	go func() {
		defer r.roleRuns.Done()
		err := client.Run(ctx, func(_ context.Context, token *cipherclient.Token) error {
			role.token.Store(token)
			return nil
		})
		if err != nil {
			r.roleRefusals.Add(1)
			r.roleLog.Error("broker boot recovery: a role's Run ended on a final refusal", "session", role.session, "pod", role.pod, "error", err)
		}
	}()
}

// stopRole stops role: its agent's trades, and its registration in every live registrar process,
// as the machine's stopRegistration does, returning once each write in flight has been answered.
func (r *bootRun) stopRole(role *bootRole) {
	role.mu.Lock()
	role.retired = true
	cancel := role.cancel
	role.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	r.mu.Lock()
	var keepers []*bootKeeper
	for _, k := range r.keepers {
		if k.role == role && k.process != "A" {
			keepers = append(keepers, k)
		}
	}
	r.mu.Unlock()
	for _, k := range keepers {
		k.end()
	}
}

// keep is the machine's ensureRegistered of role in a registrar process: the claim's record,
// read now, goes to the adapter; the first wait of exactly cipher.RegistrationRenewal ends at
// minute 14 of the timeline, and every other wait keeps its length; blocked holds every read of
// the pod's token until the process's context ends, as for a session whose first registration
// that process's context ended before it sent.
func (r *bootRun) keep(ctx context.Context, client *cipher.Client, process string, role *bootRole, blocked bool) *bootKeeper {
	k := &bootKeeper{role: role, process: process}
	r.mu.Lock()
	r.keepers = append(r.keepers, k)
	r.mu.Unlock()
	role.mu.Lock()
	role.active = true
	in := bootRecoveryRegistration{pod: role.pod, session: role.session, thumbprint: role.thumbprint, incarnation: role.incarnation,
		marker: role.marker, state: role.state, generation: role.generation, ready: role.ready, bound: bootWriteBound}
	role.mu.Unlock()
	in.classified = func(binding bool) {
		k.mu.Lock()
		k.binding = binding
		k.mu.Unlock()
	}
	in.taken = func() {
		role.mu.Lock()
		role.marker = role.incarnation
		role.mu.Unlock()
	}
	in.now = func() time.Time {
		now := time.Now()
		k.asked(now)
		return now
	}
	in.token = func(ctx context.Context) (string, error) {
		if blocked {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return role.podToken, nil
	}
	in.after = func(d time.Duration, f func()) func() bool {
		k.mu.Lock()
		if d == cipher.RegistrationRenewal && !k.accelerated {
			k.accelerated = true
			d = max(time.Until(r.start.Add(14*time.Minute)), 0)
		}
		k.mu.Unlock()
		return time.AfterFunc(d, func() {
			// The base's registrar reads no clock of the driver's, so its retries and renewals are
			// counted as the timer that asks for each fires.
			if !bootRecoveryCandidate && ctx.Err() == nil && !k.isEnded() {
				k.asked(time.Now())
			}
			f()
		}).Stop
	}
	k.mu.Lock()
	k.called = time.Now()
	k.mu.Unlock()
	if !bootRecoveryCandidate {
		k.asked(k.called)
	}
	stop, _ := bootRecoveryKeep(ctx, client, in)
	k.mu.Lock()
	k.returned, k.stop = time.Now(), stop
	ended := k.ended
	k.mu.Unlock()
	// A role stopped while the call ran was marked ended before its stop existed: stop it now.
	if ended && stop != nil {
		stop()
	}
	return k
}

func (r *bootRun) endProcess(name string) {
	r.mu.Lock()
	for _, k := range r.keepers {
		if k.process == name {
			k.mu.Lock()
			k.ended = true
			k.mu.Unlock()
		}
	}
	r.mu.Unlock()
}

// wave is a registrar process's boot: every role's registration at once, as each claim's machine
// takes its own decision. A role that trading names starts its agent when its call returns.
func (r *bootRun) wave(ctx context.Context, client *cipher.Client, process string, roles []*bootRole, blocked, trading func(*bootRole) bool) *sync.WaitGroup {
	var pending sync.WaitGroup
	for _, role := range roles {
		r.keepRuns.Add(1)
		pending.Add(1)
		go func() {
			defer pending.Done()
			defer r.keepRuns.Done()
			r.keep(ctx, client, process, role, blocked(role))
			if trading(role) {
				r.startRole(role)
			}
		}()
	}
	return &pending
}

// at waits for moment d of the timeline, records the step as late where it starts more than
// bootLate after it, and fails the run as a harness failure where a component has died.
func (r *bootRun) at(d time.Duration) {
	r.t.Helper()
	if wait := time.Until(r.start.Add(d)); wait > 0 {
		time.Sleep(wait)
	}
	r.diagnostics.setPhase("t+" + d.String())
	if late := time.Since(r.start.Add(d)); late > bootLate {
		r.late = append(r.late, fmt.Sprintf("%s by %s", d, late.Round(time.Millisecond)))
	}
	r.alive()
}

// alive fails the run as a setup failure where the issuer, a cipherd, Dispatch or a sidecar has
// stopped: a run with a dead component is no run of K9.
func (r *bootRun) alive() {
	r.t.Helper()
	for _, p := range append([]*bootProcess{r.infra.issuerProcess}, r.infra.brokers...) {
		if ended, err := p.exited(); ended {
			r.t.Fatalf("setup: %s ended during the timeline: %v", p.name, err)
		}
	}
	if err := r.dispatch.command.Process.Signal(syscall.Signal(0)); err != nil {
		r.diagnostics.record(bootDiagnostic{Component: "dispatch", Operation: "exit-observed", Side: "component", Direction: "process"}, err)
		r.t.Fatalf("setup: Dispatch ended during the timeline: %v", err)
	}
	if err := r.infra.running(); err != nil {
		r.t.Fatalf("setup: %v", err)
	}
}

func bootIndexed(roles []*bootRole, from, to int) func(*bootRole) bool {
	set := map[*bootRole]bool{}
	for _, role := range roles[from:to] {
		set[role] = true
	}
	return func(role *bootRole) bool { return set[role] }
}

func bootNone(*bootRole) bool { return false }

// timeline is K9's restart, replace, all and upgrade cases, from minute 0 to minute 32.
func (r *bootRun) timeline() {
	upgrade, restart := r.scenario == "upgrade", r.scenario == "restart"
	untaken := bootIndexed(r.originals, bootUntaken, bootSessions)
	ctxA, endA := context.WithCancel(context.Background())
	defer endA()
	a := r.registrar("A")
	r.at(time.Minute)
	rolesA := r.originals
	if upgrade {
		rolesA = append(append([]*bootRole(nil), r.originals[:bootUpgradeRelaunched]...), r.originals[bootUntaken:]...)
	}
	pendingA := r.wave(ctxA, a, "A", rolesA, untaken, bootNone)
	outagesA := &sync.WaitGroup{}
	if upgrade {
		// Late in A's life, so each retry the 503 asks for is still waiting when A ends.
		r.at(2*time.Minute - 3*time.Second)
		for _, role := range r.originals[bootUpgradeRelaunched:bootUntaken] {
			role.mu.Lock()
			role.firstOutage = true
			role.mu.Unlock()
			r.infra.hop.fault(role.session, bootFault{mode: "outage"})
		}
		outagesA = r.wave(ctxA, a, "A", r.originals[bootUpgradeRelaunched:bootUntaken], bootNone,
			bootIndexed(r.originals, bootUpgradeNewPods, bootUntaken))
	}
	r.at(2 * time.Minute)
	endA()
	pendingA.Wait()
	outagesA.Wait()
	r.endProcess("A")
	if upgrade {
		// B is the first boot after the migration: no claim records a taken registration.
		for _, role := range r.originals {
			role.mu.Lock()
			role.marker = ""
			role.mu.Unlock()
			r.infra.hop.fault(role.session, bootFault{})
		}
	}
	ctxB, endB := context.WithCancel(context.Background())
	defer endB()
	b := r.registrar("B")
	pendingB := r.wave(ctxB, b, "B", r.originals, bootNone, untaken)
	r.at(2*time.Minute + 5*time.Second)
	switch {
	case upgrade:
		for _, role := range r.originals[bootUpgradeRelaunched:bootUpgradeNewPods] {
			r.startRole(role)
		}
	case !restart:
		for _, role := range r.fresh {
			r.keepRuns.Add(1)
			go func() {
				defer r.keepRuns.Done()
				r.keep(ctxB, b, "B", role, false)
				r.startRole(role)
			}()
		}
		r.swap(ctxB, b, r.relaunches)
	}
	r.at(9 * time.Minute)
	if !restart {
		r.swap(ctxB, b, r.replacements)
	}
	r.at(14 * time.Minute)
	r.at(32 * time.Minute)
	pendingB.Wait()
	r.keepRuns.Wait()
	end := time.Now()
	r.cpu.stop()
	r.diagnostics.setPhase("load-stop")
	r.stopLoad()
	r.endRoles()
	r.roleRuns.Wait()
	r.diagnostics.setPhase("evaluation")
	r.complete = true
	r.condition("timeline-complete", len(r.late) == 0,
		map[string]any{"case": r.scenario, "seconds": end.Sub(r.start).Seconds(), "observed_from_minute": 2, "observed_to_minute": 32,
			"late_steps": r.late, "late_bound_seconds": bootLate.Seconds()})
	r.evaluate(end)
}

// swap stops each old role and starts its successor in the same session, each in a decision of
// its own: the successor's claim records what the old one's did of the session's taken
// registration.
func (r *bootRun) swap(ctx context.Context, client *cipher.Client, swaps []bootSwap) {
	for _, swap := range swaps {
		r.keepRuns.Add(1)
		go func() {
			defer r.keepRuns.Done()
			r.stopRole(swap.old)
			swap.old.mu.Lock()
			marker := swap.old.marker
			swap.old.mu.Unlock()
			swap.next.mu.Lock()
			swap.next.marker = marker
			swap.next.mu.Unlock()
			r.keep(ctx, client, "B", swap.next, false)
			r.startRole(swap.next)
		}()
	}
}

// startLoad offers the fixture's load from timeline zero to its end: Dispatch reads at
// bootReadsPerSecond, each presenting the next of the load roles' live tokens, and token
// exchanges at bootExchangesPerSecond, each the next load role's trade through the real broker
// client. What the broker received is read from the hop.
func (r *bootRun) startLoad() {
	ctx, cancel := context.WithCancel(context.Background())
	r.stopLoadNow = cancel
	for index, rate := range []int{bootReadsPerSecond, bootExchangesPerSecond} {
		r.load.Add(1)
		go func() {
			defer r.load.Done()
			ticker := time.NewTicker(time.Second / time.Duration(rate))
			defer ticker.Stop()
			var calls sync.WaitGroup
			defer calls.Wait()
			for n := 0; ; n++ {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
				role := r.loadRoles[n%len(r.loadRoles)]
				r.offered[index].Add(1)
				calls.Add(1)
				go func() {
					defer calls.Done()
					if index == 0 {
						r.dispatchRead(ctx, role)
					} else {
						r.exchange(ctx, role)
					}
				}()
			}
		}()
	}
}

func (r *bootRun) stopLoad() {
	if r.stopLoadNow != nil {
		r.stopLoadNow()
		r.load.Wait()
		r.stopLoadNow = nil
	}
}

// dispatchRead is one client-facing Dispatch read with role's live token, from 127.0.0.2 with the
// role's pod address in X-Forwarded-For, as Dispatch's load balancer appends it.
func (r *bootRun) dispatchRead(ctx context.Context, role *bootRole) {
	start := time.Now()
	entry := bootRequest{ID: r.traffic.next.Add(1), Phase: "offered", Operation: "dispatch-read", Caller: "dispatch-load",
		Source: role.source, Session: role.session, Start: start, Deadline: start.Add(10 * time.Second)}
	defer func() {
		entry.End = time.Now()
		r.traffic.add(entry)
	}()
	token := role.token.Load()
	if token == nil {
		entry.Code = "NO_FIXTURE_TOKEN"
		r.workloadErrors.Add(1)
		return
	}
	call, cancel := context.WithDeadline(ctx, entry.Deadline)
	defer cancel()
	request, err := http.NewRequestWithContext(call, http.MethodGet, r.dispatch.base+"/api/v1/whoami", nil)
	if err != nil {
		r.workloadErrors.Add(1)
		return
	}
	request.Header.Set("Authorization", "DPoP "+token.AccessToken)
	request.Header.Set("X-Forwarded-For", role.source+", 192.0.2.1")
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(role.key, r.reader)}).Do(request)
	switch {
	case err != nil && ctx.Err() != nil:
		entry.Code = "LOAD_STOPPED"
	case err != nil && call.Err() != nil:
		entry.DeadlineReached = true
		r.unansweredReads.Add(1)
	case err != nil:
		entry.Code = "CLIENT_ERROR"
		r.workloadErrors.Add(1)
	default:
		var refusal struct {
			Code string `json:"code"`
		}
		raw, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
		_ = response.Body.Close()
		_ = json.Unmarshal(raw, &refusal)
		entry.Status, entry.Code = response.StatusCode, refusal.Code
	}
}

// exchange is one trade of role's through the real broker client, whose token then backs the
// role's next reads.
func (r *bootRun) exchange(ctx context.Context, role *bootRole) {
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	token, err := r.roleClient(role, "exchange-load").Token(call)
	var refused *cipherclient.RefusedError
	switch {
	case err == nil:
		role.token.Store(token)
	case errors.As(err, &refused) && refused.Permanent():
		r.loadRefusals.Add(1)
	}
}
