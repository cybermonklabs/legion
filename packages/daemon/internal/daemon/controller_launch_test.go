package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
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
	return sh, registerControllerLaunch(t, d, launch, session)
}

func registerControllerLaunch(t *testing.T, d *daemon, launch runtime.SpawnSpec, session string) api.ControllerRegisterResponse {
	t.Helper()
	testwait.Eventually(t, "the hello to reach the controller's machine", func() bool {
		return claimHeldIn(d.claim(launch.Claim), supervise.StateShimConnected, d.stored(launch.Claim))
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
	return registration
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
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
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
		return claimHeldIn(c, supervise.StateIdle, nil) && c.Pending == nil
	})
}

func TestTheDaemonsControllerStartsOnceWhenGitHubAuthorizationSucceeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		outage time.Duration
	}{
		{"initial_ready", 0},
		{"after_temporary_refusal", 5 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			token := claim.ControllerToken(project)
			rt := fake.NewRuntime()
			rt.ScriptSpawn(fake.SpawnResult{Locator: runtime.Locator{
				Runtime:                    runtime.RuntimeTmux,
				Claim:                      token,
				Incarnation:                "31001:900001",
				Tmux:                       &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
				GitHubEnrollmentThumbprint: "example-controller-key",
			}})
			clock := &heldClock{at: time.Now()}
			broker := &controllerReadyBroker{clock: clock, availableAt: clock.Now().Add(tc.outage)}
			var record built
			o := fakeRuntime(rt, &record)
			o.clock = clock
			o.keeperTicks = make(chan time.Time)
			booted := make(chan *supervisor, 1)
			o.bootSupervisor = func(s *supervisor) {
				s.deps.Secrets = broker
				booted <- s
			}
			d := startDaemon(t, cfg, o)
			sup := testwait.Receive(t, "the daemon's supervisor", booted)
			launch := controllerLaunched(t, rt, token)
			const session = "ses_example_controller"
			sh := dialHelloUntilAcked(t, record.address, shimwire.Hello2{BootToken: launch.BootToken, GitHubRoleStep: true})
			var authorizations, prompts atomic.Int64
			var socketStep atomic.Pointer[string]
			sh.serve(func() {
				for {
					line, err := sh.lines.ReadBytes('\n')
					if err != nil {
						return
					}
					frame, err := shimwire.Decode(line)
					if err != nil {
						t.Errorf("decode the controller shim's frame: %v", err)
						return
					}
					var reply shimwire.Frame
					switch f := frame.(type) {
					case shimwire.NegotiateProtocol:
						reply = shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true}
					case shimwire.AgentSecretsEnrollment:
						reply = shimwire.AgentSecretsEnrollmentResult{ID: f.ID, OK: true}
					case shimwire.GitHubSessionStep:
						if f.Active {
							authorizations.Add(1)
							socketStep.Store(&f.StepID)
							if f.EnrollmentID != controllerReadyEnrollment || f.StepID == "" || f.Session != session {
								t.Errorf("controller GitHub session = %+v, want the signed controller session for %s", f, session)
							}
							var request struct {
								Unreachable json.RawMessage `json:"unreachable"`
							}
							if err := json.Unmarshal(line, &request); err != nil || request.Unreachable != nil {
								t.Errorf("controller GitHub step request contains an outage status or is unreadable: %s (%v)", line, err)
							}
						}
						reply = shimwire.GitHubSessionStepResult{ID: f.ID, OK: true}
					case shimwire.Prompt:
						prompts.Add(1)
						if f.Message != ControllerStartMessage {
							t.Errorf("controller prompt = %q, want %q", f.Message, ControllerStartMessage)
						}
						reply = shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}
					default:
						continue
					}
					if err := sh.writer.WriteFrame(reply); err != nil {
						t.Errorf("answer the controller shim's %s: %v", frame.FrameType(), err)
						return
					}
				}
			})
			registration := registerControllerLaunch(t, d, launch, session)
			confirmed := func() bool {
				t.Helper()
				var confirmed bool
				err := d.storePool().QueryRow(t.Context(),
					`select confirmed_at is not null from claim_launches where claim = $1 and generation = $2`,
					string(token), int64(launch.Generation)).Scan(&confirmed)
				if err != nil {
					t.Fatalf("read launch confirmation for %s generation %d: %v", token, launch.Generation, err)
				}
				return confirmed
			}
			if confirmed() {
				t.Fatal("the launch was confirmed before the controller said ready")
			}

			ready := claim.ReadyRequest{ClaimToken: token, SessionID: session, Secret: registration.Secret, Generation: launch.Generation}
			for attempt := 1; attempt <= 3; attempt++ {
				status, delay := controllerReadyRetry(t, d, ready, clock.Now())
				if status == http.StatusNoContent {
					if clock.Now().Before(broker.availableAt) {
						t.Fatal("ready succeeded while the broker was still refusing controller authorization")
					}
					break
				}
				if tc.outage == 0 || (status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests) {
					t.Fatalf("ready attempt %d answered %d, want success or a retryable authorization refusal during the outage", attempt, status)
				}
				state, launchConfirmed := d.stored(token)(), confirmed()
				if state != supervise.StateRegistered || launchConfirmed || prompts.Load() != 0 || authorizations.Load() != 0 {
					t.Fatalf("refused ready attempt %d left state %s, confirmed=%t, prompts=%d, active GitHub sessions=%d",
						attempt, state, launchConfirmed, prompts.Load(), authorizations.Load())
				}
				if attempt < 3 {
					clock.advance(delay)
				}
			}
			clock.advance(tc.outage + 5*time.Second)
			testwait.Returns(t, "the controller's authorization retry to return", func() {
				clock.fireKind(supervise.TimerGitHubRole)
			})
			m, ok := sup.Machine(token)
			if !ok {
				t.Fatalf("the daemon holds no controller machine for %s", token)
			}
			testwait.Returns(t, "the controller's prompt sends to settle", m.Wait)
			if n := authorizations.Load(); n != 1 {
				t.Fatalf("the controller received %d active GitHub sessions, want one after authorization succeeded", n)
			}
			if step := socketStep.Load(); step == nil || *step != m.Claim().GitHubRole.Step {
				t.Fatalf("controller socket step = %v, claim step = %q", step, m.Claim().GitHubRole.Step)
			}
			if state := d.stored(token)(); state != supervise.StateReady && state != supervise.StateWorking {
				t.Errorf("the controller is durably %s, want ready or working after authorization succeeded", state)
			}
			if !confirmed() {
				t.Errorf("the authorization succeeded but controller launch %d is unconfirmed", launch.Generation)
			}
			if n := prompts.Load(); n != 1 {
				t.Errorf("the authorized controller received %d startup prompts, want exactly one", n)
			}
		})
	}
}

func controllerReadyRetry(t *testing.T, d *daemon, ready claim.ReadyRequest, now time.Time) (int, time.Duration) {
	t.Helper()
	body, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.base+"/legion/v1/claims/ready", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := d.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	value := strings.TrimSpace(response.Header.Get("Retry-After"))
	if seconds, err := strconv.Atoi(value); err == nil {
		return response.StatusCode, time.Duration(min(30, max(1, seconds))) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return response.StatusCode, min(30*time.Second, max(time.Second, at.Sub(now)))
	}
	return response.StatusCode, time.Second
}

type controllerReadyBroker struct {
	recordingEnroller
	clock       *heldClock
	availableAt time.Time
	step        string
}

const controllerReadyEnrollment = "d030d36a-7043-4193-8cbe-12a5480fb50a"

func (*controllerReadyBroker) EnrollTmux(context.Context, string, int64, string) (string, error) {
	return controllerReadyEnrollment, nil
}

func (b *controllerReadyBroker) GitHubRoleStep(context.Context, string) (string, bool, error) {
	if b.clock.Now().Before(b.availableAt) {
		return "", false, &cipher.APIError{Status: http.StatusServiceUnavailable, Code: "DATABASE", Message: "the broker's role route is temporarily unavailable"}
	}
	return b.step, b.step != "", nil
}

func (b *controllerReadyBroker) SetGitHubRoleStep(_ context.Context, enrollment, step, previous, role string, active bool) error {
	if enrollment != controllerReadyEnrollment || step == "" || previous != b.step || role != "controller" || !active {
		return errors.New("unexpected controller role update")
	}
	b.step = step
	return nil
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
	told := RepositoriesSentence(nil)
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

func sendKeeperTick(t *testing.T, ticks chan<- time.Time) {
	t.Helper()
	select {
	case ticks <- time.Now():
	case <-testwait.Context(t).Done():
		t.Fatal("the controller keeper's loop took no tick before the wait for it ended")
	}
}

func awaitSweeps(t *testing.T, rt *fake.Runtime, sweeps int) {
	t.Helper()
	swept := func() int {
		n := 0
		for _, call := range rt.CallsOf("ReconcileOrphans") {
			if call.Grace == orphanGrace {
				n++
			}
		}
		return n
	}
	before := swept()
	testwait.Eventually(t, fmt.Sprintf("the orphan sweep to run %d more times", sweeps), func() bool {
		return swept() >= before+sweeps
	})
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
		if token == string(h.token) && state == string(supervise.StateExhausted) {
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
		return controllerSpawns(rt, token) == cfg.LaunchFailureLimit+1 && claimHeldIn(c, supervise.StateLaunching, nil) &&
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
		return claimHeldIn(d.claim(token), supervise.StateLaunching, d.stored(token))
	})
	record.mu.Lock()
	listener := record.conns.(*stream.Listener)
	record.mu.Unlock()
	drain := func() {
		t.Helper()
		testwait.Receive(t, "the controller's machine to decide every event posted to it", listener.Drain(token))
	}
	for range 5 {
		awaitSweeps(t, rt, 1)
		sendKeeperTick(t, ticks)
	}
	drain()
	sendKeeperTick(t, ticks)
	sendKeeperTick(t, ticks)
	drain()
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
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Fatalf("the controller's claim is %s once the operator's daemon booted, want queued", c.State)
	}
	released := false
	for _, call := range rt.CallsOf("Release") {
		released = released || call.Released.Claim == token
	}
	if !released {
		t.Fatalf("the operator's daemon never released the controller's process; runtime calls %+v", rt.Calls())
	}
	awaitSweeps(t, rt, 5)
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
		return claimHeldIn(d.claim(token), supervise.StateShimConnected, d.stored(token))
	})
	if status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: first.BootToken, SessionID: "ses_first", OmpSessionFile: "/sessions/controller.jsonl",
		AgentID: "ses_first", PluginContract: api.DaemonAPIVersion(),
	}, false); status != http.StatusOK {
		t.Fatalf("register the controller's first launch = %d; body %s", status, body)
	}
	rt.Emit(runtime.Observation{Locator: *locatorFromView(d.claim(token).Locator), Kind: runtime.Gone, Detail: "pod gone"})
	testwait.Eventually(t, "the controller's relaunch", func() bool {
		c := d.claim(token)
		return c.Generation == first.Generation+1 && claimHeldIn(c, supervise.StateLaunching, nil) && c.Locator != nil
	})
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Fatalf("the controller's claim is %s once the operator's daemon booted, want queued", c.State)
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
	if c := d.claim(token); claimHeldIn(c, supervise.StateQueued, nil) {
		t.Errorf("the controller's claim is %s after the refused switch back, want it re-adopted", c.State)
	}
	d.stop()

	rebindHeldPorts(t, &cfg)
	cfg.ControllerLaunch = config.ControllerLaunchOperator
	d = startDaemon(t, cfg, o)
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Errorf("the controller's claim is %s once the operator's daemon stopped it, want queued", c.State)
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
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) || c.Session != "" {
		t.Fatalf("the never-registered controller's claim is %s with session %q, want queued with none", c.State, c.Session)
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
	if c := d.claim(token); !claimHeldIn(c, supervise.StateQueued, nil) {
		t.Fatalf("the controller launch a crash cut short is %s once the operator's daemon booted, want queued", c.State)
	}
	awaitSweeps(t, rt, 5)
	if spawns := controllerSpawns(rt, token); spawns != 0 {
		t.Fatalf("the operator's daemon spawned the controller %d times, want none", spawns)
	}
}
