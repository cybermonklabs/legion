package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestACommandOfTheRoleLeavesNoProcessOfItsOwnBehind covers F9. Without namespaces a command of the
// role runs in a process group of its own, and nothing but this end reaches what it started: after
// Run returns, the launcher holds no handle on them and a later stop finds no command to cancel.
func TestACommandOfTheRoleLeavesNoProcessOfItsOwnBehind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  string
	}{
		{"the command ends well", "exit 0"},
		{"the command fails", "exit 3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := commandManager(t)
			marker := filepath.Join(t.TempDir(), "child")
			script := "sleep 600 </dev/null >/dev/null 2>&1 & echo $! > " + marker + ".new; mv " + marker + ".new " + marker + "; " + tc.end
			ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
			defer cancel()
			err := m.Run(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", script}})
			switch exit, ended := commandEnded(err); {
			case tc.end == "exit 0" && err != nil:
				t.Fatalf("a command of the role: %v", err)
			case tc.end != "exit 0" && (!ended || exit.Code != 3):
				t.Fatalf("a command that failed returned %v, want the exit 3 it ended with", err)
			}
			body, err := os.ReadFile(marker)
			if err != nil {
				t.Fatal(err)
			}
			pid := readPID(t, body)
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return syscall.Kill(pid, 0) != nil }) {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("the command ended and the process %d it started still runs", pid)
			}
			// The control: the same background process, started beside the launcher, is alive at
			// the same moment, so this case can tell a process that lives from one that is gone.
			beside := exec.Command("/bin/sh", "-c", "exec sleep 600")
			beside.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := beside.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = beside.Process.Kill()
				_ = beside.Wait()
			})
			if err := syscall.Kill(beside.Process.Pid, 0); err != nil {
				t.Errorf("the control process %d is gone as well (%v), so nothing of this case can fail", beside.Process.Pid, err)
			}
		})
	}
}

// TestEachCommandOfTheRoleTakesItsOwnHomeWithIt covers F10 in the order the reader named: two
// commands end together, each reads the holds before either has let its own go, and neither removes
// anything. The home of each command goes with that command, and the directory they stand in goes
// with the last of them.
func TestEachCommandOfTheRoleTakesItsOwnHomeWithIt(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	m.cfg.RolesDir = t.TempDir()
	commands := filepath.Join(m.cfg.RolesDir, RoleHomesDir, m.role, roleCommandsDir)
	first, err := m.commandHome()
	if err != nil {
		t.Fatal(err)
	}
	second, err := m.commandHome()
	if err != nil {
		t.Fatal(err)
	}
	if first == second || !strings.HasPrefix(first, commands) || !strings.HasPrefix(second, commands) {
		t.Fatalf("two commands of the role run in %s and %s, want two directories of their own under %s", first, second, commands)
	}
	for _, home := range []string{first, second} {
		if err := os.WriteFile(filepath.Join(home, "left"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	held := m.holdRoleCommand(1, func() {})
	alongside := m.holdRoleCommand(1, func() {})
	// The first command ends while the second still runs.
	m.clearCommandHome(first)
	m.releaseRoleCommand(held)
	m.clearCommandHomes()
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the home of the command that ended is still there (%v)", err)
	}
	if _, err := os.Stat(second); err != nil {
		t.Errorf("the home of the command that still runs is gone: %v", err)
	}
	if _, err := os.Stat(commands); err != nil {
		t.Errorf("the directory the role's commands run under is gone while one of them still runs: %v", err)
	}
	// The second ends too.
	m.clearCommandHome(second)
	m.releaseRoleCommand(alongside)
	m.clearCommandHomes()
	if _, err := os.Stat(commands); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("both commands of the role ended and the directory they ran under is still there (%v)", err)
	}
}

// TestTheEndOfAGenerationWaitsForTheCommandsThatRanBesideIt covers F11. Nothing may say that a
// generation is over while a command that ran beside it still runs: a stop would read no child and
// the next generation could start, and the old wait would then cancel the new generation's commands.
func TestTheEndOfAGenerationWaitsForTheCommandsThatRanBesideIt(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	m.private = t.TempDir()
	cancelled := make(chan struct{}, 1)
	hold := m.holdRoleCommand(7, func() { cancelled <- struct{}{} })
	later := m.holdRoleCommand(8, func() { t.Error("the end of generation 7 ended a command of generation 8") })
	defer m.releaseRoleCommand(later)
	cmd := exec.Command("/bin/true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	active := &child{generation: 7, pid: cmd.Process.Pid, process: cmd.Process, dir: t.TempDir(),
		unproven: make(chan struct{}), done: make(chan struct{})}
	m.mu.Lock()
	m.child = active
	m.mu.Unlock()
	waited := make(chan struct{})
	go func() {
		m.wait(cmd, active)
		close(waited)
	}()
	testwait.Receive(t, "the end of the command that ran beside generation 7", cancelled)
	select {
	case <-active.done:
		t.Error("generation 7 was over before the command beside it had ended")
	case <-time.After(200 * time.Millisecond):
	}
	m.mu.Lock()
	child, exit := m.child, m.lastExit
	m.mu.Unlock()
	if child != active || exit != nil {
		t.Errorf("the launcher's child is %v and its last exit %v while a command of generation 7 still runs, want the generation still running", child, exit)
	}
	m.releaseRoleCommand(hold)
	testwait.Receive(t, "the end of generation 7 after its command ended", active.done)
	testwait.Receive(t, "the wait of generation 7", waited)
}
