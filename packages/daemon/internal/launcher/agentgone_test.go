package launcher

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

const conversationHolder = `(while :; do for f in "$XDG_STATE_HOME"/claude/projects/*/*.jsonl; do
if [ -e "$f" ]; then exec 3>>"$f"; exec sleep 600; fi; done; sleep 0.05; done) </dev/null >/dev/null 2>&1 &
exec "$@"`

// killedProcessesEnd is how long this test waits for the processes that the end of their namespace
// killed. In gVisor one took 2 ms; the process that holds the conversation would stay for 600 s.
const killedProcessesEnd = 10 * time.Second

type processKey struct {
	pid   int
	start uint64
}

func processesUnder(t *testing.T, root int) map[processKey]*memoryguard.Process {
	t.Helper()
	table, err := memoryguard.Scan("/proc")
	if err != nil {
		t.Fatal(err)
	}
	found := map[processKey]*memoryguard.Process{}
	for next := table.Children(root); len(next) > 0; {
		p := next[0]
		next = append(next[1:], table.Children(p.PID)...)
		found[processKey{p.PID, p.StartTime}] = p
	}
	return found
}

func stillAlive(t *testing.T, before map[processKey]*memoryguard.Process) []processKey {
	t.Helper()
	table, err := memoryguard.Scan("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var alive []processKey
	for key := range before {
		if p, ok := table.Get(key.pid); ok && p.StartTime == key.start {
			alive = append(alive, key)
		}
	}
	return alive
}

func holds(pid int, path string) bool {
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if held, err := os.Readlink(filepath.Join(dir, entry.Name())); err == nil && held == path {
			return true
		}
	}
	return false
}

func launcherUnder(t *testing.T, root int, self string) int {
	t.Helper()
	found := 0
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		for key, p := range processesUnder(t, root) {
			if p.Exe == self && !slices.Contains(p.Args, agentProgramArgument) {
				found = key.pid
				return true
			}
		}
		return false
	}) {
		t.Fatalf("no launcher of this rig runs under the process %d", root)
	}
	return found
}

func TestNothingOfAKilledLaunchersAgentIsAliveWhenTheNextRunnerRecovers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		beside bool
	}{
		{"the launcher is the first process of its container", false},
		{"control: another process is", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, unshare := namespaceRigWith(t, 2*time.Second, shimwire.LauncherHelloAck{AgentRuns: true}, tc.beside)
			a := &agentLive{conn: g.roleConn, log: g.stderr, private: g.private, roleView: g.private,
				state: t.TempDir(), work: t.TempDir(), self: ownExecutable(t)}
			order := a.order("tester", 7)
			order.Argv = append([]string{"/bin/sh", "-c", conversationHolder, "sh"}, order.Argv...)
			if result := a.conn.start(order); !result.OK {
				t.Fatalf("the start of the agent run: %q; the launcher's log:\n%s", result.Error, a.log.String())
			}
			conversation := a.conversation(t)
			if answer, ok := a.prompt(t, 7, conversation, agentruntest.Hold).(launcherwire.TurnStarted); !ok {
				t.Fatalf("the agent's socket answered %#v, want a started turn", answer)
			}
			files, err := filepath.Glob(filepath.Join(a.configDir(), "projects", "*", conversation+".jsonl"))
			if err != nil || len(files) != 1 {
				t.Fatalf("the conversation %s has the files %q (%v), want one", conversation, files, err)
			}
			launcher := launcherUnder(t, unshare, a.self)
			var agent map[processKey]*memoryguard.Process
			var holder processKey
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
				agent = processesUnder(t, launcher)
				for key := range agent {
					if holds(key.pid, files[0]) {
						holder = key
						return true
					}
				}
				return false
			}) {
				t.Fatalf("no process of the agent holds %s open, so the kill would show nothing; under the launcher %d: %v", files[0], launcher, agent)
			}
			if err := syscall.Kill(launcher, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if !tc.beside {
				<-g.result
				// When the first process of a PID namespace ends, the kernel kills every other process in it.
				// Linux reports that end only after they have ended. gVisor, the issue pods' default runtime
				// and the test Jobs', reports it at once, while a process it killed can still be ending its
				// threads (pkg/sentry/kernel/task_exit.go, exitChildrenLocked). So a process may end a little
				// later, and none may stay.
				var alive []processKey
				if !testwait.Holds(killedProcessesEnd, testwait.Poll, func() bool {
					alive = stillAlive(t, agent)
					return len(alive) == 0
				}) {
					t.Errorf("%d of the agent's %d processes are alive %s after the launcher's container ended: %v; the next runner would read a conversation that is still being written", len(alive), len(agent), killedProcessesEnd, alive)
				}
				return
			}
			testwait.Holds(waitBound(t), testwait.Poll, func() bool { return syscall.Kill(launcher, 0) != nil })
			if !holds(holder.pid, files[0]) {
				t.Error("the launcher was not the first process of its container, and what held the conversation is gone all the same: this test cannot tell what ends it")
			}
			g.cancel()
			<-g.result
		})
	}
}
