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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestAProgramBesideTheAgentStartsAgainAndEndsWithTheRun(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.RolesDir = shortTempDir(t)
	seen := t.TempDir()
	command.Agent.ProviderEnvDir = t.TempDir()
	if err := os.WriteFile(filepath.Join(command.Agent.ProviderEnvDir, "TEST_MODEL_KEY"), []byte("the-key-of-the-model"), 0o600); err != nil {
		t.Fatal(err)
	}
	active.login = NewAgentLogin(m, command)
	command.Agent.Beside = [][]string{{"/bin/sh", "-c", `
		echo "$AGENT_ACP_SOCKET $AGENT_SECRETS_KEY_DIR ${ENVOY_SESSION_ID-none} ${TEST_MODEL_KEY-none} $PWD $AGENT_ACP_STATE_DIR" >>"$1/starts"
		echo kept >>"$AGENT_ACP_STATE_DIR/own"
		date +%s%N >>"$1/times"
		sleep 600 &
		echo $! >>"$1/children"
		[ "$(wc -l <"$1/starts")" -gt 1 ] || exit 3
		: >"$1/settled"
		wait`, "beside", seen}}
	env = append(env, envoySessionVariable+"=ses-of-the-launcher", agentSecretsKeyDirVariable+"=/as/the/role/sees/it")
	agent := make(chan agentrun.Settings, 1)
	m.cfg.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
		agent <- settings
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 600"}})
		if err != nil {
			return err
		}
		<-ctx.Done()
		return process.End(context.Background())
	}
	ctx, end := context.WithCancel(t.Context())
	defer end()
	if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
		t.Fatal(err)
	}
	if !untilFile(t, filepath.Join(seen, "settled")) {
		t.Fatal("the program beside the agent did not start again after it ended")
	}
	starts, err := os.ReadFile(filepath.Join(seen, "starts"))
	if err != nil {
		t.Fatal(err)
	}
	settings := <-agent
	state := filepath.Join(shimwire.EnvValue(env, "XDG_STATE_HOME"), "agent", "beside")
	if own, err := os.ReadFile(filepath.Join(state, "own")); err != nil || string(own) != "kept\nkept\n" {
		t.Errorf("the programs' own directory holds %q (%v), want what both starts wrote", own, err)
	}
	if info, err := os.Stat(state); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the programs' own directory is %v (%v), want one that no other user opens", info, err)
	}
	if !slices.Contains(settings.Environment, "TEST_MODEL_KEY=the-key-of-the-model") {
		t.Error("the agent itself does not have the key of its model")
	}
	want := strings.Join([]string{settings.Clients, filepath.Join(m.cfg.RolesDir, ".broker-keys", "a"), "none", "none", command.Agent.Directory, state}, " ") + "\n"
	if string(starts) != want+want {
		t.Errorf("the program beside the agent saw\n%swant twice\n%s", starts, want)
	}

	times, err := os.ReadFile(filepath.Join(seen, "times"))
	if err != nil {
		t.Fatal(err)
	}
	first, second, _ := strings.Cut(strings.TrimSpace(string(times)), "\n")
	from, fromErr := strconv.ParseInt(first, 10, 64)
	to, toErr := strconv.ParseInt(second, 10, 64)
	if waited := time.Duration(to - from); errors.Join(fromErr, toErr) != nil || waited < 500*time.Millisecond {
		t.Errorf("the program beside the agent started again after %v, want a wait before it", waited)
	}

	end()
	<-active.runEnded
	children, err := os.ReadFile(filepath.Join(seen, "children"))
	if err != nil {
		t.Fatal(err)
	}
	limit := time.Now().Add(waitBound(t))
	for _, line := range strings.Fields(string(children)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Fatal(err)
		}
		for syscall.Kill(pid, 0) == nil {
			if time.Now().After(limit) {
				t.Fatalf("process %d of the program beside the agent outlived the run", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestBesideOutlivesTheRun(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		spawns bool
		script string
		passed bool
		atMost time.Duration
	}{
		"exits":       {spawns: true, script: `while [ ! -e "$1/returned" ]; do sleep 0.01; done; sleep 0.2; : >"$1/passed"`, passed: true, atMost: besideLeaves},
		"stays":       {spawns: true, script: `sleep 600; : >"$1/passed"`, atMost: agentEndBound},
		"no agent":    {script: `sleep 600; : >"$1/passed"`, atMost: besideLeaves},
		"starts once": {spawns: true, script: `echo $$ >>"$1/starts"; while [ ! -e "$1/returned" ]; do sleep 0.01; done; : >"$1/passed"; exit 3`, passed: true, atMost: besideLeaves},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			m.cfg.RolesDir = shortTempDir(t)
			seen := t.TempDir()
			command.Agent.Beside = [][]string{{"/bin/sh", "-c", ": >\"$1/runs\"; " + tc.script, "beside", seen}}
			returned := make(chan time.Time, 1)
			m.cfg.runAgent = func(ctx context.Context, _ agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
				if !untilFile(t, filepath.Join(seen, "runs")) {
					return errors.New("the program beside the agent did not start")
				}
				if tc.spawns {
					process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 600"}})
					if err != nil {
						return err
					}
					<-ctx.Done()
					if err := process.End(context.Background()); err != nil {
						return err
					}
				}
				returned <- time.Now()
				return errors.Join(os.WriteFile(filepath.Join(seen, "returned"), nil, 0o600), errors.New("the run is over"))
			}
			ctx, end := context.WithCancel(t.Context())
			defer end()
			if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); (err == nil) != tc.spawns {
				t.Fatalf("the start of the run: %v", err)
			}
			end()
			<-active.runEnded
			if took := time.Since(<-returned); took > tc.atMost {
				t.Errorf("the run ended %v after the runner returned, want at most %v", took, tc.atMost)
			}
			if _, err := os.Stat(filepath.Join(seen, "passed")); (err == nil) != tc.passed {
				t.Errorf("the program beside the agent finished its work: %v, want %v", err == nil, tc.passed)
			}
			if starts, err := os.ReadFile(filepath.Join(seen, "starts")); err == nil && strings.Count(string(starts), "\n") != 1 {
				t.Errorf("the program beside the agent started as %q, want once", starts)
			}
		})
	}
}

// emptySessions is a sessions database without a conversation, where the launcher reads those of Oh My Pi.
func emptySessions(t *testing.T) string {
	t.Helper()
	dsn := testdb.PlainDatabase(t, "legion_launcher_answer_test")
	conn, err := ompsessions.ConnectURL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(ompsessions.CreateTables(t.Context(), conn), conn.Close(t.Context())); err != nil {
		t.Fatal(err)
	}
	return dsn
}

func TestBesideGivesBackBeforeASuspend(t *testing.T) {
	t.Parallel()
	const runs = `while :; do sleep 0.02; done`
	for name, tc := range map[string]struct {
		script string
		limit  time.Duration
		want   string
	}{
		"has given back": {script: `trap 'exit 0' TERM; ` + runs},
		"could not":      {script: `trap 'exit 4' TERM; ` + runs, want: "ended with exit 4"},
		"is not ready":   {script: runs, want: "ended on"},
		"does not end":   {script: `trap '' TERM; ` + runs, limit: 500 * time.Millisecond, want: "context deadline exceeded"},
		"does not run":   {script: `exit 0`, want: errBesideEnded.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			m.cfg.RolesDir = shortTempDir(t)
			seen := t.TempDir()
			command.Agent.Beside = [][]string{{"/bin/sh", "-c", `
				[ -z "$AGENT_ACP_RESUMED" ] || { echo "$AGENT_ACP_RESUMED" >>"$1/resumed"; exec sleep 600; }
				echo >>"$1/starts"
				` + tc.script, "beside", seen}}
			m.cfg.runAgent = func(ctx context.Context, _ agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
				process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 600"}})
				if err != nil {
					return err
				}
				<-ctx.Done()
				return process.End(context.Background())
			}
			ctx, end := context.WithCancel(t.Context())
			defer end()
			if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
				t.Fatal(err)
			}
			if !untilFile(t, filepath.Join(seen, "starts")) {
				t.Fatal("the program beside the agent did not start")
			}
			time.Sleep(100 * time.Millisecond)

			m.mu.Lock()
			beside := active.beside
			m.mu.Unlock()
			limit := tc.limit
			if limit == 0 {
				limit = waitBound(t)
			}
			within, stop := context.WithTimeout(t.Context(), limit)
			defer stop()
			err := beside.release(within)
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the release: %v, want %q", err, tc.want)
			}
			if again := beside.release(within); (again == nil) != (err == nil) {
				t.Errorf("the same release asked for again: %v, want %v", again, err)
			}
			time.Sleep(1500 * time.Millisecond)
			if starts, err := os.ReadFile(filepath.Join(seen, "starts")); err != nil || len(starts) != 1 {
				t.Errorf("the program started %d times (%v), want once before the resume", len(starts), err)
			}

			beside.resume()
			beside.resume()
			if !untilFile(t, filepath.Join(seen, "resumed")) {
				t.Fatal("the program beside the agent did not start again")
			}
			time.Sleep(100 * time.Millisecond)
			if resumed, err := os.ReadFile(filepath.Join(seen, "resumed")); err != nil || string(resumed) != "1\n" {
				t.Errorf("the starts after the resume say %q (%v), want one that knows of it", resumed, err)
			}
			end()
			<-active.runEnded
			beside.resume()
			if err := beside.release(t.Context()); err == nil {
				t.Error("a release after the end of the agent says that everything is given back")
			}
		})
	}
	var none *besidePrograms
	if err := none.release(t.Context()); err != nil {
		t.Errorf("an agent without such a program: %v", err)
	}
	none.resume()
}

func TestTheFirstAnswerOfEachProgram(t *testing.T) {
	t.Parallel()
	for _, program := range agentPrograms {
		t.Run(program, func(t *testing.T) {
			t.Parallel()
			m, command, env, dir, active := agentOrder(t)
			m.cfg.RolesDir = shortTempDir(t)
			var said lockedBuffer
			m.stderr = &said
			command.Argv, command.Agent.Program = []string{ownExecutable(t), agentProgramArgument}, program
			if program == shimwire.AgentProgramOhMyPi {
				env = append(env, "HOME="+t.TempDir(), ompsessions.StorageVariable+"="+ompsessions.SQLStorage)
				active.sessions = emptySessions(t)
			}
			ctx, end := context.WithCancel(t.Context())
			defer end()
			if err := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})}); err != nil {
				t.Fatal(err)
			}
			conn, err := net.Dial("unix", m.clientsSocket())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if err := conn.SetDeadline(time.Now().Add(waitBound(t))); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":1}}` + "\n")); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(conn).ReadBytes('\n')
			if err != nil {
				t.Fatalf("no answer: %v; the launcher's log:\n%s", err, said.String())
			}
			var answer struct {
				Result struct {
					Meta struct {
						Steering struct{ Supported bool } `json:"steering"`
					} `json:"_meta"`
					Can struct {
						Meta map[string]legionacp.ExtensionSet `json:"_meta"`
					} `json:"agentCapabilities"`
				} `json:"result"`
			}
			if err := json.Unmarshal(line, &answer); err != nil {
				t.Fatal(err)
			}
			offered := answer.Result.Can.Meta[legionacp.KeyExtensions]
			if !answer.Result.Meta.Steering.Supported || !slices.Contains(offered.Methods, legionacp.MethodSteering) || !slices.Contains(offered.Prompt, legionacp.KeyDeliveryID) {
				t.Errorf("the first answer is %s, want that it offers messages during a turn", line)
			}
			end()
			<-active.runEnded
		})
	}
}

func TestNothingJoinsAnAgentThatCouldOpenTheSocketItself(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	var said lockedBuffer
	m.stderr = &said
	started := filepath.Join(t.TempDir(), "started")
	command.Agent.Beside = [][]string{{"/bin/sh", "-c", `: >"$0"`, started}}
	socket := make(chan string, 1)
	m.cfg.runAgent = func(_ context.Context, settings agentrun.Settings, _ agentrun.Program, _ agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
		socket <- settings.Clients
		time.Sleep(time.Second)
		return nil
	}
	if err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})}); err == nil {
		t.Fatal("a run that started no program counts as started")
	}
	if path := <-socket; path != "" {
		t.Errorf("the clients of the agent join at %s, which the agent can open", path)
	}
	if _, err := os.Stat(started); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a program started beside an agent that nothing can join (%v)", err)
	}
	if text := said.String(); !strings.Contains(text, "no other program can join this agent") {
		t.Errorf("the launcher's log does not say that nothing can join:\n%s", text)
	}
}

const joinClientsEnv = "LEGION_LAUNCHER_TEST_JOIN_CLIENTS"

func init() { mainHelpers[joinClientsEnv] = joinClients }

func joinClients() {
	said := "unreached"
	for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		conn, err := net.Dial("unix", os.Getenv(legionacp.SocketVariable))
		if err != nil {
			continue
		}
		said = "refused"
		if line, _ := bufio.NewReader(conn).ReadString('\n'); line == "admitted\n" {
			said = "admitted"
		}
		_ = conn.Close()
		break
	}
	file := os.Getenv(joinClientsEnv)
	text := strings.Join([]string{said, os.Getenv(besideSocketName), os.Getenv(agentSecretsKeyDirVariable)}, " ")
	if os.WriteFile(file+".part", []byte(text), 0o600) == nil {
		_ = os.Rename(file+".part", file)
	}
	time.Sleep(time.Hour)
}

func TestInAPaneOnlyTheProgramBesideTheAgentJoinsIt(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.PaneDispatch = noPaneLogin
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	joined := filepath.Join(t.TempDir(), "joined")
	command.Agent.Beside = [][]string{{self}}
	env = append(env, joinClientsEnv+"="+joined, agentSecretsKeyDirVariable+"=/the/key/of/the/pane")
	agent := make(chan agentrun.Settings, 1)
	m.cfg.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon, _ agentrun.Dispatch) error {
		agent <- settings
		if settings.Clients == "" || settings.Admit == nil {
			return fmt.Errorf("the clients join at %q, and the launcher checks them: %t", settings.Clients, settings.Admit != nil)
		}
		listener, err := net.Listen("unix", settings.Clients)
		if err != nil {
			return err
		}
		defer func() { _ = listener.Close() }()
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				if settings.Admit(conn) == nil {
					_, _ = io.WriteString(conn, "admitted\n")
				}
				_ = conn.Close()
			}
		}()
		process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec sleep 600"}})
		if err != nil {
			return err
		}
		<-ctx.Done()
		return process.End(context.Background())
	}
	ctx, end := context.WithCancel(t.Context())
	defer end()
	startErr := m.startAgentRun(ctx, command, env, dir, active, startMark{stopped: make(chan struct{})})
	settings := <-agent
	if startErr != nil {
		t.Fatal(startErr)
	}
	private, err := filepath.EvalSymlinks(m.private)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(private, agentClientsFile); settings.Clients != want {
		t.Errorf("the clients of the agent in a pane join at %s, want %s in the launcher's own directory", settings.Clients, want)
	}
	socket := filepath.Join(m.private, besideSocketFile)
	if !slices.Contains(settings.Environment, besideSocketName+"="+socket) {
		t.Errorf("the agent does not find Envoy's program at %s", socket)
	}
	if !untilFile(t, joined) {
		t.Fatal("the program beside the agent did not say whether it joined")
	}
	if said, err := os.ReadFile(joined); err != nil || string(said) != "admitted "+socket+" /the/key/of/the/pane" {
		t.Errorf("the program beside the agent says %q (%v), want that it joined, with the socket and the key of the pane", said, err)
	}
	conn, err := net.Dial("unix", settings.Clients)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(conn).ReadString('\n'); line != "" || !errors.Is(err, io.EOF) {
		t.Errorf("a process that the launcher did not start beside the agent reads %q (%v), want the close of a refusal", line, err)
	}
	end()
	<-active.runEnded
}

func TestAProcessThatGotTheNumberOfAProgramBesideTheAgentDoesNotJoin(t *testing.T) {
	t.Parallel()
	listener, err := net.Listen("unix", filepath.Join(shortTempDir(t), "c.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	self := os.Getpid()
	began, err := registry.ProcessStart(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, recorded string
		joins          bool
	}{
		{name: "the program that the launcher started", recorded: began, joins: true},
		{name: "a later process that the kernel gave the number of the program", recorded: began + "0"},
		{name: "a program whose start the launcher could not read", recorded: ""},
	} {
		b := &besidePrograms{joins: &joiners{processes: map[int]string{self: tc.recorded}}}
		client, err := net.Dial("unix", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		refused := b.admit(conn)
		_, _ = conn.Close(), client.Close()
		if (refused == nil) != tc.joins {
			t.Errorf("%s: the launcher answers %v, want that it joins: %t", tc.name, refused, tc.joins)
		}
	}
}

func TestInAPaneTheAgentFindsTheCommandsBesideEnvoysProgram(t *testing.T) {
	t.Parallel()
	m := &manager{cfg: Config{PaneDispatch: noPaneLogin, EnvoyProgram: "/opt/tools/envoy-agent"}, private: "/private"}
	beside := shimwire.LauncherStart{Agent: &shimwire.LauncherAgentOrder{Beside: [][]string{{"/opt/tools/envoy-agent"}}}}
	for _, tc := range []struct {
		name    string
		path    []string
		command shimwire.LauncherStart
		want    string
	}{
		{name: "a PATH without the directory", path: []string{"PATH=/usr/bin:/bin"}, command: beside, want: "/usr/bin:/bin:/opt/tools"},
		{name: "a PATH that has it already", path: []string{"PATH=/opt/tools/:/usr/bin"}, command: beside, want: "/opt/tools/:/usr/bin"},
		{name: "no PATH", command: beside, want: "/opt/tools"},
		{name: "no program beside the agent", path: []string{"PATH=/usr/bin"}, command: shimwire.LauncherStart{Agent: &shimwire.LauncherAgentOrder{}}, want: "/usr/bin"},
	} {
		env := m.paneBesideEnvironment(append([]string{"HOME=/home/a"}, tc.path...), tc.command)
		if got := shimwire.EnvValue(env, "PATH"); got != tc.want {
			t.Errorf("%s: the agent's PATH is %q, want %q", tc.name, got, tc.want)
		}
		if n := len(slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return !strings.HasPrefix(entry, "PATH=") })); n > 1 {
			t.Errorf("%s: the agent's environment has %d lines of PATH: %q", tc.name, n, env)
		}
	}
}
