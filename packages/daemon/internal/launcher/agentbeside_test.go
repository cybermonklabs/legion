package launcher

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

func TestAProgramBesideTheAgentStartsAgainAndEndsWithTheRun(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	m.cfg.RolesDir = shortTempDir(t)
	seen := t.TempDir()
	command.Agent.Beside = [][]string{{"/bin/sh", "-c", `
		echo "$` + legionacp.SocketVariable + ` $` + agentSecretsKeyDirVariable + ` ${` + envoySessionVariable + `-none} $PWD" >>"$1/starts"
		date +%s%N >>"$1/times"
		sleep 600 &
		echo $! >>"$1/children"
		[ "$(wc -l <"$1/starts")" -gt 1 ] || exit 3
		: >"$1/settled"
		wait`, "beside", seen}}
	env = append(env, envoySessionVariable+"=ses-of-the-launcher", agentSecretsKeyDirVariable+"=/as/the/role/sees/it")
	socket := make(chan string, 1)
	m.runAgent = func(ctx context.Context, settings agentrun.Settings, _ agentrun.Program, host agentrun.Host, _ agentrun.Daemon) error {
		socket <- settings.Clients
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
	want := strings.Join([]string{<-socket, roleKeyDirOf(m.cfg, m.role), "none", command.Agent.Directory}, " ") + "\n"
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

func TestNothingJoinsAnAgentThatCouldOpenTheSocketItself(t *testing.T) {
	t.Parallel()
	m, command, env, dir, active := agentOrder(t)
	var said lockedBuffer
	m.stderr = &said
	command.Agent.Beside = [][]string{{"/bin/true"}}
	socket := make(chan string, 1)
	m.runAgent = func(_ context.Context, settings agentrun.Settings, _ agentrun.Program, _ agentrun.Host, _ agentrun.Daemon) error {
		socket <- settings.Clients
		return nil
	}
	if err := m.startAgentRun(t.Context(), command, env, dir, active, startMark{stopped: make(chan struct{})}); err == nil {
		t.Fatal("a run that started no program counts as started")
	}
	if path := <-socket; path != "" {
		t.Errorf("the clients of the agent join at %s, which the agent can open", path)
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
