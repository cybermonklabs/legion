package toolwrap

import (
	"errors"
	"fmt"
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// startDroppingAmbient starts cmd from a thread with no ambient capabilities. A tool switched to
// another user from a nonzero user keeps its ambient capabilities across exec, CAP_SETUID among
// them where the executor holds it, and could switch back to the executor's user; permitted and
// effective capabilities that are not ambient end at the exec of the tool, which holds no file
// capabilities. The ambient set is per thread, so the clear and the fork share one locked thread.
func startDroppingAmbient(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("clear ambient capabilities: %w", err)
	}
	return cmd.Start()
}

// waitToolLeader observes exit without reaping the process. The supervisor can
// signal the group while the leader still reserves its PID.
func waitToolLeader(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

// enterToolDirectory resolves and enters the directory under the held child's own
// credentials. Neither a symlink swap nor a rename can redirect the descriptor.
func enterToolDirectory(dir string) error {
	fd, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchdir(fd)
}

func adoptToolChildren() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}
