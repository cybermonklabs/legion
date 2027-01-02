package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type architectFailureScenario struct {
	t          *testing.T
	board      *scratchDispatch
	store      *store.Store
	cfg        config.Config
	pool       *store.Pool
	client     *dispatch.HTTPClient
	project    string
	root       string
	controller claim.Token
	listener   *noticeListener
	logs       *syncBuffer
	clock      *waveClock
	runtime    *architectFailureRuntime
	built      *built
	daemon     *daemon
	supervisor *supervisor
	apply      func(context.Context, string, string, intake.Fact) (intake.Result, error)
}

func newArchitectFailureScenario(t *testing.T) *architectFailureScenario {
	t.Helper()
	github := blockersGitHub(t)
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: github, env: createsStaged})
	cfg := workflowConfigOn(t, workflowNATS(t), func(*testing.T, string) string { return board.base })
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.LaunchFailureLimit = 3
	cfg.ControllerWakeInterval = time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects",
		map[string]string{"key": cfg.Project, "name": "Architect recovery"}, nil)
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+cfg.Project,
		map[string]string{"default_repository": liveRepo}, nil)
	root := createBlockersIssue(t, board.base, cfg.Project, "Recover the root architect", "", nil)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	listener := newNoticeListener()
	listener.refuseUnheldRoles()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	cfg.EnvoyURL = server.URL
	st, err := testpg.OpenStore(t.Context(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	migrateTestStore(t, t.Context(), cfg.PostgresDSN, st)
	rt := &architectFailureRuntime{Runtime: fake.NewRuntime(), clock: newWaveClock(), failures: make(map[claim.Token]string)}
	rt.InPod = true
	return &architectFailureScenario{t: t, board: board, cfg: cfg, pool: st.Pool(), store: st, client: typedPlanDispatchClient(t, cfg),
		project: project, root: root, controller: claim.ControllerToken(project), listener: listener, logs: &syncBuffer{},
		clock: rt.clock, runtime: rt, built: &built{}}
}

func (r *architectFailureScenario) boot(tune func(*overrides)) {
	r.t.Helper()
	o := fakeRuntime(r.runtime, r.built)
	o.clock, o.outboxNow, o.noWakeJitter = r.clock, r.clock.Now, true
	o.workflowTokens = &workflowTokenRecorder{}
	o.controllerFirstWake = time.Hour
	o.outboxSweep = 20 * time.Millisecond
	o.supervising = func(s *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		r.supervisor, r.apply = s, apply
	}
	if tune != nil {
		tune(&o)
	}
	r.daemon = startDaemonLogging(r.t, r.cfg, o, jsonLogger(r.logs))
}

func (r *architectFailureScenario) restart(tune func(*overrides)) {
	r.t.Helper()
	r.daemon.stop()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot(tune)
}

func (r *architectFailureScenario) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *architectFailureScenario) holdController(session string) {
	r.t.Helper()
	registerProjectControllerAs(r.t, r.cfg.PostgresDSN, r.project, session)
	r.listener.holds(string(r.controller), session)
}

func (r *architectFailureScenario) connect(launch runtime.SpawnSpec, session string, contract int) (*shim, claim.RegisterResponse) {
	r.t.Helper()
	sh := dialShimUntilAcked(r.t, r.built.address, launch.BootToken)
	testwait.Eventually(r.t, "the launcher to connect for "+string(launch.Claim), func() bool {
		return claimHeldIn(r.daemon.claim(launch.Claim), supervise.StateShimConnected, r.daemon.stored(launch.Claim))
	})
	status, body := r.daemon.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: contract,
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("register %s on %s = %d %s", launch.Claim, session, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		r.t.Fatalf("read registration of %s: %v", launch.Claim, err)
	}
	status, body = r.daemon.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: launch.Claim, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false)
	if status != http.StatusNoContent {
		r.t.Fatalf("ready %s on %s = %d %s", launch.Claim, session, status, body)
	}
	r.listener.holds(string(launch.Claim), session)
	return sh, registered
}

func (r *architectFailureScenario) stored(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.store.ReadClaim(r.t.Context(), token)
	if err != nil || !found {
		r.t.Fatalf("read durable claim %s: %v", token, err)
	}
	return c
}

func (r *architectFailureScenario) exit(token claim.Token) {
	r.t.Helper()
	c := r.stored(token)
	if c.Locator == nil {
		r.t.Fatalf("claim %s has no running process to exit: %+v", token, c)
	}
	r.listener.mu.Lock()
	delete(r.listener.holders, string(token))
	r.listener.mu.Unlock()
	r.runtime.Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: r.clock.Now()})
}

func (r *architectFailureScenario) retry(token claim.Token) {
	r.t.Helper()
	machine, ok := r.supervisor.Machine(token)
	if !ok {
		r.t.Fatalf("retry %s: the daemon has no supervisor for the claim", token)
	}
	starts := len(r.runtime.launches(token))
	waitArchitectScenario(r.t, "next launch of "+string(token), func() bool {
		if len(r.runtime.launches(token)) > starts {
			return true
		}
		if machine.LaunchParkedAt(machine.Published().Generation) {
			r.clock.fireNext()
		}
		return len(r.runtime.launches(token)) > starts
	})
}

func (r *architectFailureScenario) controllerNotices() []listenerPublish {
	return r.listener.acceptedOn(notify.RoleTopicPrefix + string(r.controller))
}

func (r *architectFailureScenario) allNotices() (accepted, refused []listenerPublish) {
	r.listener.mu.Lock()
	defer r.listener.mu.Unlock()
	return slices.Clone(r.listener.accepted), slices.Clone(r.listener.refused)
}

func waitArchitectScenario(t *testing.T, what string, check func() bool) {
	t.Helper()
	if !testwait.Holds(5*time.Second, 10*time.Millisecond, check) {
		t.Fatalf("timed out waiting for %s", what)
	}
}

type architectFailureRuntime struct {
	*fake.Runtime
	clock    *waveClock
	mu       sync.Mutex
	failures map[claim.Token]string
	attempts []architectFailureAttempt
}

type architectFailureAttempt struct {
	Spec    runtime.SpawnSpec
	At      time.Time
	Failure string
}

func (r *architectFailureRuntime) fail(token claim.Token, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if reason == "" {
		delete(r.failures, token)
		return
	}
	r.failures[token] = reason
}

func (r *architectFailureRuntime) recordAttempt(spec runtime.SpawnSpec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	failure := r.failures[spec.Claim]
	r.attempts = append(r.attempts, architectFailureAttempt{Spec: spec, At: r.clock.Now(), Failure: failure})
	if failure != "" {
		return errors.New(failure)
	}
	return nil
}

func (r *architectFailureRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.recordAttempt(spec); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *architectFailureRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := r.recordAttempt(spec); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Resume(ctx, previous, spec)
}

func (r *architectFailureRuntime) launches(token claim.Token) []architectFailureAttempt {
	r.mu.Lock()
	defer r.mu.Unlock()
	var launches []architectFailureAttempt
	for _, attempt := range r.attempts {
		if attempt.Spec.Claim == token {
			launches = append(launches, attempt)
		}
	}
	return launches
}

func (r *architectFailureScenario) launch(token claim.Token, number int) runtime.SpawnSpec {
	r.t.Helper()
	waitArchitectScenario(r.t, fmt.Sprintf("architect %s launch %d", token, number), func() bool {
		return len(r.runtime.launches(token)) >= number
	})
	return r.runtime.launches(token)[number-1].Spec
}

func (r *architectFailureScenario) start(role claim.Role, issue, prompt string) (int, []byte) {
	r.t.Helper()
	return r.daemon.request(http.MethodPost, "/legion/v1/operator/claims", api.SpawnRequest{
		Tree: r.root, Issue: issue, Role: role, OldPrompt: prompt,
	}, true)
}
