package procgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
)

func TestStartFreshStartsAFreshChildOnlyAfterAGroupStartFailsWithEPERM(t *testing.T) {
	t.Parallel()
	refused := &os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.EPERM}
	group := func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
	with := func(set func(*syscall.SysProcAttr)) func() *syscall.SysProcAttr {
		return func() *syscall.SysProcAttr {
			attr := group()
			set(attr)
			return attr
		}
	}
	for _, tc := range []struct {
		name     string
		attr     func() *syscall.SysProcAttr
		err      error
		refusals int
		starts   int
		retries  int
		fails    bool
	}{
		{"a group start refused once", group, refused, 1, 2, 1, false},
		{"a group start refused twice", group, refused, 2, 3, 2, false},
		{"a group start refused every time", group, refused, 3, 3, 2, true},
		{"a session start refused once", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }, refused, 1, 2, 1, false},
		{"a group start into new namespaces, whose clone may be what refused", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID}
		}, refused, 1, 1, 0, true},
		{"a group start that unshares namespaces, which may be what refused", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Unshareflags: syscall.CLONE_NEWNS}
		}, refused, 1, 1, 0, true},
		{"a group start under other credentials", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: 1}}
		}, refused, 1, 1, 0, true},
		{"a start in the parent's group", func() *syscall.SysProcAttr { return nil }, refused, 1, 1, 0, true},
		{"a start whose attributes ask for no group", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }, refused, 1, 1, 0, true},
		{"a group start under another root", with(func(attr *syscall.SysProcAttr) { attr.Chroot = "/" }), refused, 1, 1, 0, true},
		{"a group start under ptrace", with(func(attr *syscall.SysProcAttr) { attr.Ptrace = true }), refused, 1, 1, 0, true},
		{"a group start that takes a controlling terminal", with(func(attr *syscall.SysProcAttr) { attr.Setctty = true }), refused, 1, 1, 0, true},
		{"a group start in the terminal's foreground", with(func(attr *syscall.SysProcAttr) { attr.Foreground = true }), refused, 1, 1, 0, true},
		{"a group start with ambient capabilities", with(func(attr *syscall.SysProcAttr) { attr.AmbientCaps = []uintptr{0} }), refused, 1, 1, 0, true},
		{"a group start with an empty but non-nil list of ambient capabilities, which Go skips", with(func(attr *syscall.SysProcAttr) { attr.AmbientCaps = []uintptr{} }), refused, 1, 2, 1, false},
		{"a group start that maps user IDs", with(func(attr *syscall.SysProcAttr) { attr.UidMappings = []syscall.SysProcIDMap{{Size: 1}} }), refused, 1, 1, 0, true},
		{"a group start that maps group IDs", with(func(attr *syscall.SysProcAttr) { attr.GidMappings = []syscall.SysProcIDMap{{Size: 1}} }), refused, 1, 1, 0, true},
		{"a group start with an empty but non-nil list of user ID maps, which Go still writes", with(func(attr *syscall.SysProcAttr) { attr.UidMappings = []syscall.SysProcIDMap{} }), refused, 1, 1, 0, true},
		{"a group start with an empty but non-nil list of group ID maps, which Go still writes", with(func(attr *syscall.SysProcAttr) { attr.GidMappings = []syscall.SysProcIDMap{} }), refused, 1, 1, 0, true},
		{"a group start into a cgroup", with(func(attr *syscall.SysProcAttr) { attr.UseCgroupFD = true }), refused, 1, 1, 0, true},
		{"a start that names a process group but asks for no group start, so Go joins none", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pgid: 1} }, refused, 1, 1, 0, true},
		{"a group start that failed otherwise", group, &os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.ENOENT}, 1, 1, 0, true},
		{"a start that joins an existing process group, which Linux refuses with EPERM when that group is gone or in another session", with(func(attr *syscall.SysProcAttr) { attr.Pgid = os.Getpid() }), refused, 1, 1, 0, true},
		{"a start that asks for a session and a group, which Linux refuses a session leader with EPERM", with(func(attr *syscall.SysProcAttr) { attr.Setsid = true }), refused, 1, 1, 0, true},
		{"a session start that names a process group, which Go joins only with Setpgid", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true, Pgid: 1} }, refused, 1, 2, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var built, started []*exec.Cmd
			var retries []string
			cmd, err := StartFresh(func() *exec.Cmd {
				cmd := exec.Command("/bin/true")
				cmd.SysProcAttr = tc.attr()
				built = append(built, cmd)
				return cmd
			}, func(cmd *exec.Cmd) error {
				started = append(started, cmd)
				if len(started) <= tc.refusals {
					return tc.err
				}
				return nil
			}, func(err error) { retries = append(retries, err.Error()) })
			if len(started) != tc.starts || len(built) != tc.starts {
				t.Fatalf("StartFresh built %d commands and started %d, want %d of each", len(built), len(started), tc.starts)
			}
			for i := 1; i < len(started); i++ {
				if started[i] == started[i-1] {
					t.Errorf("attempt %d started the command attempt %d did, want a fresh one", i+1, i)
				}
			}
			if cmd != started[len(started)-1] {
				t.Errorf("StartFresh returned a command other than the one it started last")
			}
			if len(retries) != tc.retries {
				t.Fatalf("StartFresh reported %d retries %q, want %d", len(retries), retries, tc.retries)
			}
			for i, line := range retries {
				want := fmt.Sprintf("%s on attempt %d of %d; starting a fresh child", GroupRefusal, i+1, FreshTries)
				if !strings.Contains(line, want) || !strings.Contains(line, "operation not permitted") ||
					!strings.Contains(line, "made a process group with the child's number in a session led from the child's PID namespace") {
					t.Errorf("retry %d said %q, want the start's error and %q", i+1, line, want)
				}
			}
			if !tc.fails {
				if err != nil {
					t.Errorf("StartFresh = %v, want the fresh child started", err)
				}
				return
			}
			if !errors.Is(err, tc.err.(*os.PathError).Err) {
				t.Errorf("StartFresh = %v, want the start's own error", err)
			}
			gaveUp := strings.Contains(fmt.Sprint(err), fmt.Sprintf("%s on attempt %d of %d, each from a fresh child", GroupRefusal, FreshTries, FreshTries))
			if gaveUp != (tc.starts == FreshTries) {
				t.Errorf("StartFresh = %v; it names the bound it spent: %v, want %v", err, gaveUp, tc.starts == FreshTries)
			}
		})
	}
}

func TestStartFreshStopsAtTheFirstErrorThatIsNoRefusal(t *testing.T) {
	t.Parallel()
	errs := []error{
		&os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.EPERM},
		&os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.ENOENT},
	}
	var started int
	var retries []string
	_, err := StartFresh(func() *exec.Cmd {
		cmd := exec.Command("/bin/true")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}, func(*exec.Cmd) error {
		started++
		return errs[min(started, len(errs))-1]
	}, func(err error) { retries = append(retries, err.Error()) })
	if started != 2 || len(retries) != 1 || !errors.Is(err, syscall.ENOENT) || strings.Contains(fmt.Sprint(err), GroupRefusal) {
		t.Errorf("a group start refused with EPERM and then failing with ENOENT made %d starts and the retries %q and returned %v, want 2 starts, 1 retry and the second start's own error", started, retries, err)
	}
}
