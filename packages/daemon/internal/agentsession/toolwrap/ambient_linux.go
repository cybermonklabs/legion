package toolwrap

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func startDroppingAmbient(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil && !errors.Is(err, unix.EINVAL) {
		return fmt.Errorf("clear ambient capabilities: %w", err)
	}
	return cmd.Start()
}

func waitToolLeader(pid int) error {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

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

func enterToolDirectory(dir string) error {
	fd, err := openToolDirectory(dir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	return unix.Fchdir(fd)
}

func fdPath(fd int) string { return "/proc/self/fd/" + strconv.Itoa(fd) }

func forkDirectory(fd int) string { return fdPath(fd) }

func startInToolDirectory(dir string, fork func(string) (*exec.Cmd, error)) (*exec.Cmd, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	head := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if unix.Geteuid() == 0 || unix.Capget(&head, &caps[0]) != nil ||
		caps[0].Effective != caps[0].Permitted || caps[1].Effective|caps[1].Permitted != 0 {
		return nil, false, nil
	}
	if caps[0].Effective != 0 && (os.Getpid() != 1 || caps[0].Effective != 1<<unix.CAP_SYS_ADMIN) {
		return nil, false, nil
	}
	var proc unix.Statfs_t
	if err := unix.Statfs("/proc/self/fd", &proc); err != nil || proc.Type != unix.PROC_SUPER_MAGIC {
		return nil, true, nil
	}
	dirFD, err := openToolDirectory(dir)
	if err != nil {
		return nil, false, err
	}
	defer unix.Close(dirFD)
	cmd, err := fork(forkDirectory(dirFD))
	if err != nil {
		return nil, errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) ||
			errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM), nil
	}
	return cmd, false, nil
}

func adoptToolChildren() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}
