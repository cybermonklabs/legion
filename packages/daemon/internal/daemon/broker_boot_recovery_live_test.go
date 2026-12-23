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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	bootSessions           = 1900
	bootPods               = 630
	bootUntaken            = 1880
	bootFresh              = 100
	bootRelaunched         = 50
	bootReplaced           = 300
	bootLoadRoles          = 180
	bootReadsPerSecond     = 29
	bootExchangesPerSecond = 15
	bootWriteBound         = 5 * time.Second
	bootLate               = 2 * time.Second
)

const (
	bootYoung             = 1760
	bootUpgradeRelaunched = 1868
	bootUpgradeNewPods    = 1874
)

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

type bootAttempt struct {
	number int
	asked  time.Time
}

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

func (k *bootKeeper) end() {
	k.mu.Lock()
	k.ended = true
	stop := k.stop
	k.mu.Unlock()
	if stop != nil {
		stop()
	}
}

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

	proxyObserver            bootProxyObserver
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

//nolint:paralleltest // its 32-minute timeline measures nginx sidecars a CPU quota holds, which any test beside it would load.
func TestBrokerBootRecoveryLive(t *testing.T) {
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
	r.baseTransport = &http.Transport{Proxy: nil, TLSClientConfig: r.infra.tls, DisableKeepAlives: true, ForceAttemptHTTP2: false,
		TLSHandshakeTimeout: 30 * time.Second, DialContext: r.infra.dialer.DialContext}
	r.diagnostics.registerTransport(r.baseTransport)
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
	testwait.Returns(t, "every role's run to return after the roles' end", r.roleRuns.Wait)
}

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
	r.proxyObserver.diagnostics = r.diagnostics
	front := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(target)
			p.Out = p.Out.WithContext(context.WithValue(p.Out.Context(), bootDiagnosticRequestIDKey{}, &atomic.Int64{}))
		},
		Transport: r.transport(bootTransport{caller: "dispatch", source: bootDispatchSource, limit: bootDispatchDeadline,
			failed: r.proxyObserver.recordTransportError}),
		ModifyResponse: r.proxyObserver.modifyResponse,
		ErrorHandler:   r.proxyObserver.errorHandler,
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

func (r *bootRun) transport(out bootTransport) http.RoundTripper {
	out.base = r.baseTransport
	out.traffic = r.traffic
	out.diagnostics = r.diagnostics
	return out
}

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

func (r *bootRun) registrar(process string) *cipher.Client {
	sink := slog.NewJSONHandler(bootEvidenceFile(r.t, r.dir, "daemon-"+process+".log"), &slog.HandlerOptions{Level: slog.LevelDebug})
	return &cipher.Client{
		URL: r.infra.origin, TokenFile: r.infra.registrar,
		HTTP: &http.Client{Transport: r.transport(bootTransport{caller: "daemon", process: process, source: bootDaemonSource}), Timeout: bootWriteBound},
		Log:  slog.New(&bootLogHandler{run: r, process: process, sink: sink}),
	}
}

func (r *bootRun) prepare() {
	t := r.t
	for i := range bootSessions {
		pod := i
		if r.scenario == "upgrade" && i >= bootUpgradeNewPods && i < bootUntaken {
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

type bootSubject struct{ token string }

func (s bootSubject) Token(context.Context) (string, string, error) {
	return s.token, "urn:envoy:params:oauth:token-type:kubernetes-service-account", nil
}

func (bootSubject) Describe() string { return "the fixture pod's exchange token" }

func (r *bootRun) roleClient(role *bootRole, caller string) *cipherclient.Client {
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(r.infra.origin), Key: role.key, Session: role.session, Subject: bootSubject{role.exchangeToken},
		NoLauncherCredential: true,
		HTTP:                 &http.Client{Transport: r.transport(bootTransport{caller: caller, source: role.source, session: role.session, key: role.thumbprint})},
		Log:                  r.roleLog.With("caller", caller, "pod", role.pod, "generation", role.generation),
	})
	if err != nil {
		panic(err)
	}
	return client
}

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
	testwait.Returns(r.t, "registrar A's wave of Keep calls to return after A's end", pendingA.Wait)
	testwait.Returns(r.t, "registrar A's outage wave to return after A's end", outagesA.Wait)
	r.endProcess("A")
	if upgrade {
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
	testwait.Returns(r.t, "registrar B's wave of Keep calls to return", pendingB.Wait)
	testwait.Returns(r.t, "every Keep call, swaps and fresh roles included, to return", r.keepRuns.Wait)
	end := time.Now()
	r.cpu.stop()
	r.diagnostics.setPhase("load-stop")
	r.stopLoad()
	r.endRoles()
	testwait.Returns(r.t, "every role's run to return after the roles' end", r.roleRuns.Wait)
	r.diagnostics.setPhase("evaluation")
	r.complete = true
	r.condition("timeline-complete", len(r.late) == 0,
		map[string]any{"case": r.scenario, "seconds": end.Sub(r.start).Seconds(), "observed_from_minute": 2, "observed_to_minute": 32,
			"late_steps": r.late, "late_bound_seconds": bootLate.Seconds()})
	r.evaluate(end)
}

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
	if stop := r.stopLoadNow; stop != nil {
		r.stopLoadNow = nil
		stop()
		testwait.Returns(r.t, "the two load loops and their calls in flight to end", r.load.Wait)
	}
}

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
