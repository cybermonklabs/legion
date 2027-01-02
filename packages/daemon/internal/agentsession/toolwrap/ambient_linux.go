package toolwrap

import (
	"errors"
	"fmt"
	"math/bits"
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

// StartWithoutAmbient starts a tool from a long-lived driver or executor. Changing from
// one non-root UID to another does not clear Linux ambient capabilities. Clear them on
// the thread that forks, then restore that thread for the host's next launch.
func StartWithoutAmbient(cmd *exec.Cmd) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return fmt.Errorf("read capabilities: %w", err)
	}
	// Ambient capabilities must be both permitted and inheritable.
	candidates := uint64(data[0].Permitted&data[0].Inheritable) |
		uint64(data[1].Permitted&data[1].Inheritable)<<32
	var ambient uint64
	for candidates != 0 {
		cap := bits.TrailingZeros64(candidates)
		candidates &^= 1 << cap
		set, err := unix.PrctlRetInt(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_IS_SET, uintptr(cap), 0, 0)
		if errors.Is(err, unix.EINVAL) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read ambient capability %d: %w", cap, err)
		}
		if set != 0 {
			ambient |= 1 << cap
		}
	}
	if ambient == 0 {
		return cmd.Start()
	}
	if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_CLEAR_ALL, 0, 0, 0); err != nil {
		return fmt.Errorf("clear ambient capabilities: %w", err)
	}
	startErr := cmd.Start()
	var restoreErr error
	for ambient != 0 {
		cap := bits.TrailingZeros64(ambient)
		ambient &^= 1 << cap
		if err := unix.Prctl(unix.PR_CAP_AMBIENT, unix.PR_CAP_AMBIENT_RAISE, uintptr(cap), 0, 0); err != nil {
			restoreErr = errors.Join(restoreErr, fmt.Errorf("restore ambient capability %d: %w", cap, err))
		}
	}
	if restoreErr != nil && startErr == nil {
		if cmd.Cancel != nil {
			_ = cmd.Cancel()
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	return errors.Join(startErr, restoreErr)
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

func forkDirectory(fd int) string {
	return "/proc/self/fd/" + strconv.Itoa(fd)
}

// startInToolDirectory uses the fork's chdir error reply when the supervisor and
// child use the same non-root identity. The descriptor stays open through the
// fork's chdir, then closes on exec. Neither a rename nor a symlink swap
// redirects it. A changed name is resolved anew on the next call.
func startInToolDirectory(dir string, fork func(string) (*exec.Cmd, error)) (*exec.Cmd, bool, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	head := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var caps [2]unix.CapUserData
	if unix.Geteuid() == 0 || unix.Capget(&head, &caps[0]) != nil ||
		caps[0].Effective != caps[0].Permitted || caps[1].Effective|caps[1].Permitted != 0 {
		return nil, false, nil
	}
	// A private namespace's PID 1 needs only SYS_ADMIN to mount its procfs.
	// That capability does not bypass directory access checks, and the fork
	// clears the ambient set so it cannot survive the child's exec.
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
		// No child runs if the fork's chdir or exec fails. The held child's own
		// check then refuses, or reports the start error, in the old words.
		// Some runtimes have /proc but do not resolve the inherited fd before exec.
		return nil, errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ENOTDIR) ||
			errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM), nil
	}
	return cmd, false, nil
}

func adoptToolChildren() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}
