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
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
	settings, _, err := m.agentSettings(t.Context(), shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramClaudeCode, Role: "tester", RoleTextFile: filepath.Join(dir, "role.md"),
	}}, []string{"XDG_STATE_HOME=" + t.TempDir()}, dir, "", &agentHost{m: m})
	if err != nil {
		t.Fatalf("an agent whose roles directory lies behind a symlink of the image does not start: %v", err)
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
	}}
	settings, program, err := m.agentSettings(t.Context(), command, []string{"XDG_STATE_HOME=" + state}, dir, "", &agentHost{m: m})
	if err != nil {
		t.Fatalf("the launcher does not read the text of the role in its own view: %v", err)
	}
	if settings.Socket != filepath.Join(dir, agentSocketFile) {
		t.Errorf("the runner listens at %s, want the launcher's own path %s", settings.Socket, filepath.Join(dir, agentSocketFile))
	}
	command.Agent.RoleTextFile = generationDir(filepath.Join("/var/run/legion", RolePrivateDir), 8) + "/role.md"
	if _, _, err := m.agentSettings(t.Context(), command, []string{"XDG_STATE_HOME=" + state}, dir, "", &agentHost{m: m}); err == nil {
		t.Error("a start whose text of the role lies outside this role's own files of this generation was taken")
	}
	environment := program.Command().Environment
	if socket := shimwire.EnvValue(environment, launcherwire.SocketVariable); socket != filepath.Join(role, agentSocketFile) {
		t.Errorf("the program is told the socket %s, want the path the role sees, %s", socket, filepath.Join(role, agentSocketFile))
	}
	if temporary := shimwire.EnvValue(environment, "CLAUDE_CODE_TMPDIR"); temporary != role {
		t.Errorf("the program's temporary directory is %s, want the path the role sees, %s", temporary, role)
	}
	command.Agent.Program, command.Agent.RoleTextFile = shimwire.AgentProgramCodex, filepath.Join(role, "role.md")
	if _, program, err = m.agentSettings(t.Context(), command, []string{"XDG_STATE_HOME=" + state}, dir, "", &agentHost{m: m}); err != nil {
		t.Fatal(err)
	}
	if config := shimwire.EnvValue(program.Command().Environment, "CODEX_CONFIG"); !strings.Contains(config, `"model_instructions_file":"`+command.Agent.RoleTextFile+`"`) {
		t.Errorf("Codex is configured with %s, want the text of the role at the path the role sees, %s", config, command.Agent.RoleTextFile)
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
		"oh-my-pi":    "",
	}
	offered := newRig(t).hello.AgentPrograms
	if len(offered) != len(homes) {
		t.Errorf("the hello names the agent programs %q, and this test starts %d", offered, len(homes))
	}
	for _, name := range offered {
		home := homes[name]
		_, program, err := m.agentSettings(t.Context(), shimwire.LauncherStart{Generation: 7, Argv: []string{"/opt/" + name}, Agent: &shimwire.LauncherAgentOrder{
			Program: name, Role: "tester", RoleTextFile: role,
		}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}, dir, "postgres://unused", &agentHost{m: m})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		command := program.Command()
		if command.Argv[0] != "/opt/"+name || home != "" && !slices.Contains(command.Environment, home) || home == "" && !slices.Contains(command.Argv, role) {
			t.Errorf("%s starts with %+v", name, command)
		}
	}
	if _, _, err := m.agentSettings(t.Context(), shimwire.LauncherStart{Generation: 7, Agent: &shimwire.LauncherAgentOrder{
		Program: "another", Role: "tester", RoleTextFile: role,
	}}, []string{"HOME=" + state, "XDG_STATE_HOME=" + state}, dir, "", &agentHost{m: m}); err == nil || !strings.Contains(err.Error(), `"another"`) {
		t.Errorf("a program that the launcher does not know: %v, want an error that names it", err)
	}
}

func TestCodexGetsItsModelAndItsConversationFromTheOrder(t *testing.T) {
	t.Parallel()
	m, dir, state := agentManager(t), t.TempDir(), t.TempDir()
	role := filepath.Join(dir, "role.md")
	if err := os.WriteFile(role, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	rollout := filepath.Join("sessions", "2026", "12", "31", "rollout-2026-12-31T00-41-25-"+codexThread+".jsonl")
	old := filepath.Join(state, codexHomeDir, "claim", "1", rollout)
	write(t, old, "{}\n", time.Now())
	order := &shimwire.LauncherAgentOrder{
		Program: shimwire.AgentProgramCodex, Role: "tester", RoleTextFile: role, Conversation: codexThread,
		Model: "gpt-example", Effort: "xhigh", ModelGateway: &shimwire.LauncherModelGateway{URL: "https://models.example/v1", TokenFile: "/run/token"},
	}
	prepare := func(file string) (agentrun.Program, error) {
		order.ConversationFile = file
		_, program, err := m.agentSettings(t.Context(), shimwire.LauncherStart{Generation: 7, Argv: []string{"/opt/codex-acp"}, Agent: order},
			[]string{"HOME=" + state, "XDG_STATE_HOME=" + state}, dir, "", &agentHost{m: m})
		return program, err
	}
	for _, other := range []string{filepath.Join(t.TempDir(), rollout), filepath.Join(state+"-of-another-role", rollout), state + "/../other/" + rollout} {
		if _, err := prepare(other); err == nil || !strings.Contains(err.Error(), "is not in "+state) {
			t.Errorf("the start with the conversation file %s = %v, want its refusal: it is not in the state directory of the role", other, err)
		}
	}
	program, err := prepare(old)
	if err != nil {
		t.Fatal(err)
	}
	config := shimwire.EnvValue(program.Command().Environment, "CODEX_CONFIG")
	for _, want := range []string{`"model_instructions_file":"` + role + `"`, `"model":"gpt-example"`, `"model_reasoning_effort":"xhigh"`, `"base_url":"https://models.example/v1"`, `"/run/token"`} {
		if !strings.Contains(config, want) {
			t.Errorf("Codex is configured with %s, which lacks %s", config, want)
		}
	}
	if got := local(t, filepath.Join(state, codexHomeDir, rollout)); got != "{}\n" {
		t.Errorf("the home of Codex holds the conversation %q, want the one of the order's file", got)
	}
}

// A start that brought a Codex conversation from another home runs no agent while the conversation is not saved:
// a running agent registers, and then its claim names no copy on the disk. No program starts beside it either: it
// would run on without an agent. In this rig nothing can join an agent, which the launcher logs when it comes to
// the programs beside one.
func TestACodexStartThatCannotSaveTheConversationItBroughtRunsNoAgent(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	var said lockedBuffer
	m.stderr = &said
	state := shimwire.EnvValue(env, "XDG_STATE_HOME")
	old := filepath.Join(state, codexHomeDir, "claim", "1", "sessions", "2026", "12", "31", "rollout-2026-12-31T00-41-25-"+codexThread+".jsonl")
	write(t, old, "{}\n", time.Now())
	order := command.Agent
	order.Program, order.Conversation, order.ConversationFile = shimwire.AgentProgramCodex, codexThread, old
	order.ModelGateway = &shimwire.LauncherModelGateway{URL: "https://models.example/v1", TokenFile: "/run/token"}
	ran := false
	m.cfg.runAgent = func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon) error {
		ran = true
		return nil
	}
	err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})})
	if err == nil || !strings.Contains(err.Error(), "save the conversation that this start brought from "+old) || ran {
		t.Errorf("a start whose conversation no keeper saves: %v, and the agent ran: %t; want a refusal before the agent", err, ran)
	}
	if text := said.String(); strings.Contains(text, "none starts beside it") {
		t.Errorf("the refused start came to the programs beside the agent:\n%s", text)
	}
}

func TestACodexStartSavesTheConversationItBroughtBeforeItsAgentRuns(t *testing.T) {
	t.Parallel()
	r := newRunKeeperRig(t)
	const name = "sessions/2026/12/31/rollout-2026-12-31T00-41-25-" + codexThread + ".jsonl"
	home := filepath.Join(r.state, codexHomeDir)
	old := filepath.Join(home, "claim", "1", name)
	write(t, old, "{\"n\":1}\n", time.Now())
	m, command, env, dir, active := agentOrder(t)
	active.keeper = r.codexKeeper(codexThread, 1)
	order := command.Agent
	order.Program, order.Conversation, order.ConversationFile = shimwire.AgentProgramCodex, codexThread, old
	order.ModelGateway = &shimwire.LauncherModelGateway{URL: "https://models.example/v1", TokenFile: "/run/token"}
	saved := make(chan string, 1)
	m.cfg.runAgent = func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon) error {
		saved <- r.row(filepath.Join(home, name))
		return nil
	}
	if err := m.startAgentRun(t.Context(), command, append(env, "XDG_STATE_HOME="+r.state), dir, active, startMark{stopped: make(chan struct{})}); err != nil && len(saved) == 0 {
		t.Fatalf("the start: %v; the keeper logged %q", err, r.log.String())
	}
	if got := <-saved; strings.TrimSpace(got) != `{"n":1}` {
		t.Errorf("when the agent runs, the session database holds %q, want the conversation that the start brought", got)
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
		`{"type":"message","id":"205cda59","message":{"role":"user","content":[{"type":"text","text":"What is the role word?"}],"attribution":"user"}}` + "\n"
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
			m.cfg.runAgent = func(_ context.Context, _ agentrun.Settings, program agentrun.Program, _ agentrun.Host, _ agentrun.Daemon) error {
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
			shown, err := program.Shows(conversation, agentrun.Sought{ID: "205cda59"})
			if sessions != "" && (len(shown) != 1 || err != nil) {
				t.Errorf("the message is shown at %+v (%v), want one place", shown, err)
			}
			if sessions == "" && err == nil {
				t.Errorf("the launcher read the database by the URL that only the role can use: shown at %+v", shown)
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
