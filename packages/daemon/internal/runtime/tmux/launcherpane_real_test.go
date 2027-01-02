package tmux

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTmuxLauncherHelloRequiresItsRecordedUnixPeer(t *testing.T) {
	t.Parallel()
	token := claim.Token("legion-legion-26-implementer")
	const generation = 3
	log := slog.New(slog.DiscardHandler)
	resolve := func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if bootToken == "earlier" {
			return token, generation - 1, true, true, nil
		}
		return token, generation, false, bootToken == "current", nil
	}
	resolveStop := func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		return token, generation - 1, false, bootToken == "retired", nil
	}
	for _, tc := range []struct {
		name, bootToken string
		pid             int
		tickOffset      uint64
		generation      uint64
		admitted        bool
	}{
		{"exact", "current", os.Getpid(), 0, generation, true},
		{"different_pid", "current", os.Getppid(), 0, generation, false},
		{"different_start_ticks", "current", os.Getpid(), 1, generation, false},
		{"earlier_generation", "earlier", os.Getpid(), 0, generation - 1, false},
		{"exact_retired", "retired", os.Getpid(), 0, generation - 1, true},
		{"different_retired_pid", "retired", os.Getppid(), 0, generation - 1, false},
		{"retired_token_for_another_generation", "retired", os.Getpid(), 0, generation - 1, false},
		{"detached_child", "current", os.Getpid(), 0, generation, true},
		{"sudo_parent", "current", os.Getppid(), 0, generation, false},
		{"hello_before_record", "current", os.Getpid(), 0, generation, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "lgt-peer-")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			rt := &Runtime{stateDir: dir, readProc: os.ReadFile, paneLaunchers: launcherconn.New(nil, nil, log), log: log,
				stopGrace: time.Second, commandTimeout: time.Second}
			ticks, alive, err := rt.startTicks(tc.pid)
			if err != nil || !alive {
				t.Fatalf("read process %d: alive=%t, %v", tc.pid, alive, err)
			}
			peer := incarnation{pid: tc.pid, ticks: ticks + tc.tickOffset}.String()
			loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: peer,
				Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: tc.generation, LauncherIncarnation: peer}}
			switch tc.name {
			case "detached_child":
				loc.Incarnation = "1000000000:1"
			case "sudo_parent":
				ticks, _, err := rt.startTicks(os.Getpid())
				if err != nil {
					t.Fatal(err)
				}
				loc.Incarnation = incarnation{pid: os.Getpid(), ticks: ticks}.String()
			}
			retired := tc.bootToken == "retired"
			saved := loc
			if retired {
				rt.executionScopes = &paneScopeLedger{scope: runtime.ExecutionScope{Claim: token, Generation: tc.generation,
					Locator: &loc, StopRequestedAt: time.Now()}}
				next := *loc.Tmux
				next.Generation = generation
				saved.Tmux = &next
			}
			if tc.name != "hello_before_record" {
				if err := rt.recordLauncher(saved); err != nil {
					t.Fatal(err)
				}
			}
			socket := filepath.Join(dir, "stream.sock")
			listener, err := stream.Listen(t.Context(), "unix://"+socket, resolve, stream.Options{RPCTimeout: time.Second, Log: log})
			if err != nil {
				t.Fatal(err)
			}
			listener.SetLocalLauncherResolver(rt.LauncherResolver(resolve, resolveStop))
			hello := shimwire.LauncherHello{Token: tc.bootToken, PodUID: loc.LauncherID(), LauncherID: "test", Sandbox: "test", Role: "implementer"}
			if tc.name == "retired_token_for_another_generation" {
				hello.PodUID = saved.LauncherID()
			}
			dial := func() (*shimwire.Writer, *shimwire.Reader) {
				conn, err := net.DialTimeout("unix", socket, time.Second)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = conn.Close() })
				if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
					t.Fatal(err)
				}
				writer := shimwire.NewWriter(conn)
				if err := writer.WriteFrame(hello); err != nil {
					t.Fatal(err)
				}
				return writer, shimwire.NewReader(bufio.NewReader(conn))
			}
			writer, reader := dial()
			line, err := reader.ReadLine()
			if !tc.admitted {
				if err == nil {
					t.Fatalf("launcher with %s was admitted: %s", tc.name, line)
				}
				if !errors.Is(err, io.EOF) {
					t.Fatalf("refused Hello closed with %v, want EOF", err)
				}
				if tc.name != "hello_before_record" {
					return
				}
				if err := rt.recordLauncher(loc); err != nil {
					t.Fatal(err)
				}
				writer, reader = dial()
				line, err = reader.ReadLine()
			}
			if err != nil {
				t.Fatal(err)
			}
			frame, err := shimwire.Decode(line)
			if ack, ok := frame.(shimwire.LauncherHelloAck); err != nil || !ok || ack.AgentRuns == retired {
				t.Fatalf("exact launcher received %s: %v", line, err)
			}
			if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: tc.generation - 1, ScopeEnded: true}}); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.paneLaunchers.Await(t.Context(), token, loc.LauncherID()); err != nil {
				t.Fatal(err)
			}
			if rt.launcherScopeEnded(loc, tc.generation) {
				t.Fatal("an earlier generation's LastExit proved the current scope ended")
			}
			stop := make(chan error, 1)
			go func() { stop <- rt.requestLauncherScopeEnd(t.Context(), loc, tc.generation) }()
			line, err = reader.ReadLine()
			if err != nil {
				t.Fatal(err)
			}
			frame, err = shimwire.Decode(line)
			command, ok := frame.(shimwire.LauncherStop)
			if err != nil || !ok || !command.ProveScope || command.Generation != tc.generation {
				t.Fatalf("bound launcher received %s, want an exact Stop: %v", line, err)
			}
			if err := writer.WriteFrame(shimwire.LauncherStopResult{ID: command.ID, OK: true, ScopeEnded: true}); err != nil {
				t.Fatal(err)
			}
			if err := <-stop; err != nil {
				t.Fatal(err)
			}
			if err := writer.WriteFrame(shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: tc.generation, ScopeEnded: true}}); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the exact launcher's scope receipt", func() bool {
				return rt.launcherScopeEnded(loc, tc.generation)
			})
		})
	}
}

func TestTmuxLauncherScopeEvidenceRequiresTheBoundSession(t *testing.T) {
	t.Parallel()
	log := slog.New(slog.DiscardHandler)
	token := claim.Token("legion-legion-26-implementer")
	rt := &Runtime{readProc: os.ReadFile, paneLaunchers: launcherconn.New(nil, nil, log), log: log, stopGrace: time.Second, commandTimeout: time.Second}
	rt.run = func(context.Context, []string) (result, error) {
		return result{stdout: fmt.Sprintf("%%1 %d\n", os.Getpid())}, nil
	}
	ticks, alive, err := rt.startTicks(os.Getpid())
	if err != nil || !alive {
		t.Fatalf("read test process: alive=%t, %v", alive, err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: incarnation{pid: os.Getpid(), ticks: ticks}.String(),
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: 3}}
	for _, stop := range []bool{false, true} {
		name := "last_exit"
		if stop {
			name = "stop_result"
		}
		t.Run(name, func(t *testing.T) {
			server, client := net.Pipe()
			defer client.Close()
			defer server.Close()
			session := rt.paneLaunchers.Accept(token, "LEGION-26", time.Time{}, shimwire.LauncherHello{LauncherID: "unbound", PodUID: loc.LauncherID()})
			go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
			state := shimwire.LauncherState{}
			if !stop {
				state.LastExit = &shimwire.LauncherExit{Generation: 3, ScopeEnded: true}
			}
			writer := shimwire.NewWriter(client)
			if err := writer.WriteFrame(state); err != nil {
				t.Fatal(err)
			}
			if _, err := rt.paneLaunchers.Await(t.Context(), token, loc.LauncherID()); err != nil {
				t.Fatal(err)
			}
			if !stop {
				if rt.launcherScopeEnded(loc, 3) {
					t.Fatal("LastExit from an unbound session proved a scope ended")
				}
				return
			}
			go func() {
				line, err := shimwire.NewReader(bufio.NewReader(client)).ReadLine()
				if err != nil {
					return
				}
				frame, err := shimwire.Decode(line)
				if stop, ok := frame.(shimwire.LauncherStop); err == nil && ok {
					_ = writer.WriteFrame(shimwire.LauncherStopResult{ID: stop.ID, OK: true, ScopeEnded: true})
				}
			}()
			if err := rt.requestLauncherScopeEnd(t.Context(), loc, 3); err == nil {
				t.Fatal("StopResult from an unbound session proved a scope ended")
			}
		})
	}
}

const agentProgramArgument = "--legion-test-agent-program"

func startedAsTheAgentProgram() bool {
	return len(os.Args) > 1 && os.Args[1] == agentProgramArgument
}

// paneRuns keeps what a pane's launcher tells the daemon.
type paneRuns struct {
	mu      sync.Mutex
	ordered map[claim.Token]string
	told    map[claim.Token]shimwire.LauncherChild
}

func (p *paneRuns) Ordered(_ context.Context, token claim.Token, podUID string, _ uint64, _ string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ordered[token] = podUID
	return nil
}

func (p *paneRuns) TurnEnded(context.Context, claim.Token, string, shimwire.LauncherTurnEnded) error {
	return nil
}

func (p *paneRuns) CallLimits() shimwire.LauncherCallLimits                { return shimwire.LauncherCallLimits{} }
func (p *paneRuns) ReportsLate(claim.Token, []shimwire.LauncherLateReport) {}

func (p *paneRuns) AgentStateTold(token claim.Token, _ string, _ uint64, child shimwire.LauncherChild) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.told[token] = child
}

func (p *paneRuns) orderedUnder(token claim.Token) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ordered[token]
}

// forget drops what the launchers told, so that a test reads what the next run tells.
func (p *paneRuns) forget() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.told)
}

func (p *paneRuns) conversation(token claim.Token) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	child := p.told[token]
	if child.Agent == nil {
		return "", false
	}
	return child.Agent.Conversation, child.Agent.Conversation != ""
}

type launcherPaneRig struct {
	*rig
	runs   *paneRuns
	launch ClaudeLaunch
	socket string
	hangUp context.CancelFunc
	adjust []func(*Options)

	dispatchURL, dispatchTokenFile string
}

// newLauncherPaneRig is a tmux runtime that serves the launchers of its panes on a socket of its
// own. The agent program is the scripted one, started by a script that first leaves a background job
// in a session of its own, which writes a line every 50 ms. adjust changes each runtime of the rig
// after the rig's own options.
func newLauncherPaneRig(t *testing.T, adjust ...func(*Options)) *launcherPaneRig {
	t.Helper()
	l := &launcherPaneRig{runs: &paneRuns{ordered: map[claim.Token]string{}, told: map[claim.Token]shimwire.LauncherChild{}}, adjust: adjust}
	l.rig = newRig(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	setsid, err := exec.LookPath("setsid")
	if err != nil {
		t.Fatal(err)
	}
	adapter := filepath.Join(l.dir, "adapter")
	script := "#!/bin/sh\n" + shellprefix.Word(setsid) + " /bin/sh -c " + shellprefix.Word(
		`trap '' HUP TERM; while :; do echo "$$" >>"$1"; sleep 0.05; done`) + ` sh "$LEGION_WORKSPACE/writes-$LEGION_ROLE" </dev/null >/dev/null 2>&1 &` + "\n" +
		"exec " + shellprefix.Word(self) + " " + agentProgramArgument + "\n"
	if err := execfile.Write(adapter, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l.launch = ClaudeLaunch{Binary: "/bin/true", PluginDir: l.dir, Bun: "/bin/true", Adapter: []string{adapter}, SkillInstaller: "/bin/true"}
	l.socket = filepath.Join(l.dir, "launchers.sock")
	l.restart(t)
	t.Cleanup(func() { l.hangUp() })
	return l
}

// restart is a new daemon on the same socket, with a runtime that knows of no pane.
func (l *launcherPaneRig) restart(t *testing.T) {
	t.Helper()
	if l.hangUp != nil {
		l.hangUp()
	}
	ctx, hangUp := context.WithCancel(context.Background())
	l.hangUp = hangUp
	resolve := func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		c, known := l.daemon.resolve(bootToken)
		return c.token, c.generation, false, known, nil
	}
	var listener *stream.Listener
	testwait.Eventually(t, "the daemon's socket", func() bool {
		var err error
		listener, err = stream.Listen(ctx, "unix://"+l.socket, resolve, stream.Options{RPCTimeout: 5 * time.Second})
		return err == nil
	})
	l.rt = l.newRuntime(append([]func(*Options){func(o *Options) {
		o.StreamAddress, o.Conns, o.AgentRuns = "unix://"+l.socket, listener, l.runs
		o.DispatchURL, o.DispatchTokenFile = l.dispatchURL, l.dispatchTokenFile
		o.Launchers = map[runtime.Backend]Launcher{runtime.BackendClaude: NewClaudeLauncher(l.launch)}
		o.ProvisionTask = func(_ context.Context, _ string, _ ghrepo.Repository, _ string, task runtime.TaskWorktree) (string, error) {
			return l.taskDir(task.Name), os.MkdirAll(l.taskDir(task.Name), 0o700)
		}
	}}, l.adjust...)...)
	listener.SetLocalLauncherResolver(l.rt.LauncherResolver(resolve))
}

func (l *launcherPaneRig) taskDir(name string) string { return filepath.Join(l.dir, "task-"+name) }

func (l *launcherPaneRig) agentSpec(issue string) runtime.SpawnSpec {
	return l.agentSpecOf(issue, claim.RoleImplementer)
}

func (l *launcherPaneRig) agentSpecOf(issue string, role claim.Role) runtime.SpawnSpec {
	spec := l.spec(issue, issue, role)
	spec.Backend, spec.AgentProgram, spec.Model = runtime.BackendClaude, shimwire.AgentProgramClaudeCode, agentruntest.Model
	return spec
}

// within runs do while the runtime's clock goes on by a second at each look.
func (l *launcherPaneRig) within(t *testing.T, what string, do func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- do() }()
	return testwait.Until(t, what, func() (error, bool) {
		select {
		case err := <-done:
			return err, true
		default:
			l.clock.Advance(time.Second)
			return nil, false
		}
	})
}

func (l *launcherPaneRig) writes(spec runtime.SpawnSpec) string {
	return filepath.Join(l.workspace(spec.Issue), "writes-"+string(spec.Role))
}

// writer is the pid of the background job, once it has written twice.
func (l *launcherPaneRig) writer(t *testing.T, spec runtime.SpawnSpec) (pid int, lines func() int) {
	t.Helper()
	path := l.writes(spec)
	read := func() []string {
		raw, _ := os.ReadFile(path)
		return strings.Fields(string(raw))
	}
	testwait.Eventually(t, "the background job to write", func() bool { return len(read()) >= 2 })
	if _, err := fmt.Sscan(read()[0], &pid); err != nil || pid <= 1 {
		t.Fatalf("the background job wrote %q, want its pid (%v)", read()[0], err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL) })
	return pid, func() int { return len(read()) }
}

func (l *launcherPaneRig) wantNoWork(t *testing.T, loc runtime.Locator, job int, lines func() int) {
	t.Helper()
	after := lines()
	if ticks, alive, err := l.rt.startTicks(panePid(t, loc)); err != nil || alive {
		t.Errorf("the launcher of the pane still runs after the stop returned (start %d, %v)", ticks, err)
	}
	if err := syscall.Kill(job, 0); err == nil {
		t.Errorf("the agent's background job %d still runs after the stop returned", job)
	}
	time.Sleep(200 * time.Millisecond)
	if now := lines(); now != after {
		t.Errorf("the background job wrote %d lines after the stop returned", now-after)
	}
	if obs := probe(t, l.rt, loc); obs.Kind != runtime.Gone {
		t.Errorf("the stopped agent reads %+v, want it gone", obs)
	}
}

func TestRealTmuxAStopEndsTheAgentOfALauncherAndItsBackgroundWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		lose func(*testing.T, *launcherPaneRig)
	}{
		{"the launcher is connected", func(*testing.T, *launcherPaneRig) {}},
		{"the launcher has no connection", func(_ *testing.T, l *launcherPaneRig) { l.hangUp() }},
		{"another daemon has started", func(t *testing.T, l *launcherPaneRig) { l.restart(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLauncherPaneRig(t)
			ctx := testwait.Context(t)
			spec := l.agentSpec("LEGION-20")
			loc, err := l.rt.Spawn(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			if loc.Tmux == nil || loc.Tmux.Generation != spec.Generation || l.runs.orderedUnder(spec.Claim) != loc.LauncherID() {
				t.Fatalf("the launcher's pane is %+v and its run is ordered under %q, want generation %d and %q", loc.Tmux, l.runs.orderedUnder(spec.Claim), spec.Generation, loc.LauncherID())
			}
			job, lines := l.writer(t, spec)
			if obs := probe(t, l.rt, loc); obs.Kind != runtime.Alive {
				t.Fatalf("the running agent reads %+v, want it alive", obs)
			}
			tc.lose(t, l)
			began := time.Now()
			if err := l.rt.Stop(ctx, loc); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(began); took > 10*time.Second {
				t.Errorf("the stop took %s, want at most 10s", took)
			}
			l.wantNoWork(t, loc, job, lines)
		})
	}
}

func TestRealTmuxTheLauncherOfAPaneRunsInTheWorkspaceOfItsTask(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-29")
	spec.TaskWorktree = &runtime.TaskWorktree{Name: "check"}
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	if in, err := l.rt.matchesProcessDirectory(ctx, panePid(t, loc), l.taskDir("check")); err != nil || !in {
		t.Errorf("the launcher of the pane runs in the workspace of its task: %t, %v", in, err)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Error(err)
	}
}

// The launcher follows no symlink on the way to the agent's files, and a state_dir may lie behind one.
func TestRealTmuxTheLauncherStartsAnAgentWhoseStateDirectoryLiesBehindASymlink(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	link := filepath.Join(l.dir, "state-link")
	if err := os.Symlink(l.rt.stateDir, link); err != nil {
		t.Fatal(err)
	}
	l.rt.stateDir = link
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-29")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	job, lines := l.writer(t, spec)
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, loc, job, lines)
}

// The environment of the pane names the file of the command, and the launcher has that environment.
func TestRealTmuxTheAgentOfAPanesLauncherTakesItsModelKeyFromTheCommand(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	const key = "synthetic-pane-model-credential"
	messages, program := filepath.Join(l.dir, "messages"), filepath.Join(l.dir, "program")
	script := "#!/bin/sh\ntee " + shellprefix.Word(messages) + " | " + shellprefix.Word(l.launch.Adapter[0]) + "\n"
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l.launch.Adapter = []string{program}
	l.restart(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-30")
	spec.Secrets[runtime.ClaudeModelKeyCommandSecret] = "printf '%s\\n' " + key
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	job, lines := l.writer(t, spec)
	path := testwait.Until(t, "the request for a conversation", func() (string, bool) {
		sent, _ := os.ReadFile(messages)
		for _, line := range strings.Split(string(sent), "\n") {
			var message struct {
				Method string
				Params struct {
					Meta struct {
						Claude struct {
							Options struct{ Settings json.RawMessage }
						} `json:"claudeCode"`
					} `json:"_meta"`
				}
			}
			if json.Unmarshal([]byte(line), &message) == nil && message.Method == "session/new" {
				var path string
				_ = json.Unmarshal(message.Params.Meta.Claude.Options.Settings, &path)
				return path, true
			}
		}
		return "", false
	})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the settings %q that the agent was given: %v", path, err)
	}
	var settings struct {
		Helper string `json:"apiKeyHelper"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if printed, err := exec.CommandContext(ctx, "/bin/sh", "-c", settings.Helper).Output(); err != nil || strings.TrimSpace(string(printed)) != key {
		t.Errorf("the helper %q of the agent printed %q (%v), want the output of model_key_command", settings.Helper, printed, err)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, loc, job, lines)
}

// The two agents work in one working copy.
func TestRealTmuxTheLauncherOfAPaneHasTheOneDispatchLoginOfItsAgent(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	seen, program := filepath.Join(l.dir, "environment"), filepath.Join(l.dir, "program")
	script := "#!/bin/sh\nenv >" + shellprefix.Word(seen+".new") + " && mv " + shellprefix.Word(seen+".new") + " " + shellprefix.Word(seen) +
		"\nexec " + shellprefix.Word(l.launch.Adapter[0]) + "\n"
	if err := execfile.Write(program, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l.launch.Adapter = []string{program}
	l.dispatchURL, l.dispatchTokenFile = "http://127.0.0.1:18766", filepath.Join(l.dir, "dispatch-token")
	l.restart(t)
	loc, err := l.rt.Spawn(testwait.Context(t), l.agentSpec("LEGION-31"))
	if err != nil {
		t.Fatal(err)
	}
	launcher := procEnviron(t, panePid(t, loc))
	agent := map[string]string{}
	for _, line := range testwait.Until(t, "the environment of the agent", func() ([]string, bool) {
		raw, err := os.ReadFile(seen)
		return strings.Split(string(raw), "\n"), err == nil
	}) {
		if name, value, ok := strings.Cut(line, "="); ok {
			agent[name] = value
		}
	}
	for name, want := range map[string]string{
		"DISPATCH_URL": l.dispatchURL, "DISPATCH_TOKEN_FILE": l.dispatchTokenFile, "DISPATCH_TOKEN": "", shimwire.DispatchTokenBrokerVariable: "",
	} {
		if launcher[name] != want || agent[name] != want {
			t.Errorf("%s is %q for the launcher and %q for the agent, want %q for both: they must take one login", name, launcher[name], agent[name], want)
		}
	}
	key := agent[shimwire.ProcessKeyFileVariable]
	if info, err := os.Stat(key); err != nil || info.Mode().Perm() != 0o600 || filepath.Dir(key) != agent["CLAUDE_CONFIG_DIR"] {
		t.Errorf("the agent's key is %q (%v, %v), want a file in its own directory %q that only its user reads", key, info, err, agent["CLAUDE_CONFIG_DIR"])
	}
	if err := l.rt.Stop(testwait.Context(t), loc); err != nil {
		t.Fatal(err)
	}
}

func TestRealTmuxAStopEndsNoOtherAgentOfTheIssue(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	stopped := l.agentSpec("LEGION-21")
	other := l.agentSpecOf("LEGION-21", claim.RoleTester)
	var locs [2]runtime.Locator
	for i, spec := range []runtime.SpawnSpec{stopped, other} {
		loc, err := l.rt.Spawn(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		locs[i] = loc
	}
	job, lines := l.writer(t, stopped)
	_, others := l.writer(t, other)
	if err := l.rt.Stop(ctx, locs[0]); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, locs[0], job, lines)
	before := others()
	testwait.Eventually(t, "the other agent's background job to write on", func() bool { return others() > before })
	if obs := probe(t, l.rt, locs[1]); obs.Kind != runtime.Alive {
		t.Errorf("the other agent reads %+v, want it alive", obs)
	}
}

// holdLauncher keeps a launcher from its end until release: it can open no file, so it cannot list what
// runs below it. A SIGSTOP does not hold it, since the kernel sends SIGCONT with the hangup of a pane.
func holdLauncher(t *testing.T, pid int) (release func()) {
	t.Helper()
	limit := func(files string) {
		t.Helper()
		if said, err := exec.Command("prlimit", "--pid", strconv.Itoa(pid), "--nofile="+files+":").CombinedOutput(); err != nil {
			t.Fatalf("let launcher %d open %s files: %v: %s", pid, files, err, said)
		}
	}
	limit("0")
	t.Cleanup(func() {
		if t.Failed() {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	return func() { t.Helper(); limit("1024") }
}

// Plain `tmux` starts the job in a server, not below the agent. That server must be the agent's own: the one
// of its pane outlives the stop, and one that agents share ends with the first of them.
func TestRealTmuxAStopEndsTheJobsThatTheAgentStartedWithTmux(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Fatal(err)
	}
	job := filepath.Join(l.dir, "job")
	for path, script := range map[string]string{
		job: "#!/bin/sh\ntrap '' HUP TERM\nwhile :; do echo \"$$\" >>\"$1\"; sleep 0.05; done\n",
		l.launch.Adapter[0]: "#!/bin/sh\nprintf %s \"$TMUX_TMPDIR\" >\"$LEGION_WORKSPACE/tmux-$LEGION_ROLE\"\n" + shellprefix.Word(tmux) + " -f /dev/null new-session -d " + shellprefix.Word(job) +
			` "$LEGION_WORKSPACE/writes-$LEGION_ROLE"` + "\nexec " + shellprefix.Word(self) + " " + agentProgramArgument + "\n",
	} {
		if err := execfile.Write(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	type agent struct {
		loc   runtime.Locator
		job   int
		lines func() int
	}
	var agents []agent
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		spec := l.agentSpecOf("LEGION-30", role)
		loc, err := l.rt.Spawn(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		pid, lines := l.writer(t, spec)
		agents = append(agents, agent{loc, pid, lines})
		// Without its directory tmux takes the server of the user, and that of a run goes before its end is proved.
		own, err := os.ReadFile(filepath.Join(filepath.Dir(l.writes(spec)), "tmux-"+string(role)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(string(own), shimwire.GenerationDir(spec.Generation))); err != nil {
			t.Errorf("the agent's tmux server is in %s, want the launcher's own directory: %v", own, err)
		}
	}
	for i, stopped := range agents {
		if err := l.rt.Stop(ctx, stopped.loc); err != nil {
			t.Fatal(err)
		}
		l.wantNoWork(t, stopped.loc, stopped.job, stopped.lines)
		for _, other := range agents[i+1:] {
			before := other.lines()
			testwait.Eventually(t, "the other agent's job to write on", func() bool { return other.lines() > before })
		}
	}
}

type paneScopeLedger struct {
	scope      runtime.ExecutionScope
	beforeSave func() error
}

func (l *paneScopeLedger) ReadExecutionScope(_ context.Context, token claim.Token, generation uint64) (runtime.ExecutionScope, bool, error) {
	return l.scope, token == l.scope.Claim && generation == l.scope.Generation, nil
}

func (l *paneScopeLedger) UnresolvedClaimScopes(context.Context, claim.Token) ([]runtime.ExecutionScope, error) {
	return nil, nil
}

func (l *paneScopeLedger) RequestExecutionScopeStop(_ context.Context, scope runtime.ExecutionScope) error {
	if scope.Generation != l.scope.Generation || scope.Locator != l.scope.Locator {
		return errors.New("the Stop was written against a different scope")
	}
	l.scope.StopRequestedAt = time.Now()
	if scope.StopReason != "" {
		l.scope.StopReason = scope.StopReason
	}
	return nil
}

func (l *paneScopeLedger) ResolveExecutionScope(_ context.Context, proof runtime.ExecutionScopeEnd) error {
	if proof != l.scope.End(runtime.ScopeLocalEnded, proof.At) || l.scope.StopRequestedAt.IsZero() {
		return errors.New("the proof was written without the exact Stop obligation")
	}
	if l.beforeSave != nil {
		if err := l.beforeSave(); err != nil {
			return err
		}
	}
	l.scope.EndKind, l.scope.EndedAt = proof.Kind, proof.At
	return nil
}

func TestRealTmuxTheEndOfATaskIsProvedWithAndWithoutItsLauncher(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("the agent has stopped before: %t", stopped), func(t *testing.T) {
			t.Parallel()
			ledger := &paneScopeLedger{}
			l := newLauncherPaneRig(t, func(o *Options) { o.ExecutionScopes = ledger })
			ctx := testwait.Context(t)
			spec := l.agentSpec("LEGION-29")
			spec.TaskScope = true
			loc, err := l.rt.Spawn(ctx, spec)
			if err != nil {
				t.Fatal(err)
			}
			ledger.scope = runtime.ExecutionScope{Claim: loc.Claim, Generation: spec.Generation, Locator: &loc}
			ledger.beforeSave = func() error {
				if _, connected := l.rt.paneLaunchers.State(loc.Claim, loc.LauncherID()); !connected {
					return errors.New("the launcher disconnected before its exact proof was saved")
				}
				return nil
			}
			job, lines := l.writer(t, spec)
			if stopped {
				if err := l.rt.Stop(ctx, loc); err != nil {
					t.Fatal(err)
				}
				l.restart(t)
				if _, connected := l.rt.paneLaunchers.State(loc.Claim, loc.LauncherID()); connected {
					t.Fatal("the stopped launcher is still connected after restart")
				}
			}
			if err := l.rt.StopTaskScope(ctx, loc, spec.Generation); err != nil {
				t.Fatal(err)
			}
			if ledger.scope.EndKind != runtime.ScopeLocalEnded || ledger.scope.EndedAt.IsZero() {
				t.Fatalf("scope after Stop = %+v", ledger.scope)
			}
			l.wantNoWork(t, loc, job, lines)
		})
	}
}

func TestRealTmuxDeadLauncherWithADetachedWriterDoesNotProveStop(t *testing.T) {
	t.Parallel()
	ledger := &paneScopeLedger{}
	l := newLauncherPaneRig(t, func(o *Options) { o.ExecutionScopes = ledger })
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-29")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	ledger.scope = runtime.ExecutionScope{Claim: loc.Claim, Generation: spec.Generation, Locator: &loc}
	_, lines := l.writer(t, spec)
	_, inc, err := l.rt.paneOf(loc)
	if err != nil {
		t.Fatal(err)
	}
	pid, _, err := l.rt.paneShim(inc)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the killed launcher to disconnect", func() bool {
		_, connected := l.rt.paneLaunchers.State(loc.Claim, loc.LauncherID())
		return !connected
	})
	l.restart(t)
	err = l.rt.StopTaskScope(ctx, loc, spec.Generation)
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Code != "ScopeEndUnconfirmed" || !strings.Contains(err.Error(), loc.Label()) {
		t.Fatalf("exact Stop after launcher death = %v, want the location of the unproved scope", err)
	}
	if ledger.scope.StopRequestedAt.IsZero() || !ledger.scope.EndedAt.IsZero() {
		t.Fatalf("scope after launcher death = %+v, want a Stop still owed", ledger.scope)
	}
	before := lines()
	testwait.Eventually(t, "the detached writer to write after the refused Stop", func() bool { return lines() > before })
}

func TestRealTmuxSilentLauncherCannotHoldAnExactStop(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-29")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	job, lines := l.writer(t, spec)
	pane, inc, err := l.rt.paneOf(loc)
	if err != nil {
		t.Fatal(err)
	}
	rt := l.newRuntime(func(o *Options) {
		o.StopGrace = 300 * time.Millisecond
		o.CommandTimeout = time.Second
	})
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	session := rt.paneLaunchers.AcceptPane(loc, shimwire.LauncherHello{
		LauncherID: "silent", PodUID: loc.LauncherID(),
	}, false)
	go session.ServeLauncher(server, bufio.NewReader(server), shimwire.NewWriter(server))
	if err := shimwire.NewWriter(client).WriteFrame(shimwire.LauncherState{}); err != nil {
		t.Fatal(err)
	}
	request := make(chan shimwire.Frame, 1)
	go func() {
		line, err := shimwire.NewReader(bufio.NewReader(client)).ReadLine()
		if err != nil {
			request <- nil
			return
		}
		frame, _ := shimwire.Decode(line)
		request <- frame
	}()
	outer, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	err = rt.StopTaskScope(outer, loc, spec.Generation)
	select {
	case frame := <-request:
		stop, ok := frame.(shimwire.LauncherStop)
		if !ok || stop.Generation != spec.Generation || !stop.ProveScope {
			t.Fatalf("silent launcher received %+v, want an exact Stop", frame)
		}
	default:
		t.Fatal("the Stop returned without ordering the silent launcher")
	}
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Op != fault.StopWorker || failure.Class != fault.Transient ||
		failure.Code != "ScopeEndUnconfirmed" || !errors.Is(err, context.DeadlineExceeded) || outer.Err() != nil {
		t.Fatalf("exact Stop returned %v with caller context %v; want its own expired proof deadline", err, outer.Err())
	}
	if kind, err := rt.ExecutionScopeEnd(ctx, loc, spec.Generation); err != nil || kind != "" {
		t.Fatalf("silent launcher's scope proof = %q, %v", kind, err)
	}
	if v, err := l.rt.verifyPane(ctx, pane, inc); err != nil || !v.verified() {
		t.Fatalf("timed-out Stop touched the pane: %+v, %v", v, err)
	}
	if err := l.rt.StopTaskScope(ctx, loc, spec.Generation); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, loc, job, lines)
}

// A closed pane is no proof: its launcher first ends what runs below it.
func TestRealTmuxALauncherThatOutlivesItsPaneIsNotGone(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	loc, err := l.rt.Spawn(testwait.Context(t), l.agentSpec("LEGION-23"))
	if err != nil {
		t.Fatal(err)
	}
	release := holdLauncher(t, panePid(t, loc))
	l.mustTmux("kill-pane", "-t", loc.Tmux.Pane)
	if obs := probe(t, l.rt, loc); obs.Kind != runtime.Uncertain {
		t.Fatalf("the pane is closed and its launcher runs, and the agent reads %+v, want uncertain", obs)
	}
	release()
	awaitGone(t, l.rt, loc, "the end of the launcher")
}

// The id of a pane says nothing about the launcher: a tmux server that starts anew gives it to another
// agent, and a person can start another program in the pane.
func TestRealTmuxAStopOfALauncherEndsNoOtherProcessOfItsPane(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	loc, err := l.rt.Spawn(ctx, l.agentSpec("LEGION-28"))
	if err != nil {
		t.Fatal(err)
	}
	pid := panePid(t, loc)
	release := holdLauncher(t, pid)
	l.mustTmux("respawn-pane", "-k", "-t", loc.Tmux.Pane, "exec sleep 600")
	other, err := strconv.Atoi(strings.TrimSpace(l.mustTmux("display-message", "-p", "-t", loc.Tmux.Pane, "#{pane_pid}")))
	if err != nil || other == pid {
		t.Fatalf("control: the pane runs process %d (%v), want another one than its launcher %d", other, err, pid)
	}
	if obs := probe(t, l.rt, loc); obs.Kind != runtime.Uncertain {
		t.Errorf("the pane runs another process and the launcher lives, and the agent reads %+v, want uncertain", obs)
	}
	run := l.rt.run
	l.rt.run = func(ctx context.Context, argv []string) (result, error) {
		if slices.Contains(argv, "list-panes") {
			return result{exitCode: 1, stderr: "server not responding"}, nil
		}
		return run(ctx, argv)
	}
	if err := l.within(t, "the stop while tmux lists no pane", func() error { return l.rt.Stop(ctx, loc) }); err == nil {
		t.Error("tmux lists no pane and the launcher lives, and the stop was no error")
	}
	l.rt.run = run
	if err := l.within(t, "the stop while the launcher is held", func() error { return l.rt.Stop(ctx, loc) }); err == nil {
		t.Error("the launcher lives, and the stop was no error")
	}
	release()
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Error(err)
	}
	if _, alive, err := l.rt.startTicks(pid); err != nil || alive {
		t.Errorf("the launcher lives after its stop: %t, %v", alive, err)
	}
	if _, alive, err := l.rt.startTicks(other); err != nil || !alive {
		t.Errorf("the stop of the launcher ended the other process of its pane: alive %t, %v", alive, err)
	}
}

func TestRealTmuxAnAgentThatEndedByItselfIsGone(t *testing.T) {
	t.Parallel()
	ledger := &paneScopeLedger{}
	l := newLauncherPaneRig(t, func(o *Options) { o.ExecutionScopes = ledger })
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-24")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	ledger.scope = runtime.ExecutionScope{Claim: loc.Claim, Generation: spec.Generation, Locator: &loc}
	job, lines := l.writer(t, spec)
	conversation := testwait.Until(t, "the agent's conversation", func() (string, bool) { return l.runs.conversation(spec.Claim) })
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	agent := descendant(t, panePid(t, loc), filepath.Base(self))
	// Claude Code writes a conversation to its file with the first message.
	(&agentruntest.Agent{ConfigDir: ClaudeConfigDir(l.rt.stateDir, spec.Claim)}).Put(conversation, "a message")
	if err := syscall.Kill(agent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launcher to report the ended scope", func() bool {
		return l.rt.launcherScopeEnded(loc, spec.Generation)
	})
	ledger.beforeSave = func() error { return errors.New("the scope store is unavailable") }
	if obs := probe(t, l.rt, loc); obs.Kind != runtime.Uncertain || !strings.Contains(obs.Detail, "the scope store is unavailable") {
		t.Fatalf("Probe after a failed proof write = %+v, want Uncertain", obs)
	}
	if _, connected := l.rt.paneLaunchers.State(loc.Claim, loc.LauncherID()); !connected {
		t.Fatal("Probe tore down the launcher after a failed proof write")
	}
	ledger.beforeSave = nil
	testwait.Until(t, "the ended agent to read gone", paced(costlyPace, func() (runtime.Observation, bool) {
		obs := probe(t, l.rt, loc)
		return obs, obs.Kind == runtime.Gone
	}))
	if ledger.scope.EndKind != runtime.ScopeLocalEnded || ledger.scope.EndedAt.IsZero() {
		t.Fatalf("Probe removed the launcher without saving proof: %+v", ledger.scope)
	}
	l.wantNoWork(t, loc, job, lines)

	next := l.agentSpec("LEGION-24")
	next.Generation, next.ResumeSession = 2, conversation
	l.daemon.mu.Lock()
	l.daemon.claims[next.BootToken] = bootClaim{token: next.Claim, tree: "LEGION-24", issue: "LEGION-24", role: claim.RoleImplementer, generation: 2}
	l.daemon.mu.Unlock()
	l.runs.forget()
	resumed, err := l.rt.Resume(ctx, &loc, next)
	if err != nil {
		t.Fatalf("resume the conversation %s: %v", conversation, err)
	}
	ledger.scope = runtime.ExecutionScope{Claim: resumed.Claim, Generation: next.Generation, Locator: &resumed}
	got := testwait.Until(t, "the resumed conversation, or the end of its launcher", func() (string, bool) {
		if id, told := l.runs.conversation(spec.Claim); told {
			return id, true
		}
		_, alive, err := l.rt.startTicks(panePid(t, resumed))
		return "", err == nil && !alive
	})
	if got != conversation {
		t.Errorf("the next run has the conversation %q, want %s", got, conversation)
	}
	if err := l.rt.Stop(ctx, resumed); err != nil {
		t.Fatal(err)
	}
}

// A role that is put into acp_roles goes on with the conversation that Claude Code had in the worker shim,
// as it does in a pod.
func TestRealTmuxALauncherGoesOnWithAConversationOfTheWorkerShim(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-31")
	configDir, conversation := ClaudeConfigDir(l.rt.stateDir, spec.Claim), claudelaunch.NewSessionID()
	(&agentruntest.Agent{ConfigDir: configDir}).Put(conversation, "a message")
	files, err := filepath.Glob(filepath.Join(configDir, "projects", "*", conversation+".jsonl"))
	if err != nil || len(files) != 1 {
		t.Fatalf("the conversation of the worker shim has the files %q: %v", files, err)
	}
	spec.ResumeSessionFile, spec.ResumeSessionID = files[0], conversation
	loc, err := l.rt.Resume(ctx, nil, spec)
	if err != nil {
		t.Fatal(err)
	}
	got := testwait.Until(t, "the conversation, or the end of its launcher", func() (string, bool) {
		if id, told := l.runs.conversation(spec.Claim); told {
			return id, true
		}
		_, alive, err := l.rt.startTicks(panePid(t, loc))
		return "", err == nil && !alive
	})
	if got != conversation {
		t.Errorf("the launcher has the conversation %q, want %s", got, conversation)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
}

func (l *launcherPaneRig) opened() func() []string {
	var mu sync.Mutex
	var commands []string
	base := l.rt.run
	l.rt.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "new-window" {
			mu.Lock()
			commands = append(commands, argv[len(argv)-1])
			mu.Unlock()
		}
		return base(ctx, argv)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(commands)
	}
}

func (l *launcherPaneRig) nextRun(spec runtime.SpawnSpec, generation uint64, program string) runtime.SpawnSpec {
	next := l.agentSpecOf(spec.Issue, spec.Role)
	next.AgentProgram, next.Generation = program, generation
	l.daemon.mu.Lock()
	l.daemon.claims[next.BootToken] = bootClaim{token: next.Claim, tree: spec.Tree, issue: spec.Issue, role: spec.Role, generation: generation}
	l.daemon.mu.Unlock()
	return next
}

func valueOf(command, flag string) string {
	fields := strings.Fields(command)
	if at := slices.Index(fields, flag); at >= 0 && at+1 < len(fields) {
		return fields[at+1]
	}
	return ""
}

func (l *launcherPaneRig) conversationOf(t *testing.T, spec runtime.SpawnSpec, loc runtime.Locator) string {
	t.Helper()
	return testwait.Until(t, "the conversation, or the end of its launcher", func() (string, bool) {
		if id, told := l.runs.conversation(spec.Claim); told {
			return id, true
		}
		_, alive, err := l.rt.startTicks(panePid(t, loc))
		return "", err == nil && !alive
	})
}

// A role that is taken out of acp_roles goes on in the worker shim with the conversation that Claude Code
// had under the launcher.
func TestRealTmuxTheWorkerShimGoesOnWithAConversationOfTheLauncher(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	opened := l.opened()
	spec := l.agentSpec("LEGION-32")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	conversation := testwait.Until(t, "the agent's conversation", func() (string, bool) { return l.runs.conversation(spec.Claim) })
	(&agentruntest.Agent{ConfigDir: ClaudeConfigDir(l.rt.stateDir, spec.Claim)}).Put(conversation, "a message")
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
	next := l.nextRun(spec, 2, "")
	next.ResumeSession = conversation
	before := len(opened())
	resumed, err := l.rt.Resume(ctx, &loc, next)
	if err != nil {
		t.Fatalf("the worker shim's start of the launcher's conversation %s = %v", conversation, err)
	}
	if commands := opened()[before:]; len(commands) != 1 || valueOf(commands[0], "--resume") != conversation || strings.Contains(commands[0], "--session-id") {
		t.Errorf("the worker shim's start opened the windows %q, want one that resumes %s", commands, conversation)
	}
	_ = l.rt.Stop(ctx, resumed)
}

// A Claude Code conversation keeps its ID from the worker shim to the launcher and back.
func TestRealTmuxAClaudeCodeConversationGoesFromTheWorkerShimToTheLauncherAndBack(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	opened := l.opened()
	spec := l.agentSpec("LEGION-33")
	spec.AgentProgram = ""
	first, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	commands := opened()
	conversation := ""
	if len(commands) == 1 {
		conversation = valueOf(commands[0], "--session-id")
	}
	if !claudelaunch.IsSessionID(conversation) {
		t.Fatalf("the worker shim's start opened the windows %q, want one that names its Claude Code session", commands)
	}
	_ = l.rt.Stop(ctx, first)
	configDir := ClaudeConfigDir(l.rt.stateDir, spec.Claim)
	agent := &agentruntest.Agent{ConfigDir: configDir}
	agent.Put(conversation, "a message of the worker shim's run")
	written, err := filepath.Glob(filepath.Join(configDir, "projects", "*", conversation+".jsonl"))
	if err != nil || len(written) != 1 {
		t.Fatalf("the conversation has the files %q: %v", written, err)
	}
	second := l.nextRun(spec, 2, shimwire.AgentProgramClaudeCode)
	second.ResumeSessionFile, second.ResumeSessionID = written[0], conversation
	l.runs.forget()
	loc, err := l.rt.Resume(ctx, &first, second)
	if err != nil {
		t.Fatalf("the launcher's start of the worker shim's conversation %s = %v", conversation, err)
	}
	if got := l.conversationOf(t, spec, loc); got != conversation {
		t.Fatalf("the launcher has the conversation %q, want %s", got, conversation)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}

	third := l.nextRun(spec, 3, "")
	third.ResumeSession = conversation
	before := len(opened())
	resumed, err := l.rt.Resume(ctx, &loc, third)
	if err != nil {
		t.Fatalf("the worker shim's start of the conversation %s after the launcher's run = %v", conversation, err)
	}
	if commands := opened()[before:]; len(commands) != 1 || valueOf(commands[0], "--resume") != conversation || strings.Contains(commands[0], "--session-id") {
		t.Errorf("the worker shim's start opened the windows %q, want one that resumes %s", commands, conversation)
	}
	_ = l.rt.Stop(ctx, resumed)
}

func TestRealTmuxAPaneWhoseRecordWasLostIsFoundWithItsLauncher(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-25")
	loc, err := l.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	l.restart(t)
	found, ok, err := l.rt.FindTaskProcess(ctx, spec.Claim, spec.Generation)
	if err != nil || !ok || found.Incarnation != loc.Incarnation || found.LauncherID() != loc.LauncherID() {
		t.Fatalf("the pane of generation %d was found as %+v (%t, %v), want %+v", spec.Generation, found, ok, err, loc)
	}
	if err := l.rt.Stop(ctx, found); err != nil {
		t.Fatal(err)
	}
}

// TestRealTmuxAFailedStartIsFoundUntilItsWorkHasEnded has a start fail whose work outlives the grace of
// the stop: the launcher can list no process, so it stays when its pane is closed. The daemon that then
// asks for the process of that run must not hear that there is none, also after its own restart.
func TestRealTmuxAFailedStartIsFoundUntilItsWorkHasEnded(t *testing.T) {
	t.Parallel()
	l := newLauncherPaneRig(t)
	ctx := testwait.Context(t)
	spec := l.agentSpec("LEGION-27")
	writes, installer := l.writes(spec), filepath.Join(l.dir, "installer")
	script := `#!/bin/sh
setsid /bin/sh -c 'trap "" HUP TERM; while :; do echo "$$" >>"$1"; sleep 0.05; done' sh ` + shellprefix.Word(writes) + ` </dev/null >/dev/null 2>&1 &
until [ -s ` + shellprefix.Word(writes) + ` ]; do sleep 0.01; done
prlimit --pid "$PPID" --nofile=0: && exit 1
`
	if err := execfile.Write(installer, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	l.launch.SkillInstaller = installer
	l.restart(t)
	if err := l.within(t, "the failed start", func() error { _, err := l.rt.Spawn(ctx, spec); return err }); err == nil {
		t.Fatal("the start whose installer failed was no error, so this test shows nothing")
	}
	job, lines := l.writer(t, spec)
	var loc runtime.Locator
	for _, when := range []string{"after the failed start", "after a restart of the daemon"} {
		found, ok, err := l.rt.FindTaskProcess(ctx, spec.Claim, spec.Generation)
		if err != nil || !ok {
			t.Fatalf("%s its job %d still writes, and the process of the run was found: %t (%v)", when, job, ok, err)
		}
		loc = found
		// A daemon that starts deletes the secret files of each claim that has no process on record.
		if err := os.RemoveAll(runtime.SecretsDir(l.rt.stateDir)); err != nil {
			t.Fatal(err)
		}
		l.restart(t)
	}
	next := l.agentSpec("LEGION-27")
	next.Generation = 2
	if err := l.within(t, "the next start", func() error { _, err := l.rt.Spawn(ctx, next); return err }); err == nil {
		t.Error("the next run started beside the work of the failed one")
	}
	if _, ok, err := l.rt.FindTaskProcess(ctx, spec.Claim, next.Generation); err == nil && !ok {
		t.Errorf("asked for the process of the refused start, the search says that nothing runs, and job %d of the start before still writes", job)
	}
	if err := l.within(t, "the release of a claim with no locator", func() error { return l.rt.Release(ctx, runtime.Known{Claim: spec.Claim}) }); err == nil {
		t.Errorf("the release of the claim was no error, and job %d of its failed start still writes", job)
	}
	if err := l.within(t, "the stop of what still runs", func() error { return l.rt.Stop(ctx, loc) }); err == nil {
		t.Error("the stop was no error although the launcher still runs")
	}
	if said, err := exec.Command("prlimit", "--pid", fmt.Sprint(panePid(t, loc)), "--nofile=1024:").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, said)
	}
	if err := l.rt.Stop(ctx, loc); err != nil {
		t.Fatal(err)
	}
	l.wantNoWork(t, loc, job, lines)
	if err := l.rt.Release(ctx, runtime.Known{Claim: spec.Claim}); err != nil {
		t.Errorf("nothing is left, and the release of the claim failed: %v", err)
	}
	for _, generation := range []uint64{spec.Generation, next.Generation} {
		if found, ok, err := l.rt.FindTaskProcess(ctx, spec.Claim, generation); err != nil || ok {
			t.Errorf("nothing is left, and the process of run %d was found as %+v (%t, %v)", generation, found, ok, err)
		}
	}
}

// The sudo rule that an operator writes for runtime.tmux.pane_user admits `legion pane-host *`.
func TestTheLauncherOfAPaneRunsUnderTheSudoRule(t *testing.T) {
	t.Parallel()
	command := launcherShellCommand(shimCommand{sudo: "/usr/bin/sudo", paneUser: "legion-pane", legion: "/usr/local/bin/legion", workspace: "/w"},
		runtime.Locator{Claim: "legion-legion-1-implementer", Tmux: &runtime.TmuxLocator{Generation: 1}}, claim.RoleImplementer, time.Second)
	if want := " -u legion-pane -- /usr/local/bin/legion pane-host "; !strings.Contains(command, want) {
		t.Errorf("the command of the pane is %q, want %q in it", command, want)
	}
}

func TestTheLauncherOfAPaneIsAdmittedForItsOwnRunOnly(t *testing.T) {
	t.Parallel()
	token := claim.Token("legion-legion-26-implementer")
	quiet := slog.New(slog.DiscardHandler)
	rt := &Runtime{stateDir: t.TempDir(), readProc: os.ReadFile, paneLaunchers: launcherconn.New(&paneRuns{}, nil, quiet), log: quiet}
	ticks, alive, err := rt.startTicks(os.Getpid())
	if err != nil || !alive {
		t.Fatalf("read test process: alive=%t, %v", alive, err)
	}
	inc := incarnation{pid: os.Getpid(), ticks: ticks}.String()
	loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: inc,
		Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: 3, LauncherIncarnation: inc}}
	if err := rt.recordLauncher(loc); err != nil {
		t.Fatal(err)
	}
	retired := loc
	retired.Tmux = &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: 2, LauncherIncarnation: inc}
	rt.executionScopes = &paneScopeLedger{scope: runtime.ExecutionScope{
		Claim: token, Generation: 2, Locator: &retired, StopRequestedAt: time.Now(),
	}}
	resolve := func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		switch bootToken {
		case "current":
			return token, 3, false, true, nil
		case "stale":
			return token, 2, true, true, nil
		case "fault":
			return "", 0, false, false, errors.New("the database is away")
		}
		return "", 0, false, false, nil
	}
	resolveStop := func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if bootToken == "retired" {
			return token, 2, false, true, nil
		}
		return "", 0, false, false, nil
	}
	own := (runtime.Locator{Claim: token, Tmux: &runtime.TmuxLocator{Generation: 3}}).LauncherID()
	older := (runtime.Locator{Claim: token, Tmux: &runtime.TmuxLocator{Generation: 2}}).LauncherID()
	for _, tc := range []struct {
		name, token, id string
		admitted, runs  bool
	}{
		{"the launcher of the current run", "current", own, true, true},
		{"the launcher of an earlier run", "stale", older, false, false},
		{"another launcher with the current token", "current", older, false, false},
		{"an unknown token", "other", own, false, false},
		{"a token that could not be read", "fault", own, false, false},
		{"an exact retired launcher", "retired", older, true, false},
		{"another launcher with the retired token", "retired", own, false, false},
	} {
		handler, ack, reason := rt.LauncherResolver(resolve, resolveStop)(t.Context(), shimwire.LauncherHello{Token: tc.token, PodUID: tc.id, Role: "implementer"}, os.Getpid())
		if (handler != nil) != tc.admitted || tc.runs != ack.AgentRuns || tc.admitted == (reason != "") {
			t.Errorf("%s: admitted %t with %+v and reason %q, want admitted %t and agent runs %t", tc.name, handler != nil, ack, reason, tc.admitted, tc.runs)
		}
	}
}
