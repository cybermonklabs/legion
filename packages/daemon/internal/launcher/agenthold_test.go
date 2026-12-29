package launcher

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const agentHoldHelperEnv = "LEGION_LAUNCHER_AGENT_HOLD_HELPER"

// TestAMicroVMRunHoldsTheRolesUserNamespaceBeforeItIsTheLaunchersChild covers F7. The hold is a
// package variable, so the case runs in a process of its own.
func TestAMicroVMRunHoldsTheRolesUserNamespaceBeforeItIsTheLaunchersChild(t *testing.T) {
	t.Parallel()
	self := ownExecutable(t)
	for _, held := range []string{"the hold holds", "control: the hold fails"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			helper := exec.Command(self, reentry(t, "TestAgentHoldHelper")...)
			helper.Env = append(os.Environ(), agentHoldHelperEnv+"="+held)
			if output, err := helper.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, output)
			}
		})
	}
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestAgentHoldHelper(t *testing.T) {
	plan := os.Getenv(agentHoldHelperEnv)
	if plan == "" {
		return
	}
	started := filepath.Join(t.TempDir(), "started")
	out := &lockedBuffer{}
	m := &manager{role: "tester", namespaced: true, private: t.TempDir(), guard: &pidGuard{},
		log: &roleLog{stdout: out, stderr: out}, requests: map[string]request{},
		cfg: Config{RolesDir: t.TempDir(), MicroVM: true, StopGrace: time.Second,
			roleInitLaunch: func(RoleInitConfig) ([]string, []string, error) {
				return []string{"/bin/sh", "-c", "echo $$ > " + started + ".new; mv " + started + ".new " + started + "; exec /bin/sleep 600"}, nil, nil
			}}}
	_, m.stderr = m.log.writers("tester")
	open := holdRoleNamespace
	t.Cleanup(func() { holdRoleNamespace = open })
	var asked atomic.Int64
	holdRoleNamespace = func(roleInit int) (*os.File, error) {
		asked.Store(int64(roleInit))
		if strings.HasPrefix(plan, "control") {
			return nil, syscall.EMFILE
		}
		return os.Open(os.DevNull)
	}
	active := &child{generation: 3, unproven: make(chan struct{}), done: make(chan struct{}),
		agentStarted: make(chan struct{}), agentSpawned: make(chan struct{}), runEnded: make(chan struct{})}
	host := &agentHost{m: m, generation: 3, active: active}
	ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
	defer cancel()
	process, err := host.Start(ctx, agentrun.Command{Argv: []string{"/bin/sh", "-c", "exec /bin/sleep 600"}})
	if strings.HasPrefix(plan, "control") {
		if err == nil {
			_, _ = process.End(ctx), process.Close()
			t.Fatal("the run started although the launcher does not hold the user namespace of the role, which is the only handle by which it reaches every process of the role")
		}
		if !strings.Contains(err.Error(), "hold role-init's user namespace") {
			t.Fatalf("the refusal is %v, want the one of the hold the launcher could not take", err)
		}
		return
	}
	if err != nil {
		t.Fatalf("start the run: %v\n%s", err, out.String())
	}
	defer func() {
		end, done := context.WithTimeout(context.Background(), waitBound(t))
		defer done()
		_, _ = process.End(end), process.Close()
	}()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return awaitPath(started, nil, time.Now().Add(time.Second)) }) {
		t.Fatal("role-init's stand-in never said which process it is")
	}
	raw, err := os.ReadFile(started)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	user, child := active.user, m.child
	m.mu.Unlock()
	switch {
	case user == nil:
		t.Error("the run started and the launcher holds no user namespace of the role: End and every sweep would report the run over while processes of the role still run")
	case asked.Load() != int64(pid):
		t.Errorf("the launcher held the user namespace of process %d, want role-init, %d", asked.Load(), pid)
	case child != active:
		t.Error("the run is not the manager's child when Start returns, so a stop that comes now reaches nothing")
	}
}

// TestTheGuardKnowsTheAdapterBeforeTheFirstConversationOpens covers F3 with F12: the start is
// answered when the program runs, and from that moment the memory guard must know the adapter as the
// agent of the role. Nothing of the conversation has been said yet.
func TestTheGuardKnowsTheAdapterBeforeTheFirstConversationOpens(t *testing.T) {
	t.Parallel()
	m, active, running := startedAgent(t, "/bin/sh", "-c", "exec sleep 60")
	m.role = "tester"
	defer func() {
		end, done := context.WithTimeout(context.Background(), 20*time.Second)
		defer done()
		_, _ = running.End(end), running.Close()
	}()
	m.mu.Lock()
	child, opened, run := m.child, active.agentOpened, active.agentRun
	m.mu.Unlock()
	switch {
	case child != active:
		t.Fatal("the program runs and the manager has no child of the run, so the guard has nothing to read it from")
	case opened || run != nil:
		t.Fatal("this case needs a run whose first conversation has not opened yet")
	}
	beside := startSleepBeside(t)
	table, err := memoryguard.Scan("/proc")
	if err != nil {
		t.Fatal(err)
	}
	classes := newPodClassifier(t.TempDir(), []*manager{m}, &pidGuard{}, os.Getpid()).classify(table)
	want := memoryguard.Class{Role: "tester", Protected: true, Session: true}
	if got := classes[active.pid]; got != want {
		t.Errorf("the adapter (pid %d) is %+v before its conversation opened, want %+v: the guard would end the agent of the role", active.pid, got, want)
	}
	if got := classes[beside]; got == want {
		t.Errorf("a process of this test that belongs to no run (pid %d) is %+v as well, so this case cannot tell the adapter from anything else", beside, got)
	}
}

// startSleepBeside starts a process that belongs to no run of the launcher, as the control of a
// classification.
func startSleepBeside(t *testing.T) int {
	t.Helper()
	m := agentManager(t)
	process, err := m.command(shimwire.LauncherStart{Generation: 99, Argv: []string{"/bin/sh", "-c", "exec sleep 60"}}, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	if err := process.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.cmd.Process.Kill()
		_, _ = process.cmd.Process.Wait()
	})
	return process.cmd.Process.Pid
}
