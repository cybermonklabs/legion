package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
			control := filepath.Join(t.TempDir(), "child")
			beside := exec.Command("/bin/sh", "-c", "sleep 600 </dev/null >/dev/null 2>&1 & echo $! > "+
				control+".new; mv "+control+".new "+control+"; "+tc.end)
			beside.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := beside.Start(); err != nil {
				t.Fatal(err)
			}
			_ = beside.Wait()
			body, err = os.ReadFile(control)
			if err != nil {
				t.Fatal(err)
			}
			left := readPID(t, body)
			t.Cleanup(func() {
				if err := syscall.Kill(left, syscall.SIGKILL); err != nil {
					t.Errorf("kill the process %d that the control command left: %v", left, err)
				}
			})
			if err := syscall.Kill(left, 0); err != nil {
				t.Errorf("the control command ended and the process %d it started is gone as well (%v), so nothing of this case can fail", left, err)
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
	held, err := m.holdRoleCommand(1, func() {})
	if err != nil {
		t.Fatal(err)
	}
	alongside, err := m.holdRoleCommand(1, func() {})
	if err != nil {
		t.Fatal(err)
	}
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
	starting, err := m.holdRoleCommand(1, func() {})
	if err != nil {
		t.Fatal(err)
	}
	m.clearCommandHome(second)
	m.releaseRoleCommand(alongside)
	m.clearCommandHomes()
	third, err := m.commandHome()
	if err != nil {
		t.Fatalf("the home of a command that started while another ended: %v", err)
	}
	if _, err := os.Stat(third); err != nil {
		t.Errorf("the home of the command that started is gone: %v", err)
	}
	m.clearCommandHome(third)
	m.releaseRoleCommand(starting)
	m.clearCommandHomes()
	if _, err := os.Stat(commands); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("every command of the role ended and the directory they ran under is still there (%v)", err)
	}
}

// TestACommandHoldsTheGenerationItWasStartedFor covers F11: the generation a command of the role
// holds is the one it belongs to, also while no program of that generation runs, which is where the
// runner starts the commands that install the role's skills.
func TestACommandHoldsTheGenerationItWasStartedFor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		holds uint64
		ends  bool
	}{
		{"the generation the command was started for", 7, true},
		{"another generation", 6, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			m := commandManager(t)
			m.lastExit = &shimwire.LauncherExit{Generation: 6}
			ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
			defer cancel()
			ran := make(chan error, 1)
			go func() {
				ran <- m.Run(ctx, roleCommand{Argv: []string{"/bin/sh", "-c", "sleep 600"}, Generation: tc.holds})
			}()
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return m.holdsCommands() == 1 }) {
				t.Fatal("no command of the role holds a generation")
			}
			go m.endRoleCommands(7)
			select {
			case err := <-ran:
				if !tc.ends {
					t.Fatalf("the end of generation 7 ended a command of generation %d: %v", tc.holds, err)
				}
				if !errors.Is(err, context.Canceled) {
					t.Errorf("the command of generation 7 ended with %v, want the end of its generation", err)
				}
			case <-time.After(500 * time.Millisecond):
				if tc.ends {
					t.Fatal("the end of generation 7 left the command it started running")
				}
				cancel()
				if err := <-ran; !errors.Is(err, context.Canceled) {
					t.Errorf("the command of generation %d ended with %v, want the end of the test's own context", tc.holds, err)
				}
			}
		})
	}
}

// TestTheLoginOfARunHoldsItsOwnGeneration covers F11 where the login starts: its keygen runs before
// the program of the run, so the manager sees no child of that generation, and the end of the
// generation before it must not refuse the command.
func TestTheLoginOfARunHoldsItsOwnGeneration(t *testing.T) {
	t.Parallel()
	r := newLoginRig(t)
	m := r.commands.m
	m.mu.Lock()
	m.child, m.lastExit = nil, &shimwire.LauncherExit{Generation: 8}
	m.mu.Unlock()
	m.endRoleCommands(8)
	if _, err := r.login.Open(t.Context(), r.env); err != nil {
		t.Fatalf("the login of generation 9 after the end of generation 8: %v", err)
	}
	if err := m.Run(t.Context(), roleCommand{Argv: []string{"/bin/true"}, Generation: 8}); !errors.Is(err, errCommandsEnded) {
		t.Errorf("a command of generation 8 returned %v, want %v", err, errCommandsEnded)
	}
}

func TestAStopTellsOfACommandWhoseProcessesItCouldNotEnd(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ ended, want error }{
		"the stop ended it":        {errors.New("signal: killed"), context.Canceled},
		"a process of it is there": {fmt.Errorf("%w: end what it left", errCommandLeft), errCommandLeft},
	} {
		ctx, stop := context.WithCancel(context.Background())
		stop()
		killed := make(chan struct{})
		err := commandManager(t).awaitRoleCommand(ctx, roleCommand{Argv: []string{"build"}}, func() error {
			<-killed
			return tc.ended
		}, func() { close(killed) })
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: the command ended with %v, want %v", name, err, tc.want)
		}
	}
}

// TestNoCommandStartsForAGenerationWhoseCommandsHaveEnded covers F11: the end of a generation's
// commands returns when nothing of them runs, so a command that asks afterwards is refused. A
// command of another generation is not.
func TestNoCommandStartsForAGenerationWhoseCommandsHaveEnded(t *testing.T) {
	t.Parallel()
	m := commandManager(t)
	m.endRoleCommands(7)
	ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
	defer cancel()
	if err := m.Run(ctx, roleCommand{Argv: []string{"/bin/true"}, Generation: 7}); !errors.Is(err, errCommandsEnded) {
		t.Errorf("a command of a generation whose commands ended returned %v, want %v", err, errCommandsEnded)
	}
	if err := m.Run(ctx, roleCommand{Argv: []string{"/bin/true"}, Generation: 8}); err != nil {
		t.Errorf("a command of generation 8 returned %v, want it to run", err)
	}
	m.endRoleCommands(0)
	if err := m.Run(ctx, roleCommand{Argv: []string{"/bin/true"}, Generation: 8}); !errors.Is(err, errCommandsEnded) {
		t.Errorf("a command of generation 8 after the container's stop returned %v, want %v", err, errCommandsEnded)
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
	hold, err := m.holdRoleCommand(7, func() { cancelled <- struct{}{} })
	if err != nil {
		t.Fatal(err)
	}
	later, err := m.holdRoleCommand(8, func() { t.Error("the end of generation 7 ended a command of generation 8") })
	if err != nil {
		t.Fatal(err)
	}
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

func TestACommandThatIsLeftIsToldBesideAHoldThatFailed(t *testing.T) {
	t.Parallel()
	unheld, left := errors.New("no hold"), fmt.Errorf("%w: build", errCommandLeft)
	if err := endOfUnheld(unheld, left); !errors.Is(err, unheld) || !errors.Is(err, errCommandLeft) {
		t.Errorf("a command that is left, without a hold: %v, want both errors", err)
	}
	if err := endOfUnheld(unheld, context.Canceled); err != unheld {
		t.Errorf("a command that ended, without a hold: %v, want %v", err, unheld)
	}
	for _, ended := range []error{nil, left, context.Canceled} {
		if err := endOfUnheld(nil, ended); err != ended {
			t.Errorf("a held command that ended with %v: %v", ended, err)
		}
	}
}
