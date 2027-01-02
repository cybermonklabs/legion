package procgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
)

const freshContractTries = 3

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
		name      string
		attr      func() *syscall.SysProcAttr
		err       error
		refusals  int
		starts    int
		retries   int
		fails     bool
		exhausted bool
	}{
		{"a group start refused once", group, refused, 1, 2, 1, false, false},
		{"a group start that succeeds on the last attempt", group, refused, freshTries - 1, freshTries, freshTries - 1, false, false},
		{"a group start refused every time", group, refused, freshContractTries + 2, freshContractTries, freshContractTries - 1, true, true},
		{"a session start, which asks for more than a group", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }, refused, 1, 1, 0, true, false},
		{"a group start into new namespaces, whose clone may be what refused", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Cloneflags: syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID}
		}, refused, 1, 1, 0, true, false},
		{"a group start that unshares namespaces, which may be what refused", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Unshareflags: syscall.CLONE_NEWNS}
		}, refused, 1, 1, 0, true, false},
		{"a group start under other credentials", func() *syscall.SysProcAttr {
			return &syscall.SysProcAttr{Setpgid: true, Credential: &syscall.Credential{Uid: 1}}
		}, refused, 1, 1, 0, true, false},
		{"a start in the parent's group", func() *syscall.SysProcAttr { return nil }, refused, 1, 1, 0, true, false},
		{"a start whose attributes ask for no group", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }, refused, 1, 1, 0, true, false},
		{"a group start under another root", with(func(attr *syscall.SysProcAttr) { attr.Chroot = "/" }), refused, 1, 1, 0, true, false},
		{"a group start under ptrace", with(func(attr *syscall.SysProcAttr) { attr.Ptrace = true }), refused, 1, 1, 0, true, false},
		{"a group start that takes a controlling terminal", with(func(attr *syscall.SysProcAttr) { attr.Setctty = true }), refused, 1, 1, 0, true, false},
		{"a group start in the terminal's foreground", with(func(attr *syscall.SysProcAttr) { attr.Foreground = true }), refused, 1, 1, 0, true, false},
		{"a group start that detaches the controlling terminal", with(func(attr *syscall.SysProcAttr) { attr.Noctty = true }), refused, 1, 1, 0, true, false},
		{"a group start with a parent death signal", with(func(attr *syscall.SysProcAttr) { attr.Pdeathsig = syscall.SIGKILL }), refused, 1, 1, 0, true, false},
		{"a group start with ambient capabilities", with(func(attr *syscall.SysProcAttr) { attr.AmbientCaps = []uintptr{0} }), refused, 1, 1, 0, true, false},
		{"a group start with an empty but non-nil list of ambient capabilities", with(func(attr *syscall.SysProcAttr) { attr.AmbientCaps = []uintptr{} }), refused, 1, 1, 0, true, false},
		{"a group start that maps user IDs", with(func(attr *syscall.SysProcAttr) { attr.UidMappings = []syscall.SysProcIDMap{{Size: 1}} }), refused, 1, 1, 0, true, false},
		{"a group start that maps group IDs", with(func(attr *syscall.SysProcAttr) { attr.GidMappings = []syscall.SysProcIDMap{{Size: 1}} }), refused, 1, 1, 0, true, false},
		{"a group start with an empty but non-nil list of user ID maps, which Go still writes", with(func(attr *syscall.SysProcAttr) { attr.UidMappings = []syscall.SysProcIDMap{} }), refused, 1, 1, 0, true, false},
		{"a group start with an empty but non-nil list of group ID maps, which Go still writes", with(func(attr *syscall.SysProcAttr) { attr.GidMappings = []syscall.SysProcIDMap{} }), refused, 1, 1, 0, true, false},
		{"a group start into a cgroup", with(func(attr *syscall.SysProcAttr) { attr.UseCgroupFD = true }), refused, 1, 1, 0, true, false},
		{"a start that names a process group but asks for no group start, so Go joins none", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pgid: 1} }, refused, 1, 1, 0, true, false},
		{"a group start that failed otherwise", group, &os.PathError{Op: "fork/exec", Path: "/bin/true", Err: syscall.ENOENT}, 1, 1, 0, true, false},
		{"a start that joins an existing process group, which Linux refuses with EPERM when that group is gone or in another session", with(func(attr *syscall.SysProcAttr) { attr.Pgid = os.Getpid() }), refused, 1, 1, 0, true, false},
		{"a start that asks for a session and a group, which Linux refuses a session leader with EPERM", with(func(attr *syscall.SysProcAttr) { attr.Setsid = true }), refused, 1, 1, 0, true, false},
		{"a session start that names a process group", func() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true, Pgid: 1} }, refused, 1, 1, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var built, started, finished []*exec.Cmd
			var retries []error
			cmd, done, err := StartFresh(func() *exec.Cmd {
				cmd := exec.Command("/bin/true")
				cmd.SysProcAttr = tc.attr()
				built = append(built, cmd)
				return cmd
			}, func(cmd *exec.Cmd) (func(), error) {
				started = append(started, cmd)
				finish := func() { finished = append(finished, cmd) }
				if len(started) <= tc.refusals {
					return finish, tc.err
				}
				return finish, nil
			}, func(err error) { retries = append(retries, err) })
			if len(started) != tc.starts || len(built) != tc.starts {
				t.Fatalf("StartFresh built %d commands and started %d, want %d of each", len(built), len(started), tc.starts)
			}
			for i := range started {
				if started[i] != built[i] || slices.Contains(started[:i], started[i]) {
					t.Errorf("attempt %d started a command other than the one built for it, or one an earlier attempt started; want a fresh one", i+1)
				}
			}
			if cmd != started[len(started)-1] {
				t.Errorf("StartFresh returned a command other than the one it started last")
			}
			if len(retries) != tc.retries {
				t.Fatalf("StartFresh reported %d retries %q, want %d", len(retries), retries, tc.retries)
			}
			for i, retry := range retries {
				want := groupRefusal + "; " + fmt.Sprintf(retrySuffix, i+1, freshTries)
				if !errors.Is(retry, tc.err) || !strings.HasSuffix(retry.Error(), want) {
					t.Errorf("retry %d = %v, want an error wrapping %v and ending in %q", i+1, retry, tc.err, want)
				}
			}
			if !tc.fails {
				if err != nil {
					t.Errorf("StartFresh = %v, want the fresh child started", err)
				}
				done()
				if !slices.Equal(finished, started[len(started)-1:]) {
					t.Errorf("the done StartFresh returned finished %d commands, want the last one started alone", len(finished))
				}
				return
			}
			if tc.exhausted {
				want := groupRefusal + "; " + fmt.Sprintf(exhaustedSuffix, freshTries, freshTries)
				if !errors.Is(err, tc.err) || !strings.HasSuffix(err.Error(), want) {
					t.Errorf("StartFresh = %v, want an error wrapping %v and ending in %q", err, tc.err, want)
				}
			} else if err != tc.err {
				t.Errorf("StartFresh = %v, want the start's own error", err)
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
	_, _, err := StartFresh(func() *exec.Cmd {
		cmd := exec.Command("/bin/true")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}, func(*exec.Cmd) (func(), error) {
		started++
		return func() {}, errs[min(started, len(errs))-1]
	}, func(err error) { retries = append(retries, err.Error()) })
	if started != 2 || len(retries) != 1 || err != errs[1] {
		t.Errorf("a group start refused with EPERM and then failing with ENOENT made %d starts and the retries %q and returned %v, want 2 starts, 1 retry and the second start's own error", started, retries, err)
	}
}
