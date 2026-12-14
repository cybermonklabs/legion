package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type privacyReadHold struct{ entered, release, cancelled chan struct{} }

// privacyDaemonBoard changes only its privacy answer. Other boot reads use the existing board
// helper; an operator's unrecorded issue resolves to the same test repository as existing tests.
type privacyDaemonBoard struct {
	answer atomic.Pointer[privacyCapturedAnswer]
	reads  atomic.Int64
	public privacyCapturedAnswer
	hold   atomic.Pointer[privacyReadHold]
}

func newPrivacyDaemonBoard(t *testing.T, initial string) (config.Config, *privacyDaemonBoard) {
	t.Helper()
	b := &privacyDaemonBoard{public: privacyFixture(t, "public")}
	first := privacyFixture(t, initial)
	b.answer.Store(&first)
	cfg := kubernetesConfig(t, "https://"+testport.Refused(t))
	cfg.Project = b.public.project(t)
	cfg.DispatchURL = dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+cfg.Project+"/privacy" {
			b.reads.Add(1)
			if hold := b.hold.Swap(nil); hold != nil {
				close(hold.entered)
				select {
				case <-hold.release:
				case <-r.Context().Done():
					close(hold.cancelled)
					return
				}
			}
			b.answer.Load().serve(w)
			return
		}
		if servedBootCall(t, w, r, cfg.Project) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v2/issues/") {
			key := strings.TrimPrefix(r.URL.Path, "/api/v2/issues/")
			_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "title": "privacy test work", "status": "in_progress", "project": cfg.Project, "labels": []string{}, "last_seq": 1, "resolved_repo": "acme/widgets"})
			return
		}
		t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
	})
	cfg.DispatchTokenFile = writeSecret(t, "dispatch-token", workflowDispatchToken)
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.NatsURLs = []string{workflowNATS(t)}
	cfg.EnvoyURL = "http://" + testport.Refused(t)
	return cfg, b
}
func (b *privacyDaemonBoard) readPublic() { b.answer.Store(&b.public) }

func (b *privacyDaemonBoard) holdNextRead() *privacyReadHold {
	hold := &privacyReadHold{entered: make(chan struct{}), release: make(chan struct{}), cancelled: make(chan struct{})}
	b.hold.Store(hold)
	return hold
}

func privacyStarts(rt *fake.Runtime) int { return len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) }

// heldPrivacyWork is a stopped daemon run whose state reads failed, leaving one held launch and
// its task in the database, for a row that boots the daemon again on that database.
type heldPrivacyWork struct {
	cfg     config.Config
	board   *privacyDaemonBoard
	clock   *clocktest.Fake
	build   *built
	token   claim.Token
	task    string
	pending string
}

func newHeldPrivacyWork(t *testing.T, task string) *heldPrivacyWork {
	t.Helper()
	cfg, board := newPrivacyDaemonBoard(t, "unavailable")
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	w := &heldPrivacyWork{cfg: cfg, board: board, clock: clocktest.New(start), build: &built{}, task: task}
	rt := fake.NewRuntime()
	rt.InPod = true
	d := w.boot(t, rt)
	issue := cfg.Project + "-1"
	w.token = d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "held across restart", Task: task})
	w.pending = w.storedTask(t).ID
	if privacyStarts(rt) != 0 {
		t.Fatal("the first daemon started the held launch")
	}
	d.stop()
	rebindHeldPorts(t, &w.cfg)
	// The next boot gets a clock of its own, so a wait for its armed poll counts none of the
	// stopped run's timers.
	w.clock = clocktest.New(start)
	return w
}

func (w *heldPrivacyWork) boot(t *testing.T, rt *fake.Runtime) *daemon {
	t.Helper()
	o := fakeRuntime(rt, w.build)
	o.workflowTokens, o.privacyClock = &workflowTokenRecorder{}, w.clock
	return startDaemon(t, w.cfg, o)
}

func (w *heldPrivacyWork) storedTask(t *testing.T) supervise.Delivery {
	t.Helper()
	w.build.mu.Lock()
	st := w.build.store
	w.build.mu.Unlock()
	c, found, err := st.ReadClaim(t.Context(), w.token)
	if err != nil || !found || c.Pending == nil || !strings.Contains(c.Pending.Task, w.task) || !c.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("held claim/delivery = %+v, found %v, error %v", c, found, err)
	}
	return *c.Pending
}

func privacyHeldTaskArrives(t *testing.T, d *daemon, rt *fake.Runtime, b *built, token claim.Token, session, task string) {
	t.Helper()
	launch := lastLaunch(t, rt, token)
	b.mu.Lock()
	address := b.address
	b.mu.Unlock()
	sh := dialShim(t, address, launch.BootToken)
	testwait.Eventually(t, "the released role's worker connection", func() bool { return d.claim(token).State == "shim_connected" })
	status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl", AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
	if status != http.StatusOK {
		t.Fatalf("register = %d %s", status, body)
	}
	var registration claim.RegisterResponse
	if err := json.Unmarshal(body, &registration); err != nil {
		t.Fatal(err)
	}
	prompts := make(chan shimwire.Prompt, 1)
	sh.serve(func() {
		prompt := sh.prompt()
		sh.send(shimwire.Response{ID: prompt.ID, Command: shimwire.TypePrompt, Success: true})
		prompts <- prompt
	})
	status, body = d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{ClaimToken: token, SessionID: session, Secret: registration.Secret, Generation: launch.Generation}, false)
	if status != http.StatusNoContent {
		t.Fatalf("ready = %d %s", status, body)
	}
	if prompt := testwait.Receive(t, "the task the hold kept", prompts); !strings.Contains(prompt.Message, task) {
		t.Fatalf("the released claim received %q, want its held task", prompt.Message)
	}
}

func TestTheDaemonHoldsWhenItCannotReadTheState(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"failedRead", "staleRead", "brief", "controller", "tmux", "publicProject"} {
		t.Run(name, func(t *testing.T) {
			initial := "unavailable"
			if name == "staleRead" {
				initial = "public"
			}
			cfg, board := newPrivacyDaemonBoard(t, initial)
			rt := fake.NewRuntime()
			rt.InPod = name != "tmux"
			if name == "tmux" {
				cfg.Runtime = config.Runtime{Name: "tmux"}
			}
			built := &built{}
			o := fakeRuntime(rt, built)
			o.workflowTokens = &workflowTokenRecorder{}
			clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
			o.privacyClock = clock
			ticks := make(chan time.Time, 1)
			if name == "controller" {
				cfg.ControllerLaunch = config.ControllerLaunchDaemon
				o.controllerTicks = ticks
			}
			d := startDaemon(t, cfg, o)
			if name == "staleRead" {
				unavailable := privacyFixture(t, "unavailable")
				board.answer.Store(&unavailable)
				clock.AwaitArmed(t, "privacy poll before aging the last successful read", 1)
				clock.Advance(16 * time.Second)
			}
			var token claim.Token
			if name == "controller" {
				ticks <- clock.Now()
				testwait.Eventually(t, "the controller's held launch", func() bool {
					for _, c := range d.claims() {
						if c.Role == claim.RoleController && c.State == "launching" {
							token = c.Token
							return true
						}
					}
					return false
				})
			} else {
				issue := cfg.Project + "-1"
				token = d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "privacy-role-prompt-sentinel", Task: "privacy-task-sentinel"})
			}
			if starts := privacyStarts(rt); starts != 0 {
				t.Fatalf("failed privacy read reached %d runtime starts", starts)
			}
			if name == "staleRead" && board.reads.Load() < 2 {
				t.Fatalf("a 16-second-old successful read was reused: %d reads", board.reads.Load())
			}
			if name == "tmux" {
				files, err := filepath.Glob(filepath.Join(cfg.StateDir, "secrets", "*-system-prompt.md"))
				if err != nil {
					t.Fatal(err)
				}
				if len(files) != 0 {
					t.Fatalf("held tmux launch wrote system prompts: %v", files)
				}
				return
			}
			board.readPublic()
			clock.AwaitArmed(t, "privacy read that releases held work", 1)
			clock.Advance(privacy.PollInterval)
			testwait.Eventually(t, "the held launch after the public read", func() bool { return privacyStarts(rt) > 0 })
			launch := lastLaunch(t, rt, token)
			if launch.Project != strings.ToLower(cfg.Project) {
				// Runtime project ids are the daemon's settled claim token spelling, never another project.
				project, _ := claim.ProjectToken(cfg.Project)
				if launch.Project != project {
					t.Fatalf("released launch project = %q, want %q", launch.Project, project)
				}
			}
			if name == "brief" {
				privacyHeldTaskArrives(t, d, rt, built, token, "ses_privacy_brief", "privacy-task-sentinel")
			}
		})
	}
	t.Run("beforeTheFirstRead", func(t *testing.T) {
		w := newHeldPrivacyWork(t, "first-read-task-sentinel")
		st, err := store.Open(t.Context(), w.cfg.PostgresDSN)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		hold := w.board.holdNextRead()
		rt := fake.NewRuntime()
		rt.InPod = true
		var prematureStarts atomic.Int64
		checkStart := func(context.Context) error {
			select {
			case <-hold.release:
			default:
				prematureStarts.Add(1)
			}
			return nil
		}
		rt.OnSpawn, rt.OnResume = checkStart, checkStart
		type observation struct {
			starts int
			claim  supervise.Claim
			found  bool
			err    error
		}
		observed := make(chan observation, 1)
		go func() {
			defer close(hold.release)
			select {
			case <-hold.entered:
			case <-t.Context().Done():
				return
			}
			c, found, err := st.ReadClaim(t.Context(), w.token)
			observed <- observation{privacyStarts(rt), c, found, err}
			w.board.readPublic()
		}()
		d := w.boot(t, rt)
		// The observation precedes the answer, so serving before the first answer cannot pass by
		// inspecting a launch that started only after the answer.
		var got observation
		select {
		case got = <-observed:
		default:
			t.Fatal("the restarted daemon served before its first state read answered")
		}
		select {
		case <-hold.cancelled:
			t.Fatal("the pending first state request ended before the test released its public answer")
		default:
		}
		if got.err != nil || !got.found {
			t.Fatalf("read the held claim while the first answer was pending: found %v, error %v", got.found, got.err)
		}
		pending := got.claim.Pending
		if got.starts != 0 || prematureStarts.Load() != 0 || got.claim.Locator != nil {
			t.Fatalf("work started before the first answer: snapshot starts %d, guarded starts %d, locator %+v", got.starts, prematureStarts.Load(), got.claim.Locator)
		}
		if pending == nil || pending.ID != w.pending || !strings.Contains(pending.Task, w.task) || !pending.DeliveredAt.IsZero() || !pending.ConfirmedAt.IsZero() {
			t.Fatalf("task changed or was delivered before the first answer: %+v", pending)
		}
		testwait.Eventually(t, "the held launch once the first read answers public", func() bool { return privacyStarts(rt) > 0 })
		privacyHeldTaskArrives(t, d, rt, w.build, w.token, "ses_privacy_first_read", w.task)
	})
	t.Run("restartKeepsHeldWork", func(t *testing.T) {
		w := newHeldPrivacyWork(t, "durable-privacy-task-sentinel")
		rt := fake.NewRuntime()
		rt.InPod = true
		d := w.boot(t, rt)
		if privacyStarts(rt) != 0 || w.storedTask(t).ID != w.pending {
			t.Fatal("the restarted daemon started the held launch or replaced its durable task")
		}
		w.board.readPublic()
		w.clock.AwaitArmed(t, "the restarted daemon's privacy poll", 1)
		w.clock.Advance(privacy.PollInterval)
		testwait.Eventually(t, "the held launch after restart and a public read", func() bool { return privacyStarts(rt) > 0 })
		privacyHeldTaskArrives(t, d, rt, w.build, w.token, "ses_privacy_restart", w.task)
	})
	t.Run("bootProbe", func(t *testing.T) {
		cfg, board := newPrivacyDaemonBoard(t, "unavailable")
		rt := fake.NewRuntime()
		rt.InPod = true
		o := fakeRuntime(rt, &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		clock := clocktest.New(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
		o.privacyClock = clock
		var probes atomic.Int64
		refused := errors.New("the deferred public image refuses its contract")
		o.probe = func(context.Context, runtime.Runtime) (bootprobe.ImageReport, error) {
			probes.Add(1)
			return bootprobe.ImageReport{}, refused
		}
		o.earlyProbe = func(context.Context) (bootprobe.ImageReport, error) {
			t.Error("an unread state created a synchronous probe")
			return bootprobe.ImageReport{}, refused
		}
		d := startDaemon(t, cfg, o)
		if probes.Load() != 0 {
			t.Fatal("an unread boot created a probe pod")
		}
		issue := cfg.Project + "-1"
		d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, Prompt: "held"})
		if privacyStarts(rt) != 0 {
			t.Fatal("an unread boot started a role")
		}
		// This row expects a fatal probe error, not the clean cancellation d.stop asserts.
		d.stopped.Store(true)
		defer d.cancel()
		defer d.transport.CloseIdleConnections()
		board.readPublic()
		clock.AwaitArmed(t, "the first readable state after an unread boot", 1)
		clock.Advance(privacy.PollInterval)
		if err := testwait.Receive(t, "the deferred public probe's refusal to end the daemon", d.done); !errors.Is(err, refused) {
			t.Fatalf("daemon exit = %v, want %v", err, refused)
		}
		if probes.Load() != 1 || privacyStarts(rt) != 0 {
			t.Fatalf("probes %d, starts %d", probes.Load(), privacyStarts(rt))
		}
	})
}
