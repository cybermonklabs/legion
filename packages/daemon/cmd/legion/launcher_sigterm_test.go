package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testLauncherGateEnv = "LEGION_TEST_LAUNCHER_GATE"

func holdLauncherRun(dir string) {
	_ = os.WriteFile(filepath.Join(dir, "held"), nil, 0o600)
	for deadline := time.Now().Add(2 * time.Minute); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "release")); err == nil {
			return
		}
	}
}

const endingStandIn = `#!/bin/sh
printf '%s' "$$" > "$STANDIN_PID.tmp" && mv "$STANDIN_PID.tmp" "$STANDIN_PID"
while :; do sleep 1; done
`

// A pod's end sends the launcher SIGTERM, a closed tmux pane sends it SIGHUP, and Ctrl-\ in that pane SIGQUIT.
// Each is a stop: the launcher ends its role, waits for it, and exits 0. A launcher whose
// --sandbox is named "--actor" takes SIGTERM as a stop too: the early read takes that value for
// the actor flag and catches SIGTERM from the process's start, and the command, whose flags read
// no actor, ends that catch. The control is a build that keeps the catch: that launcher ignores
// SIGTERM, and the "--actor" case fails.
func TestTheLauncherCatchesSIGTERMAndRunsItsOwnStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, network, sandbox string
		end                    syscall.Signal
	}{
		{"SIGTERM in a pod", "tcp", "s", syscall.SIGTERM},
		{"SIGTERM in a pod whose sandbox is named --actor", "tcp", "--" + launcher.ActorFlag, syscall.SIGTERM},
		{"SIGHUP in a tmux pane", "unix", "s", syscall.SIGHUP},
		{"SIGQUIT in a tmux pane", "unix", "s", syscall.SIGQUIT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testLauncherEnd(t, tc.network, tc.sandbox, tc.end)
		})
	}
}

func testLauncherEnd(t *testing.T, network, sandbox string, end syscall.Signal) {
	dir, err := os.MkdirTemp("", "launcher-end-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	script, pidFile := filepath.Join(dir, "agent"), filepath.Join(dir, "agent.pid")
	if err := execfile.Write(script, []byte(endingStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token-controller\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "role.md")
	if err := os.WriteFile(text, []byte("You are the controller."), 0o600); err != nil {
		t.Fatal(err)
	}
	private, temporary := filepath.Join(dir, "private"), filepath.Join(dir, "tmp")
	for _, made := range []string{private, temporary} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if pid, ok := standInPID(pidFile); ok && standInRuns(pid, script) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	address, place := "127.0.0.1:0", []string{"--private-dir", private}
	if network == "unix" {
		address, place = filepath.Join(dir, "daemon.sock"), []string{"--reap-orphans"}
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(testwait.Remaining(t))
	if err := listener.(interface{ SetDeadline(time.Time) error }).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	logged := func() string {
		written, _ := os.ReadFile(logFile.Name())
		return string(written)
	}
	cmd := exec.Command(legionCopy(t), append([]string{"launcher", "--connect", network + "://" + listener.Addr().String(), "--sandbox", sandbox, "--pod-uid", "p",
		"--token-file", token, "--role", "controller", "--stop-grace", "10s"}, place...)...)
	cmd.Env = append(os.Environ(), testMainEnv+"=1", "TMPDIR="+temporary)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
		_ = listener.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})

	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept the launcher's connection: %v; the launcher wrote: %s", err, logged())
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	reader, writer := bufio.NewReader(conn), shimwire.NewWriter(conn)
	next := func(what string) shimwire.Frame {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read %s: %v; the launcher wrote: %s", what, err, logged())
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return frame
	}
	if frame := next("the launcher's hello"); !isHelloOf(frame, "controller", "token-controller") {
		t.Fatalf("the launcher's first frame = %#v, want the controller's hello with its token", frame)
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}
	env := []string{"STANDIN_PID=" + pidFile, "XDG_STATE_HOME=" + filepath.Join(dir, "state")}
	for _, name := range podsafety.ScratchVariables {
		env = append(env, name+"="+filepath.Join(dir, "scratch", name))
	}
	if err := writer.WriteFrame(shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{script}, Env: env,
		Agent: &shimwire.LauncherAgentOrder{Program: shimwire.AgentProgramClaudeCode, Role: "controller", RoleType: "controller",
			Directory: dir, RoleTextFile: text, Executable: "/bin/true", SkillInstaller: "/bin/true"},
	}); err != nil {
		t.Fatal(err)
	}
	for {
		frame := next("the launcher's answer to its start")
		if _, ok := frame.(shimwire.LauncherState); ok {
			continue
		}
		if result, ok := frame.(shimwire.LauncherStartResult); !ok || !result.OK {
			t.Fatalf("the launcher answered its start with %#v, want it started; it wrote: %s", frame, logged())
		}
		break
	}
	testwait.Eventually(t, "the stand-in agent to write its pid, or the launcher to exit", func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		_, err := os.Stat(pidFile)
		return err == nil
	})
	pid, ok := standInPID(pidFile)
	if !ok {
		t.Fatalf("the launcher exited before its stand-in agent wrote its pid: %v; it wrote: %s", cmd.ProcessState, logged())
	}

	if err := cmd.Process.Signal(end); err != nil {
		t.Fatalf("send the launcher %v: %v", end, err)
	}
	testwait.Receive(t, "the launcher's exit after its signal", exited)
	if state := cmd.ProcessState; !state.Exited() || state.ExitCode() != 0 {
		t.Errorf("the launcher ended with %v after its %v, want its own exit, status 0, at the end of its stop; it wrote: %s", state, end, logged())
	}
	if left, err := filepath.Glob(filepath.Join(temporary, "legion-launcher-*")); err != nil || len(left) != 0 {
		t.Errorf("the launcher left its private directory %v (%v)", left, err)
	}
	if standInRuns(pid, script) {
		t.Errorf("the stand-in agent (pid %d) still runs after the launcher exited: the launcher did not wait for its role to end", pid)
	}
}

type actorProcess struct {
	cmd       *exec.Cmd
	exited    chan struct{}
	listener  net.Listener
	deadline  time.Time
	logged    func() string
	workspace string
}

const sigtermActorName, sigtermActorUID = "legion-acme-controller-7f3a", "uid-actor-7f3a"

func startActorProcess(t *testing.T, env ...string) *actorProcess {
	t.Helper()
	dir := t.TempDir()
	metadata, rolesDir, workspace := filepath.Join(dir, "ate"), filepath.Join(dir, "roles"), filepath.Join(dir, "workspace")
	for _, made := range []string{metadata, rolesDir, workspace} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, value := range map[string]string{"actor-name": sigtermActorName, "actor-uid": sigtermActorUID} {
		if err := os.WriteFile(filepath.Join(metadata, name), []byte(value+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	enc := base64.RawURLEncoding
	tokens := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != launcher.ActorTokenPath {
			http.NotFound(w, r)
			return
		}
		now := time.Now()
		_, _ = io.WriteString(w, enc.EncodeToString([]byte(`{"alg":"ES256"}`))+"."+
			enc.EncodeToString(fmt.Appendf(nil, `{"iat":%d,"exp":%d}`, now.Unix(), now.Add(600*time.Second).Unix()))+".no-signature\n")
	}))
	t.Cleanup(tokens.Close)
	caFile := filepath.Join(dir, "token-route-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tokens.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	p := &actorProcess{listener: listener, deadline: time.Now().Add(testwait.Remaining(t)), workspace: workspace, exited: make(chan struct{})}
	if err := listener.(*net.TCPListener).SetDeadline(p.deadline); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	p.logged = func() string {
		written, _ := os.ReadFile(logFile.Name())
		return string(written)
	}
	p.cmd = exec.Command(legionCopy(t), "launcher", "--connect", "tcp://"+listener.Addr().String(), "--"+launcher.ActorFlag,
		"--"+launcher.ActorMetadataFlag, metadata, "--"+launcher.ActorTokenURLFlag, tokens.URL, "--"+launcher.ActorTokenCAFileFlag, caFile,
		"--roles-dir", rolesDir, "--stop-grace", "10s")
	p.cmd.Env = append(append(os.Environ(), testMainEnv+"=1"), env...)
	p.cmd.Stdout, p.cmd.Stderr = logFile, logFile
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = p.cmd.Wait()
		close(p.exited)
		_ = listener.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-p.exited:
		default:
			_ = p.cmd.Process.Kill()
			<-p.exited
		}
	})
	return p
}

func (p *actorProcess) accept(t *testing.T, what string) (func(string) shimwire.Frame, *shimwire.Writer) {
	t.Helper()
	conn, err := p.listener.Accept()
	if err != nil {
		t.Fatalf("accept %s: %v; the launcher wrote: %s", what, err, p.logged())
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(p.deadline); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	return func(what string) shimwire.Frame {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read %s: %v; the launcher wrote: %s", what, err, p.logged())
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return frame
	}, shimwire.NewWriter(conn)
}

func (p *actorProcess) adoptController(t *testing.T) (hello shimwire.LauncherHello, nextActor func(string) shimwire.Frame) {
	t.Helper()
	nextActor, actorWriter := p.accept(t, "the actor link")
	hello, ok := nextActor("the actor hello").(shimwire.LauncherHello)
	if !ok || !hello.Actor || hello.Role != "" || hello.Sandbox != sigtermActorName || hello.PodUID != sigtermActorUID || !strings.Contains(hello.Token, ".") {
		t.Fatalf("the launcher's first hello = %#v, want the actor hello with the token route's token, naming the actor", hello)
	}
	adoption := shimwire.LauncherAdopt{ID: "adopt-controller", Issue: "ACME", Workspace: p.workspace, Actor: true,
		Roles: map[string]shimwire.LauncherAdoptRole{"controller": {GH: map[string]string{"acme/hosts.yml": "gh-controller"}}}}
	for _, frame := range []shimwire.Frame{shimwire.LauncherHelloAck{ActorFrames: true}, adoption} {
		if err := actorWriter.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	return hello, nextActor
}

func (p *actorProcess) interrupt(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("send SIGINT to the launcher: %v", err)
	}
	testwait.Receive(t, "the launcher's exit after its SIGINT", p.exited)
	if state := p.cmd.ProcessState; !state.Exited() || state.ExitCode() != 0 {
		t.Errorf("the launcher ended with %v after its SIGINT, want its own exit, status 0; it wrote: %s", state, p.logged())
	}
}

// An actor's launcher, `legion launcher --actor`, takes SIGTERM, which Agent Substrate sends PID 1
// of an actor when it drains the actor's worker, as a drain to report: it sends launcher_drain on
// its actor link, whose daemon takes the actor's frames, stays up, and its role's connection still
// answers a command; SIGINT then stops it, exit 0. The control is a build whose main cancels the
// command on SIGTERM in actor mode as it does for a pod: the launcher stops its roles and exits,
// and this test fails. A role's agent child cannot start here, since a role of the roles-dir form
// starts under role-init in namespaces of its own, which need the container's paths; so this test
// holds the role at its connection. TestTheDrainCountsTheRolesWhoseTurnRunsAndLeavesThemRunning
// (internal/launcher) holds that a drain leaves a role's child running, and l5-suspend's
// v-no-restart-release test holds the real child, with the real launcher as PID 1 of an atefake
// actor.
func TestTheActorLauncherSendsDrainOnSIGTERMAndKeepsItsRoles(t *testing.T) {
	t.Parallel()
	p := startActorProcess(t)
	hello, nextActor := p.adoptController(t)
	if answer, ok := nextActor("the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer = %#v, want OK; the launcher wrote: %s", answer, p.logged())
	}
	nextRole, roleWriter := p.accept(t, "the controller's connection")
	if frame := nextRole("the controller's hello"); !isHelloOf(frame, "controller", hello.Token) {
		t.Fatalf("the controller's hello = %#v, want the controller's with the actor token", frame)
	}
	if err := roleWriter.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}

	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the launcher: %v", err)
	}
	if frame := nextActor("the drain after SIGTERM"); frame != (shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM}) {
		t.Fatalf("the actor link sent %#v after SIGTERM, want launcher_drain{reason: sigterm, activeTurns: 0}; the launcher wrote: %s", frame, p.logged())
	}
	if err := roleWriter.WriteFrame(shimwire.LauncherRefreshGitHub{ID: "refresh-after-sigterm", GH: map[string]string{"acme/hosts.yml": "gh-after"}}); err != nil {
		t.Fatalf("the controller's connection after SIGTERM: %v", err)
	}
	for {
		frame := nextRole("the controller's answer after SIGTERM")
		if result, ok := frame.(shimwire.LauncherRefreshGitHubResult); ok {
			if !result.OK {
				t.Fatalf("the controller answered %#v after SIGTERM, want OK", result)
			}
			break
		}
	}
	select {
	case <-p.exited:
		t.Fatalf("the launcher exited after SIGTERM (%v), want it up with its roles; it wrote: %s", p.cmd.ProcessState, p.logged())
	default:
	}
	p.interrupt(t)
}

// A SIGTERM that reaches an actor's launcher before launcher.Run has started is a drain too: main
// catches it from the process's start and hands it to Run, which sends launcher_drain on the
// actor link's first connection whose daemon takes it. A test hook holds the command before Run
// until the test releases it, after the SIGTERM and a second in which the process must not end.
// The control is a build that catches SIGTERM only in Run: the Go runtime's own handler ends the
// process with the signal while it is held, and this test fails.
func TestTheActorLauncherReportsASIGTERMThatComesBeforeRun(t *testing.T) {
	t.Parallel()
	gate := t.TempDir()
	p := startActorProcess(t, testLauncherGateEnv+"="+gate)
	testwait.Eventually(t, "the launcher to be held before Run, or to exit", func() bool {
		select {
		case <-p.exited:
			return true
		default:
		}
		_, err := os.Stat(filepath.Join(gate, "held"))
		return err == nil
	})
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the launcher: %v", err)
	}
	select {
	case <-p.exited:
		t.Fatalf("the launcher ended with %v on a SIGTERM before Run, want it held and up; it wrote: %s", p.cmd.ProcessState, p.logged())
	case <-time.After(time.Second):
	}
	if err := os.WriteFile(filepath.Join(gate, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, nextActor := p.adoptController(t)
	var drained, adopted bool
	for range 2 {
		switch frame := nextActor("the drain and the adoption's answer").(type) {
		case shimwire.LauncherDrain:
			drained = frame == shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM}
		case shimwire.LauncherAdoptResult:
			adopted = frame.OK
		default:
			t.Fatalf("the actor link sent %#v, want the drain and the adoption's answer; the launcher wrote: %s", frame, p.logged())
		}
	}
	if !drained || !adopted {
		t.Fatalf("the actor link's first frames drained %t and adopted %t, want both; the launcher wrote: %s", drained, adopted, p.logged())
	}
	p.interrupt(t)
}

// stopSignals and actorLauncher read --actor as the launcher's flags read it, with
// strconv.ParseBool, and only for the launcher itself: not after `--`, and not for a subcommand,
// which takes no --actor. They cannot see --actor as the value of another flag, as in
// `--sandbox --actor` (valueOf): they read the flag there, so main catches SIGTERM early. The
// command, whose flags read no actor, then ends that catch: it hands the launcher no Terms, and a
// SIGTERM the catch already holds cancels the context it runs the launcher with.
func TestActorLauncherReadsTheActorFlagAsTheLauncherDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		args       []string
		actor      bool
		valueOf    bool
		subcommand bool
	}{
		{args: []string{"launcher", "--actor"}, actor: true},
		{args: []string{"launcher", "--connect", "tcp://127.0.0.1:1", "--actor=true"}, actor: true},
		{args: []string{"launcher", "--actor=1"}, actor: true},
		{args: []string{"launcher", "--actor=t"}, actor: true},
		{args: []string{"launcher", "--actor=TRUE"}, actor: true},
		{args: []string{"launcher", "--actor=false"}},
		{args: []string{"launcher", "--actor=0"}},
		{args: []string{"launcher", "--actor", "--actor=false"}},
		{args: []string{"launcher", "--actor=false", "--actor"}, actor: true},
		{args: []string{"launcher", "--actor=no"}},
		{args: []string{"launcher", "--actors"}},
		{args: []string{"launcher", "--roles-dir", "/roles", "--", "--actor"}},
		{args: []string{"launcher", "--roles-dir", "/roles", "--sandbox", "--actor"}, valueOf: true},
		{args: []string{"launcher"}},
		{args: []string{"launcher", "role-init", "--actor"}, subcommand: true},
		{args: []string{"workspace-init", "--actor"}, subcommand: true},
	} {
		early := tc.actor || tc.valueOf
		if got := actorLauncher(tc.args); got != early {
			t.Errorf("actorLauncher(%q) = %t, want %t", tc.args, got, early)
		}
		want := []os.Signal{os.Interrupt, syscall.SIGTERM}
		if early {
			want = []os.Signal{os.Interrupt}
		}
		if got := stopSignals(tc.args); !slices.Equal(got, want) {
			t.Errorf("stopSignals(%q) = %v, want %v", tc.args, got, want)
		}
		if tc.subcommand {
			continue
		}
		flags := newLauncherCommandRunning(io.Discard, io.Discard, nil, nil).Flags()
		parsed := flags.Parse(tc.args[1:]) == nil
		actor, _ := flags.GetBool(launcher.ActorFlag)
		if pflagSays := parsed && actor; pflagSays != tc.actor {
			t.Errorf("the launcher's own flags read %q as --actor %t (parsed %t), and the case says %t", tc.args, pflagSays, parsed, tc.actor)
		}
		if !tc.valueOf {
			continue
		}
		terms := make(chan os.Signal, 1)
		terms <- syscall.SIGTERM
		var read *launcher.Config
		var stopped bool
		var stderr bytes.Buffer
		cmd := newLauncherCommandRunning(io.Discard, &stderr, terms, func(ctx context.Context, cfg launcher.Config) error {
			read, stopped = &cfg, ctx.Err() != nil
			return nil
		})
		if code := clicmd.Execute(context.Background(), cmd, tc.args[1:]); code != 0 || read == nil {
			t.Fatalf("legion %q: exit %d, %q; want it read and handed on", tc.args, code, stderr.String())
		}
		if read.Actor || read.Terms != nil || !stopped {
			t.Errorf("legion %q, with a SIGTERM caught before its flags were read, runs the launcher with actor %t, Terms %v and a context stopped %t; want no actor, no Terms and a stopped context",
				tc.args, read.Actor, read.Terms, stopped)
		}
	}
}

func isHelloOf(frame shimwire.Frame, role, token string) bool {
	hello, ok := frame.(shimwire.LauncherHello)
	return ok && hello.Role == role && hello.Token == token
}

func standInPID(path string) (int, bool) {
	written, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(written)))
	return pid, err == nil && pid > 0
}

func standInRuns(pid int, script string) bool {
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return err == nil && holdsArgument(cmdline, script)
}
