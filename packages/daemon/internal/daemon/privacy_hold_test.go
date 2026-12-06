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
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// privacyDaemonBoard changes only its privacy answer. Other boot reads use the existing board
// helper; an operator's unrecorded issue resolves to the same test repository as existing tests.
type privacyDaemonBoard struct {
	answer atomic.Pointer[privacyCapturedAnswer]
	reads  atomic.Int64
	public privacyCapturedAnswer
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
func privacyStarts(rt *fake.Runtime) int  { return len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")) }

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
				built.mu.Lock()
				address := built.address
				built.mu.Unlock()
				sh := dialShim(t, address, launch.BootToken)
				testwait.Eventually(t, "the released role's worker connection", func() bool { return d.claim(token).State == "shim_connected" })
				session := "ses_privacy_brief"
				status, body := d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/privacy.jsonl", AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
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
				prompt := testwait.Receive(t, "the task kept behind the failed state read", prompts)
				if !strings.Contains(prompt.Message, "privacy-task-sentinel") {
					t.Fatalf("held brief was lost: %q", prompt.Message)
				}
			}
		})
	}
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
