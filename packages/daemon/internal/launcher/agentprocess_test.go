package launcher

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func agentManager(t *testing.T) *manager {
	t.Helper()
	m := commandManager(t)
	m.private = t.TempDir()
	m.guard = &pidGuard{}
	return m
}

func TestTheClientsSocketHasItsDirectoryBehindASymlinkOfTheImage(t *testing.T) {
	t.Parallel()
	image := shortTempDir(t)
	if err := errors.Join(os.MkdirAll(filepath.Join(image, "run", "roles"), 0o755), os.Symlink("run", filepath.Join(image, "var-run"))); err != nil {
		t.Fatal(err)
	}
	m := agentManager(t)
	m.role, m.cfg.RolesDir = "tester", filepath.Join(image, "var-run", "roles")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "role.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	settings, _, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleTextFile: filepath.Join(dir, "role.md"),
	}}, []string{"XDG_STATE_HOME=" + t.TempDir()}, dir)
	if err != nil {
		t.Fatalf("an agent whose roles directory lies behind a symlink of the image does not start: %v", err)
	}
	if err := os.WriteFile(settings.Clients, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := rolefile.Remove(settings.Clients); err != nil {
		t.Fatalf("a run after the first one cannot replace the socket at %s: %v", settings.Clients, err)
	}
	listener, err := net.Listen("unix", settings.Clients)
	if err != nil {
		t.Fatalf("nobody can join the agent at %s: %v", settings.Clients, err)
	}
	_ = listener.Close()
}

func TestTheProgramGetsTheSocketPathTheRoleSees(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	m.namespaced = true
	m.cfg.roleFixedRoot = "/var/run/legion"
	state := t.TempDir()
	dir := generationDir(m.private, 7)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "role.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	role := generationDir(filepath.Join("/var/run/legion", RolePrivateDir), 7)
	command := shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleTextFile: filepath.Join(role, "role.md"),
		CallLimits: shimwire.LauncherCallLimits{ToolSeconds: 120, WaitSeconds: 240, ModelSeconds: 480},
	}}
	settings, program, err := m.agentSettings(command, []string{"XDG_STATE_HOME=" + state}, dir)
	if err != nil {
		t.Fatalf("the launcher does not read the text of the role in its own view: %v", err)
	}
	if want := (agentrun.CallLimits{Tool: 2 * time.Minute, Wait: 4 * time.Minute, Model: 8 * time.Minute}); settings.Limits != want {
		t.Errorf("the limits of the calls are %+v, want %+v", settings.Limits, want)
	}
	if settings.Socket != filepath.Join(dir, agentSocketFile) {
		t.Errorf("the runner listens at %s, want the launcher's own path %s", settings.Socket, filepath.Join(dir, agentSocketFile))
	}
	command.Agent.RoleTextFile = generationDir(filepath.Join("/var/run/legion", RolePrivateDir), 8) + "/role.md"
	if _, _, err := m.agentSettings(command, []string{"XDG_STATE_HOME=" + state}, dir); err == nil {
		t.Error("a start whose text of the role lies outside this role's own files of this generation was taken")
	}
	environment := program.Command().Environment
	if socket := shimwire.EnvValue(environment, launcherwire.SocketVariable); socket != filepath.Join(role, agentSocketFile) {
		t.Errorf("the program is told the socket %s, want the path the role sees, %s", socket, filepath.Join(role, agentSocketFile))
	}
	if temporary := shimwire.EnvValue(environment, "CLAUDE_CODE_TMPDIR"); temporary != role {
		t.Errorf("the program's temporary directory is %s, want the path the role sees, %s", temporary, role)
	}
}

func TestTheOrderNamesTheProgram(t *testing.T) {
	t.Parallel()
	m, dir, state := agentManager(t), t.TempDir(), t.TempDir()
	role := filepath.Join(dir, "role.md")
	if err := os.WriteFile(role, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	homes := map[string]string{
		"claude-code": "CLAUDE_CONFIG_DIR=" + filepath.Join(state, "claude"),
		"codex":       "CODEX_HOME=" + filepath.Join(state, "codex"),
	}
	offered := newRig(t).hello.AgentPrograms
	if len(offered) != len(homes) {
		t.Errorf("the hello names the agent programs %q, and this test starts %d", offered, len(homes))
	}
	for _, name := range offered {
		home := homes[name]
		_, program, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Argv: []string{"/opt/" + name}, Agent: &shimwire.LauncherAgentOrder{
			Program: name, Role: "tester", RoleTextFile: role,
		}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state}, dir)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		command := program.Command()
		if command.Argv[0] != "/opt/"+name || !slices.Contains(command.Environment, home) {
			t.Errorf("%s starts with %+v", name, command)
		}
	}
	if _, _, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: "another", Role: "tester", RoleTextFile: role,
	}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state}, dir); err == nil || !strings.Contains(err.Error(), `"another"`) {
		t.Errorf("a program that the launcher does not know: %v, want an error that names it", err)
	}
}

func startedAgent(t *testing.T, argv ...string) (*manager, *child, *agentProcess) {
	t.Helper()
	m := agentManager(t)
	active := &child{generation: 1, unproven: make(chan struct{}), done: make(chan struct{}),
		agentSpawned: make(chan struct{}), runEnded: make(chan struct{})}
	host := &agentHost{m: m, generation: 1, active: active}
	process, err := host.Start(context.Background(), agentrun.Command{Argv: argv})
	if err != nil {
		t.Fatal(err)
	}
	running, ok := process.(*agentProcess)
	if !ok {
		t.Fatalf("the host started %T, want the launcher's own agent process", process)
	}
	return m, active, running
}

func TestTheRunnerSeesTheEndOfTheProgramsOutput(t *testing.T) {
	t.Parallel()
	_, _, running := startedAgent(t, "/bin/sh", "-c", "echo said; exit 0")
	read := make(chan string, 1)
	go func() {
		body, _ := io.ReadAll(running)
		read <- string(body)
	}()
	select {
	case said := <-read:
		if strings.TrimSpace(said) != "said" {
			t.Fatalf("the runner read %q from the program, want what it wrote", said)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the end of the program's output never reached the runner: the launcher holds a copy of the pipe open")
	}
}

func TestEndingTheAgentProgramEndsWhatItStarted(t *testing.T) {
	t.Parallel()
	m, active, running := startedAgent(t, "/bin/sh", "-c", "sleep 120 & exec sleep 120")
	group := active.pid
	if m.namespaced {
		t.Fatal("this case runs the launcher without namespaces")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := running.End(ctx); err != nil {
		t.Fatalf("end the agent program: %v", err)
	}
	if err := syscall.Kill(-group, 0); err == nil {
		t.Fatalf("processes of the agent program still run in group %d after End returned nil", group)
	}
	_ = running.Close()
}

func TestNoSignalOfTheLauncherReachesItsOwnGroup(t *testing.T) {
	t.Parallel()
	if err := signalGeneration(0, syscall.SIGTERM); err == nil {
		t.Fatal("signalGeneration(0) was allowed; in a pod process group 0 is the launcher's own")
	}
	if err := signalGeneration(syscall.Getpid(), 0); err != nil {
		t.Fatalf("signalGeneration of a real process group: %v; the refusal must hold only for pid 0", err)
	}
}

func TestAStopEndsTheRunsContext(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	signalled := make(chan int, 4)
	m.signal = func(pid int, sig syscall.Signal) error {
		signalled <- pid
		return signalGeneration(pid, sig)
	}
	life, endRun := context.WithCancel(context.Background())
	active := &child{generation: 1, endRun: endRun, unproven: make(chan struct{}), done: make(chan struct{})}
	go func() {
		<-life.Done()
		close(active.done)
	}()
	if err := m.endGeneration(active, 10*time.Second); err != nil {
		t.Fatalf("a stop of a run: %v", err)
	}
	if life.Err() == nil {
		t.Fatal("the stop left the run's context open, so the runner would go on until the grace ended")
	}
	select {
	case pid := <-signalled:
		t.Fatalf("the stop signalled pid %d, although the run has no process of its own", pid)
	default:
	}
}
