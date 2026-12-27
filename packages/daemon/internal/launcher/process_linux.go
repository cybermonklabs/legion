//go:build linux

package launcher

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procreap"
	"golang.org/x/sys/unix"
)

func signalThroughPidfd(pid int, sig syscall.Signal, verb string, still func() (bool, error)) error {
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		f := fault.ProcError(fault.ProcSignal, err)
		if f.Class == fault.Gone {
			return nil
		}
		return fmt.Errorf("open role process %d: %w", pid, f.Err)
	}
	defer unix.Close(fd)
	if listed, err := still(); err != nil || !listed {
		return err
	}
	if f := fault.ProcError(fault.ProcSignal, unix.PidfdSendSignal(fd, sig, nil, 0)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("%s role process %d: %w", verb, pid, f.Err)
	}
	return nil
}

func endUnheldRoleInit(roleInit int) error {
	var ended error
	if err := syscall.Kill(roleInit, syscall.SIGSTOP); err != nil {
		ended = fmt.Errorf("stop role-init %d: %w", roleInit, err)
	}
	for ended == nil {
		listed, err := procreap.Descendants(roleInit)
		if err != nil {
			ended = err
			break
		}
		live := false
		for _, process := range listed {
			if !process.Live {
				continue
			}
			live = true
			if err := procreap.SignalDescendant(roleInit, process.PID, len(listed)+1, syscall.SIGKILL); err != nil {
				ended = err
				break
			}
		}
		if !live {
			break
		}
		time.Sleep(namespaceReapPoll)
	}
	if err := syscall.Kill(roleInit, syscall.SIGKILL); err != nil {
		return errors.Join(ended, fmt.Errorf("kill role-init %d: %w", roleInit, err))
	}
	return ended
}

func namespaceParent(file *os.File) (*os.File, error) {
	fd, err := unix.IoctlRetInt(int(file.Fd()), unix.NS_GET_PARENT)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "parent user namespace"), nil
}

func sameStat(a, b unix.Stat_t) bool { return a.Dev == b.Dev && a.Ino == b.Ino }

func walkUserNamespaces(file *os.File, what string, each func(unix.Stat_t) bool) (bool, error) {
	current := file
	defer func() {
		if current != file {
			_ = current.Close()
		}
	}()
	for range 33 {
		var stat unix.Stat_t
		if err := unix.Fstat(int(current.Fd()), &stat); err != nil {
			return false, fmt.Errorf("read %s: %w", what, err)
		}
		if each(stat) {
			return true, nil
		}
		parent, err := namespaceParent(current)
		if err != nil {
			if f := fault.ProcNamespaceParentError(err); f != nil {
				return false, fmt.Errorf("read the parent of %s: %w", what, f.Err)
			}
			return false, nil
		}
		if current != file {
			_ = current.Close()
		}
		current = parent
	}
	return false, nil
}

func inUserNamespace(pid int, role unix.Stat_t) (bool, error) {
	state, _, _, ok := statStateParentAndGroup("/proc", pid)
	if !ok {
		return false, nil
	}
	task := liveTask("/proc", pid, state)
	if task == 0 {
		return false, nil
	}
	link := "/proc/" + strconv.Itoa(pid) + "/ns/user"
	if task != pid {
		link = "/proc/" + strconv.Itoa(pid) + "/task/" + strconv.Itoa(task) + "/ns/user"
	}
	file, err := os.Open(link)
	if err != nil {
		if f := fault.ProcNamespaceLinkError(err); f != nil && f.Class != fault.Gone {
			return false, fmt.Errorf("open the user namespace of process %d: %w", pid, f.Err)
		}
		return false, nil
	}
	defer func() { _ = file.Close() }()
	return walkUserNamespaces(file, "the user namespace of process "+strconv.Itoa(pid), func(each unix.Stat_t) bool { return sameStat(each, role) })
}

func sweepUserNamespace(user *os.File) error {
	var role unix.Stat_t
	if err := unix.Fstat(int(user.Fd()), &role); err != nil {
		return fmt.Errorf("read the role's user namespace: %w", err)
	}
	self := os.Getpid()
	for {
		pids, err := procPIDs("/proc")
		if err != nil {
			return fmt.Errorf("list the role's processes: %w", err)
		}
		found := false
		var unplaced error
		for _, pid := range pids {
			if pid == self {
				continue
			}
			in, err := inUserNamespace(pid, role)
			if err != nil {
				unplaced = cmp.Or(unplaced, err)
				continue
			}
			if !in {
				continue
			}
			found = true
			if err := signalThroughPidfd(pid, syscall.SIGKILL, "kill", func() (bool, error) { return inUserNamespace(pid, role) }); err != nil {
				return err
			}
		}
		if unplaced != nil {
			return unplaced
		}
		if !found {
			return nil
		}
		time.Sleep(namespaceReapPoll)
	}
}
