package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
	}}, []string{"XDG_STATE_HOME=" + t.TempDir()}, dir, "")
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
	settings, program, err := m.agentSettings(command, []string{"XDG_STATE_HOME=" + state}, dir, "")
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
	if _, _, err := m.agentSettings(command, []string{"XDG_STATE_HOME=" + state}, dir, ""); err == nil {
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

func TestASandboxOrderOpensItsACPSessionInTheTaskWorkingCopy(t *testing.T) {
	t.Parallel()
	m, order, env, dir, _ := agentOrder(t)
	m.namespaced = true
	m.cfg.roleFixedRoot = "/var/run/legion"
	const issue = "/state/workspaces/acme/widgets/acme-1"
	const worktree = "/state/workspaces/acme/widgets/acme-1.task-example"
	order.Agent.Directory = issue
	order.Agent.RoleTextFile = filepath.Join(m.roleDir(order.Generation, dir), "role.md")
	env = append(env, "LEGION_WORKSPACE="+issue, workspace.TaskWorktreeNameVariable+"=legion/ACME-1.task-example")
	_, program, err := m.agentSettings(order, env, dir, "")
	if err != nil {
		t.Fatal(err)
	}
	agent := &agentruntest.Agent{ConfigDir: agentConfig(order, env)}
	conn := agentruntest.Connect(t, agent)
	if _, err := program.Open(t.Context(), conn, ""); err != nil {
		t.Fatal(err)
	}
	for _, request := range agent.Requests() {
		if request.Method == "session/new" {
			var params struct{ Cwd string }
			if err := json.Unmarshal(request.Params, &params); err != nil {
				t.Fatal(err)
			}
			if params.Cwd != worktree {
				t.Fatalf("session/new working directory = %q, want %s", params.Cwd, worktree)
			}
			return
		}
	}
	t.Fatal("the backend got no session/new request")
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
		"oh-my-pi":    "",
	}
	offered := newRig(t).hello.AgentPrograms
	if len(offered) != len(homes) {
		t.Errorf("the hello names the agent programs %q, and this test starts %d", offered, len(homes))
	}
	for _, name := range offered {
		home := homes[name]
		_, program, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Argv: []string{"/opt/" + name}, Agent: &shimwire.LauncherAgentOrder{
			Program: name, Role: "tester", RoleTextFile: role,
		}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}, dir, "postgres://unused")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		command := program.Command()
		if command.Argv[0] != "/opt/"+name || home != "" && !slices.Contains(command.Environment, home) || home == "" && !slices.Contains(command.Argv, role) {
			t.Errorf("%s starts with %+v", name, command)
		}
	}
	if _, _, err := m.agentSettings(shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: "another", Role: "tester", RoleTextFile: role,
	}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state}, dir, ""); err == nil || !strings.Contains(err.Error(), `"another"`) {
		t.Errorf("a program that the launcher does not know: %v, want an error that names it", err)
	}
}

// The file that the role reads names the session database as the role sees it. The launcher reaches it by
// its own URL of the generation's proxy.
func TestLauncherReadsOhMyPisDatabase(t *testing.T) {
	t.Parallel()
	dsn, _ := testdb.DSNFile(t, "legion_launcher_ohmypi_test")
	ctx := context.Background()
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	const conversation = "01a2c60b-8715-702f-93ab-4bafffc372fb"
	content := `{"type":"session","version":3,"id":"` + conversation + `","timestamp":"2026-12-30T05:36:54.907Z","cwd":"/work"}` + "\n" +
		`{"type":"message","id":"205cda59","message":{"role":"user","content":[{"type":"text","text":"What is the role word?"}],"tag":"m-1","attribution":"user"}}` + "\n"
	if err := ompsessions.Replace(ctx, conn, "/home/legion/.omp/agent/sessions/--work--/2026-12-30T05-36-54-907Z_"+conversation+".jsonl", ompsessions.Absent, []byte(content), time.Now()); err != nil {
		t.Fatal(err)
	}
	role := filepath.Join(t.TempDir(), ompsessions.DSNFileName)
	seen := ompsessions.Endpoint{SocketDir: generationDir(filepath.Join("/var/run/legion", RolePrivateDir), 7), Database: "sessions", User: "legion"}
	if err := os.WriteFile(role, []byte(seen.AgentURL()), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, sessions := range map[string]string{"by its own URL": dsn, "by the role's URL": ""} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			command.Agent.Program = shimwire.AgentProgramOhMyPi
			env = append(env, "HOME="+t.TempDir(), ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+role)
			active.sessions = sessions
			programs := make(chan agentrun.Program, 1)
			m.cfg.runAgent = func(_ context.Context, _ agentrun.Settings, program agentrun.Program, _ agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
				programs <- program
				return nil
			}
			err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})})
			var program agentrun.Program
			select {
			case program = <-programs:
			default:
				t.Fatalf("the run gave the runner no program: %v", err)
			}
			shown, err := program.Shows(conversation, []string{"m-1"})
			if sessions != "" && (shown.ID != "m-1" || err != nil) {
				t.Errorf("the conversation shows %+v (%v), want m-1", shown, err)
			}
			if sessions == "" && err == nil {
				t.Errorf("the launcher read the database by the URL that only the role can use, and it shows %+v", shown)
			}
		})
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

// If this regresses, Oh My Pi is killed while it stores the last rows of its conversation, and the next start waits
// until its lease has expired.
func TestAProgramThatNeedsTimeToEndGetsIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends, takes time.Duration
		stored      bool
	}{
		"a program that needs the time":  {20 * time.Second, 300 * time.Millisecond, true},
		"a program that takes too long":  {300 * time.Millisecond, 20 * time.Second, false},
		"a program that gets none of it": {0, 300 * time.Millisecond, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stored := filepath.Join(t.TempDir(), "stored")
			script := fmt.Sprintf("trap 'sleep %g; echo all >%s; exit 0' INT; echo ready; while :; do sleep 0.05; done", tc.takes.Seconds(), stored)
			_, active, running := startedAgent(t, "/bin/sh", "-c", script)
			active.ends = tc.ends
			if line, err := bufio.NewReader(running).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("the program said %q, %v", line, err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			began := time.Now()
			if err := running.End(ctx); err != nil {
				t.Fatalf("end the agent program: %v", err)
			}
			if took := time.Since(began); took > 15*time.Second {
				t.Errorf("the end took %s, want it at the program's end or at its bound of %s", took, tc.ends)
			}
			if _, err := os.Stat(stored); (err == nil) != tc.stored {
				t.Errorf("the program stored its last rows = %t (%v), want %t", err == nil, err, tc.stored)
			}
			_ = running.Close()
		})
	}
}

func TestOnlyOhMyPiGetsTimeToEnd(t *testing.T) {
	t.Parallel()
	for program, want := range map[string]time.Duration{shimwire.AgentProgramOhMyPi: ompEnds, shimwire.AgentProgramClaudeCode: 0} {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			command.Agent.Program = program
			m.cfg.runAgent = func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon, agentrun.Dispatch) error {
				return nil
			}
			_ = m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})})
			if active.ends != want {
				t.Errorf("%s has %s to end, want %s", program, active.ends, want)
			}
		})
	}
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

// If this regresses, each stop by the daemon kills Oh My Pi while it still stores its conversation.
func TestAStopKillsOnlyAProgramThatNeedsNoTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		ends, grace time.Duration
		killed      bool
	}{
		"a program that needs its time":             {20 * time.Second, 10 * time.Second, false},
		"a program that needs none":                 {0, 10 * time.Second, true},
		"a stop that gives less than it would need": {20 * time.Second, time.Millisecond, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := agentManager(t)
			signals := make(chan syscall.Signal, 4)
			m.signal = func(_ int, sig syscall.Signal) error {
				signals <- sig
				return nil
			}
			self, err := os.FindProcess(os.Getpid())
			if err != nil {
				t.Fatal(err)
			}
			life, endRun := context.WithCancel(context.Background())
			active := &child{generation: 1, process: self, pid: os.Getpid(), ends: tc.ends, endRun: endRun,
				unproven: make(chan struct{}), done: make(chan struct{})}
			go func() {
				<-life.Done()
				time.Sleep(300 * time.Millisecond)
				close(active.done)
			}()
			if err := m.endGeneration(active, tc.grace); err != nil {
				t.Fatalf("a stop of a run: %v", err)
			}
			close(signals)
			killed := false
			for sig := range signals {
				killed = killed || sig == syscall.SIGKILL
			}
			if killed != tc.killed {
				t.Errorf("the stop killed the program = %t, want %t", killed, tc.killed)
			}
		})
	}
}
