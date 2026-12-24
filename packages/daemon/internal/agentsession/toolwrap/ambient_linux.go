package toolwrap

import (
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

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

// openToolDirectory returns an owned descriptor for an absolute, clean directory.
// Each lookup goes through the preceding descriptor, not the resolved path name.
// With O_DIRECTORY, O_NOFOLLOW rejects a symlink at any component.
func openToolDirectory(dir string) (int, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return -1, fmt.Errorf("workspace directory %q is not an absolute, clean path", dir)
	}
	const flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	fd, err := unix.Openat(unix.AT_FDCWD, "/", flags, 0)
	if err != nil {
		return -1, err
	}
	for rest := dir[1:]; rest != ""; {
		component, tail, _ := strings.Cut(rest, "/")
		next, err := unix.Openat(fd, component, flags, 0)
		if err != nil {
			at := dir[:len(dir)-len(rest)] + component
			var st unix.Stat_t
			if errors.Is(err, unix.ENOTDIR) && unix.Fstatat(fd, component, &st, unix.AT_SYMLINK_NOFOLLOW) == nil &&
				st.Mode&unix.S_IFMT == unix.S_IFLNK {
				err = fmt.Errorf("%s is a symbolic link; a workspace path must not contain one", at)
			} else {
				err = fmt.Errorf("%s: %w", at, err)
			}
			_ = unix.Close(fd)
			return -1, err
		}
		_ = unix.Close(fd)
		fd, rest = next, tail
	}
	return fd, nil
}

// enterToolDirectory resolves and enters the directory under the held child's own
// credentials. Neither a symlink swap nor a rename can redirect the descriptor.
func enterToolDirectory(dir string) error {
	fd, err := openToolDirectory(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchdir(fd)
}

func adoptToolChildren() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}
