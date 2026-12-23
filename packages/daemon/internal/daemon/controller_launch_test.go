package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func controllerLaunched(t *testing.T, rt *fake.Runtime, token claim.Token) runtime.SpawnSpec {
	t.Helper()
	testwait.Eventually(t, "the daemon to launch its controller", func() bool {
		for _, call := range rt.CallsOf("Spawn") {
			if call.Spec.Claim == token {
				return true
			}
		}
		return false
	})
	return lastLaunch(t, rt, token)
}

func registeredLaunch(t *testing.T, d *daemon, record *built, launch runtime.SpawnSpec, session string) (*shim, api.ControllerRegisterResponse) {
	t.Helper()
	sh := dialShimUntilAcked(t, record.address, launch.BootToken)
	testwait.Eventually(t, "the hello to reach the controller's machine", func() bool {
		return d.claim(launch.Claim).State == string(supervise.StateShimConnected)
	})
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller's launch as %s = %d; body %s", session, status, body)
	}
	var registration api.ControllerRegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		t.Fatalf("decode %s as the controller's registration: %v", body, err)
	}
	return sh, registration
}

func TestTheDaemonLaunchesItsControllerAndHandsItTheStartMessage(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	d := startDaemon(t, cfg, fakeRuntime(rt, &record))
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)
	if launch.Role != claim.RoleController || launch.Issue != "" || launch.Tree != "" || !launch.Repository.IsZero() || launch.BootToken == "" {
		t.Fatalf("the controller was launched as %+v, want the controller role on no issue, no repository, with a boot token", launch)
	}

	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusConflict || !strings.Contains(string(body), "controller: daemon") {
		t.Fatalf("the operator's controller secret = %d %s, want 409 naming controller: daemon", status, body)
	}

	sh := dialShim(t, record.address, launch.BootToken)
	testwait.Eventually(t, "the hello to reach the controller's machine", func() bool {
		return d.claim(token).State == string(supervise.StateShimConnected)
	})
	status, body = d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_controller", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_controller", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register the controller with its boot token = %d; body %s", status, body)
	}
	var registration api.ControllerRegisterResponse
	decoder := json.NewDecoder(strings.NewReader(string(body)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&registration); err != nil {
		t.Fatalf("decode %s as the controller's registration: %v", body, err)
	}
	if registration.ClaimToken != token || registration.Role != claim.RoleController || registration.Generation != launch.Generation || registration.Secret == "" {
		t.Fatalf("the controller's registration = %+v, want %s, role controller, generation %d, a secret", registration, token, launch.Generation)
	}
	state := d.state()
	if locator := state.ControllerLocator; locator == nil || locator.SessionID != "ses_controller" {
		t.Fatalf("controllerLocator = %+v, want the daemon's controller's session", locator)
	}
	if view, listed := state.Issues[""]; listed {
		t.Fatalf("the state lists the controller's claim as an issue keyed \"\": %+v", view)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_controller", Secret: registration.Secret}, false); status != http.StatusOK {
		t.Fatalf("the controller's grant = %d; body %s", status, body)
	}

	if status, body := d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: "ses_controller", Secret: registration.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready = %d; body %s", status, body)
	}
	prompt := sh.prompt()
	if prompt.Message != ControllerStartMessage {
		t.Fatalf("the controller was prompted %q, want the start message %q", prompt.Message, ControllerStartMessage)
	}
	sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
	sh.send(shimwire.AgentStart{})
	sh.send(shimwire.AgentEnd{})
	sh.send(shimwire.PromptResult{ID: prompt.ID, AgentInvoked: true})
	testwait.Eventually(t, "the start turn to end", func() bool {
		c := d.claim(token)
		return c.State == string(supervise.StateIdle) && c.Pending == nil
	})
}

func TestTheOperatorsDaemonLaunchesNoController(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := fake.NewRuntime()
	d := startDaemon(t, cfg, fakeRuntime(rt, &built{}))
	if status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true); status != http.StatusOK {
		t.Fatalf("the operator's controller secret = %d %s, want 200", status, body)
	}
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Role == claim.RoleController {
			t.Fatalf("the operator's daemon launched a controller: %+v", call.Spec)
		}
	}
}

type reviewAppInstalledNowhere struct{ *workflowTokenRecorder }

func (reviewAppInstalledNowhere) InstalledOwners(_ context.Context, role appauth.AppRole) ([]string, error) {
	if role == appauth.Review {
		return nil, nil
	}
	return []string{"acme"}, nil
}

func TestADaemonLaunchedControllerWhoseReviewAppIsInstalledOnNoAccountIsToldItHasNoGitHubOwner(t *testing.T) {
	t.Parallel()
	const told = "Your role's GitHub App is installed on no owner, so you have no GitHub owner and its token reaches no repository."
	for _, tc := range []struct {
		name    string
		runtime func(t *testing.T) config.Runtime
	}{
		{name: "tmux"},
		{name: "kubernetes", runtime: func(t *testing.T) config.Runtime { return kubernetesConfig(t, "https://127.0.0.1:1").Runtime }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := workflowConfig(t, workflowNATS(t))
			if tc.runtime != nil {
				cfg.Runtime = tc.runtime(t)
			}
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			rt := fake.NewRuntime()
			o := fakeRuntime(rt, &built{})
			o.workflowTokens = reviewAppInstalledNowhere{&workflowTokenRecorder{}}
			startDaemon(t, cfg, o)
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			launch := controllerLaunched(t, rt, claim.ControllerToken(project))
			if !strings.Contains(launch.Prompt.Addressing, told) {
				t.Fatalf("the controller's addressing under %s is %q, want it to say %q: its review App is installed on no account",
					cfg.Runtime.Name, launch.Prompt.Addressing, told)
			}
		})
	}
}

func controllerSpawns(rt *fake.Runtime, token claim.Token) int {
	spawns := 0
	for _, call := range rt.CallsOf("Spawn") {
		if call.Spec.Claim == token {
			spawns++
		}
	}
	return spawns
}

// awaitOrphanSweeps waits until the orphan sweep (reconcileOrphans) has run n more times than when
// the wait began, each run one ReconcileOrphans call of rt at orphanGrace, which the boot's own
// reconciliation does not pass: n runs span at least n-1 of its intervals. Under
// `controller: operator` no keeper runs and the boot leaves the controller out of its relaunches of
// unfinished launches, so the sweep is the one pass left that could launch it.
func awaitOrphanSweeps(t *testing.T, rt *fake.Runtime, n int) {
	t.Helper()
	swept := func() int {
		runs := 0
		for _, call := range rt.CallsOf("ReconcileOrphans") {
			if call.Grace == orphanGrace {
				runs++
			}
		}
		return runs
	}
	seen := swept()
	testwait.Eventually(t, fmt.Sprintf("%d more runs of the orphan sweep", n), func() bool {
		return swept() >= seen+n
	})
}

func sendKeeperTick(t *testing.T, ticks chan<- time.Time) {
	t.Helper()
	select {
	case ticks <- time.Now():
	case <-testwait.Context(t).Done():
		t.Fatal("the controller keeper's loop stopped taking its ticks: no pass took one before the test binary's deadline")
	}
}

func TestForgetSessionLetsTheControllerKeeperSpawnFresh(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	clock := &hourClock{}
	o.orphanSweep, o.controllerRetry, o.clock = 2*time.Second, 100*time.Millisecond, clock
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	failedAt := &atomic.Int64{}
	failedAt.Store(-1)
	d := startDaemonLogging(t, cfg, o, slog.New(keeperSawFailure{Handler: quietLogger().Handler(), token: token,
		spawns: func() int { return controllerSpawns(rt, token) }, failedAt: failedAt, failed: func() { clock.pass(time.Hour) }}))
	launch := controllerLaunched(t, rt, token)
	registeredLaunch(t, d, &record, launch, "ses_controller")
	refused := fake.SpawnResult{Err: errors.New("the session table holds no such session")}
	rt.ScriptResume(refused, refused, refused)
	rt.Emit(runtime.Observation{Locator: *d.claim(token).Locator, Kind: runtime.Gone})
	testwait.Eventually(t, "the controller's missing-session launches to fail", func() bool {
		return d.claim(token).State == string(supervise.StateFailed)
	})

	status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/forget-session",
		api.ForgetSessionRequest{Session: "ses_controller"}, true)
	if status != http.StatusOK {
		t.Fatalf("forget-session = %d %s, want 200", status, body)
	}
	var forgotten api.OperatorClaim
	if err := json.Unmarshal(body, &forgotten); err != nil {
		t.Fatalf("decode forget-session response %s: %v", body, err)
	}
	if forgotten.Session != "" || forgotten.SessionFile != "" || forgotten.State != string(supervise.StateFailed) {
		t.Fatalf("forget-session answered %+v, want a failed controller with no session", forgotten)
	}
	testwait.Eventually(t, "the controller keeper to start a fresh controller", func() bool {
		return controllerSpawns(rt, token) == 2 && d.claim(token).State == string(supervise.StateLaunching)
	})
	if spawn := lastLaunch(t, rt, token); spawn.ResumeSessionFile != "" {
		t.Fatalf("the keeper's controller launch resumed %q, want a fresh spawn", spawn.ResumeSessionFile)
	}
}

const keeperStoppedLine = "controller: the daemon's controller stopped; retrying it with fresh budgets"

type keeperSawFailure struct {
	slog.Handler
	token    claim.Token
	spawns   func() int
	failedAt *atomic.Int64
	failed   func()
}

func (h keeperSawFailure) Handle(ctx context.Context, r slog.Record) error {
	if r.Message == keeperStoppedLine {
		var token, state string
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "claim":
				token = a.Value.String()
			case "state":
				state = a.Value.String()
			}
			return true
		})
		if token == string(h.token) && state == string(supervise.StateFailed) {
			if h.failedAt.CompareAndSwap(-1, int64(h.spawns())) && h.failed != nil {
				h.failed()
			}
		}
	}
	return h.Handler.Handle(ctx, r)
}

func (h keeperSawFailure) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h keeperSawFailure) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func TestTheKeeperRetriesAControllerWhoseLaunchesRanOut(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	refused := errors.New("the cluster refused the Sandbox")
	rt.ScriptSpawn(fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused}, fake.SpawnResult{Err: refused})
	o := fakeRuntime(rt, &built{})
	clock := &hourClock{}
	o.orphanSweep, o.controllerRetry, o.clock = 50*time.Millisecond, 200*time.Millisecond, clock
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	failedAt := &atomic.Int64{}
	failedAt.Store(-1)
	log := slog.New(keeperSawFailure{Handler: quietLogger().Handler(), token: token,
		spawns: func() int { return controllerSpawns(rt, token) }, failedAt: failedAt, failed: func() { clock.pass(time.Hour) }})
	d := startDaemonLogging(t, cfg, o, log)
	testwait.Eventually(t, "the controller's refused launches to fail its claim", func() bool {
		return failedAt.Load() >= 0
	})
	if spawns := failedAt.Load(); spawns != int64(cfg.LaunchFailureLimit) {
		t.Fatalf("the controller's claim failed after %d launches, want %d refused", spawns, cfg.LaunchFailureLimit)
	}
	testwait.Eventually(t, "the keeper to retry the failed controller on fresh budgets", func() bool {
		c := d.claim(token)
		return controllerSpawns(rt, token) == cfg.LaunchFailureLimit+1 && c.State == string(supervise.StateLaunching) &&
			c.Budgets.LaunchFailures == 0
	})
}

func TestARestartedDaemonReadoptsItsControllerAndLaunchesNoSecond(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	controllerLaunched(t, rt, token)
	testwait.Eventually(t, "the store to record the controller's launched process", func() bool {
		return storedClaim(t, cfg, token).Locator != nil
	})
	d.stop()

	rebindHeldPorts(t, &cfg)
	ticks := make(chan time.Time)
	o.keeperTicks = ticks
	d = startDaemon(t, cfg, o)
	testwait.Eventually(t, "the restarted daemon to supervise its controller's claim", func() bool {
		return d.claim(token).State == string(supervise.StateLaunching)
	})
	for range 6 {
		sendKeeperTick(t, ticks)
	}
	awaitOrphanSweeps(t, rt, 6)
	record.mu.Lock()
	listener := record.conns.(*stream.Listener)
	record.mu.Unlock()
	testwait.Receive(t, "the controller's machine to decide every event posted to it", listener.Drain(token))
	if spawns := controllerSpawns(rt, token); spawns != 1 {
		t.Fatalf("the controller was spawned %d times across the restart, want once", spawns)
	}
}

func TestADaemonSwitchedBackToTheOperatorStopsItsControllersClaim(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	launch := controllerLaunched(t, rt, token)
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if state := d.claim(token).State; state != string(supervise.StateRetired) {
		t.Fatalf("the controller's claim is %s once the operator's daemon booted, want retired", state)
	}
	released := false
	for _, call := range rt.CallsOf("Release") {
		released = released || call.Released.Claim == token
	}
	if !released {
		t.Fatalf("the operator's daemon never released the controller's process; runtime calls %+v", rt.Calls())
	}
	awaitOrphanSweeps(t, rt, 6)
	if spawns := controllerSpawns(rt, token); spawns != 1 {
		t.Fatalf("the controller was spawned %d times across the switch, want once", spawns)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: "ses_pod", OmpSessionFile: "/sessions/pod.jsonl",
		AgentID: "ses_pod", PluginContract: api.DaemonAPIVersion(),
	}, false); status == http.StatusOK {
		t.Fatalf("the stopped controller's launch registered = %d; body %s", status, body)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true); status != http.StatusOK {
		t.Fatalf("the operator's controller secret = %d %s, want 200", status, body)
	}
}

func TestASwitchedBackDaemonRegistersNoEarlierLaunchOfItsController(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	first := controllerLaunched(t, rt, token)
	dialShim(t, record.address, first.BootToken)
	testwait.Eventually(t, "the hello to reach the controller's machine", func() bool {
		return d.claim(token).State == string(supervise.StateShimConnected)
	})
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: first.BootToken, SessionID: "ses_first", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_first", PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the controller's first launch = %d; body %s", status, body)
	}
	rt.Emit(runtime.Observation{Locator: *d.claim(token).Locator, Kind: runtime.Gone, Detail: "pod gone"})
	testwait.Eventually(t, "the controller's relaunch", func() bool {
		c := d.claim(token)
		return c.Generation == first.Generation+1 && c.State == string(supervise.StateLaunching) && c.Locator != nil
	})
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if state := d.claim(token).State; state != string(supervise.StateRetired) {
		t.Fatalf("the controller's claim is %s once the operator's daemon booted, want retired", state)
	}
	if locator := d.state().ControllerLocator; locator != nil {
		t.Errorf("controllerLocator = %+v once the operator's daemon stopped the controller, want none", locator)
	}
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: first.BootToken, SessionID: "ses_stale", OmpSessionFile: "/sessions/stale.jsonl",
		AgentID: "ses_stale", PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != claim.InvalidBootToken.Status || !strings.Contains(string(body), claim.InvalidBootToken.Message) {
		t.Fatalf("the first launch's boot token registered on the operator's daemon = %d %s, want %d %q",
			status, body, claim.InvalidBootToken.Status, claim.InvalidBootToken.Message)
	}
}

func TestASwitchedBackDaemonWhoseStopFailsLeavesItsControllerRegistered(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	_, registration := registeredLaunch(t, d, &record, controllerLaunched(t, rt, token), "ses_pod")
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	refused := errors.New("the cluster refused the Sandbox delete")
	rt.FailReleaseOf(token, refused)
	err = run(context.Background(), cfg, quietLogger(), bootEnviron(cfg, o))
	if err == nil || !strings.Contains(err.Error(), "stop "+string(token)) || !strings.Contains(err.Error(), refused.Error()) {
		t.Fatalf("the operator's daemon whose stop of the controller failed booted with %v, want a refusal naming the stop of %s", err, token)
	}

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt.FailReleaseOf(token, nil)
	d = startDaemon(t, cfg, o)
	if locator := d.state().ControllerLocator; locator == nil || locator.SessionID != "ses_pod" {
		t.Errorf("controllerLocator = %+v after the refused switch back, want the re-adopted pod's session ses_pod", locator)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_pod", Secret: registration.Secret}, false); status != http.StatusOK {
		t.Errorf("the re-adopted controller's grant = %d %s, want 200", status, body)
	}
	if state := d.claim(token).State; state == string(supervise.StateRetired) {
		t.Errorf("the controller's claim is %s after the refused switch back, want it re-adopted", state)
	}
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if state := d.claim(token).State; state != string(supervise.StateRetired) {
		t.Errorf("the controller's claim is %s once the operator's daemon stopped it, want retired", state)
	}
	if locator := d.state().ControllerLocator; locator != nil {
		t.Errorf("controllerLocator = %+v once the operator's daemon stopped the controller, want none", locator)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_pod", Secret: registration.Secret}, false); status != http.StatusForbidden {
		t.Errorf("the stopped controller's grant = %d %s, want 403", status, body)
	}
}

func TestASwitchedBackDaemonEndsOnlyItsStoppedControllersRegistration(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	var record built
	o := fakeRuntime(rt, &record)
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	_, registration := registeredLaunch(t, d, &record, controllerLaunched(t, rt, token), "ses_pod")
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status != http.StatusOK {
		t.Fatalf("stop the controller's claim = %d; body %s", status, body)
	}
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if locator := d.state().ControllerLocator; locator != nil {
		t.Errorf("controllerLocator = %+v once the operator's daemon booted, want the stopped controller's registration ended", locator)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: "ses_pod", Secret: registration.Secret}, false); status != http.StatusForbidden {
		t.Errorf("the stopped controller's grant = %d %s, want 403", status, body)
	}
	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the operator's controller secret = %d %s, want 200", status, body)
	}
	var secret api.ControllerSecretResponse
	if err := json.Unmarshal(body, &secret); err != nil {
		t.Fatal(err)
	}
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: secret.Secret, SessionID: "ses_operator", OmpSessionFile: "/sessions/operator.jsonl",
		AgentID: "ses_operator", PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the operator's controller = %d; body %s", status, body)
	}
	d.stop()

	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	if locator := d.state().ControllerLocator; locator == nil || locator.SessionID != "ses_operator" {
		t.Errorf("controllerLocator = %+v after another boot, want the operator's controller ses_operator", locator)
	}
}

func TestASwitchedBackDaemonLeavesAnOperatorsUnregisteredCapability(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	controllerLaunched(t, rt, token)
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if c := d.claim(token); c.State != string(supervise.StateRetired) || c.Session != "" {
		t.Fatalf("the never-registered controller's claim is %s with session %q, want retired with none", c.State, c.Session)
	}
	status, body := d.request(http.MethodPost, "/legion/v1/controller/secret", api.ControllerSecretRequest{PluginContract: api.DaemonAPIVersion()}, true)
	if status != http.StatusOK {
		t.Fatalf("the operator's controller secret = %d %s, want 200", status, body)
	}
	var secret api.ControllerSecretResponse
	if err := json.Unmarshal(body, &secret); err != nil {
		t.Fatal(err)
	}
	d.stop()

	rebindHeldPorts(t, &cfg)
	d = startDaemon(t, cfg, o)
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: secret.Secret, SessionID: "ses_operator", OmpSessionFile: "/sessions/operator.jsonl",
		AgentID: "ses_operator", PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("the operator's controller registering with the capability minted before the restart = %d %s, want 200", status, body)
	}
}

func TestASwitchedBackDaemonNeverLaunchesAControllerLaunchACrashCutShort(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Role: claim.RoleController, Generation: 1,
		State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("cut-short-" + randomSuffix(t)),
	})
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	o.orphanSweep = 50 * time.Millisecond
	d := startDaemon(t, cfg, o)
	if state := d.claim(token).State; state != string(supervise.StateRetired) {
		t.Fatalf("the controller launch a crash cut short is %s once the operator's daemon booted, want retired", state)
	}
	awaitOrphanSweeps(t, rt, 6)
	if spawns := controllerSpawns(rt, token); spawns != 0 {
		t.Fatalf("the operator's daemon spawned the controller %d times, want none", spawns)
	}
}
