package launcher

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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
	m.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon) error {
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
	m.runAgent = func(_ context.Context, settings agentrun.Settings, _ agentrun.Program, _ agentrun.Host, _ agentrun.Daemon) error {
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

func TestAStopOfTheRoleEndsAProgramBesideTheAgent(t *testing.T) {
	t.Parallel()
	m := agentManager(t)
	kept := make(chan struct{})
	started := filepath.Join(t.TempDir(), "started")
	go func() {
		defer close(kept)
		m.keepBeside(context.Background(), roleCommand{Argv: []string{"/bin/sh", "-c", `: >"$0"; exec sleep 600`, started}, Env: os.Environ(), Generation: 7})
	}()
	if !untilFile(t, started) {
		t.Fatal("the program beside the agent did not start")
	}
	m.endRoleCommands(7)
	select {
	case <-kept:
	case <-time.After(waitBound(t)):
		t.Fatal("the program beside the agent runs on after the stop of the role")
	}
	m.keepBeside(context.Background(), roleCommand{Argv: []string{"/bin/false"}, Generation: 7})
}
