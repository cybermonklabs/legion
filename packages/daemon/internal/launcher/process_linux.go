//go:build linux

package launcher

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"golang.org/x/sys/unix"
)

type descendant struct {
	pid, parent, depth int
	live               bool
}

func roleDescendants(self int) ([]descendant, error) {
	pids, err := procPIDs("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	read := make(map[int]descendant, len(pids))
	var unread error
	for _, pid := range pids {
		state, ppid, _, ok, err := readStat("/proc", pid)
		unread = cmp.Or(unread, err)
		if !ok {
			continue
		}
		task, err := readLiveTask("/proc", pid, state)
		unread = cmp.Or(unread, err)
		read[pid] = descendant{pid: pid, parent: ppid, live: task != 0}
	}
	return descendantsIn(read, self), unread
}

func descendantsIn(read map[int]descendant, self int) []descendant {
	var found []descendant
	for _, process := range read {
		at, depth := process.parent, 1
		for ; at > 1 && at != self && depth <= len(read); depth++ {
			at = read[at].parent
		}
		if at == self && process.pid != self {
			process.depth = depth
			found = append(found, process)
		}
	}
	slices.SortFunc(found, func(a, b descendant) int {
		return cmp.Or(cmp.Compare(a.depth, b.depth), cmp.Compare(a.pid, b.pid))
	})
	return found
}

func descends(pid, ancestor, steps int) bool {
	for at := pid; steps > 0; steps-- {
		_, ppid, _, ok := statStateParentAndGroup("/proc", at)
		switch {
		case !ok:
			return false
		case ppid == ancestor:
			return true
		case ppid <= 1:
			return false
		}
		at = ppid
	}
	return false
}

func signalDescendant(self, pid, steps int, sig syscall.Signal) error {
	return signalThroughPidfd(pid, sig, "signal", func() (bool, error) { return descends(pid, self, steps), nil })
}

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

func signalDescendants(self int, sig syscall.Signal) error {
	listed, first := roleDescendants(self)
	for _, process := range listed {
		if !process.live {
			continue
		}
		if err := signalDescendant(self, process.pid, len(listed)+1, sig); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func reapDescendants(self int) (bool, error) {
	listed, err := roleDescendants(self)
	if err != nil {
		return false, err
	}
	remaining := false
	for _, process := range listed {
		if process.parent == self && !process.live {
			_, err := syscall.Wait4(process.pid, nil, syscall.WNOHANG, nil)
			if f := fault.ProcDescendantWaitError(err); f != nil && f.Class != fault.Gone {
				return false, fmt.Errorf("reap role process %d: %w", process.pid, f.Err)
			}
		}
		remaining = remaining || process.live
	}
	return remaining, nil
}

func killDescendants(self int) error {
	for {
		listed, err := roleDescendants(self)
		if err != nil {
			return err
		}
		if len(listed) == 0 {
			return nil
		}
		for _, process := range listed {
			if !process.live {
				continue
			}
			if err := signalDescendant(self, process.pid, len(listed)+1, syscall.SIGKILL); err != nil {
				return err
			}
		}
		if _, err := reapDescendants(self); err != nil {
			return err
		}
		time.Sleep(namespaceReapPoll)
	}
}

func endUnheldRoleInit(roleInit int) error {
	var ended, unread error
	if err := syscall.Kill(roleInit, syscall.SIGSTOP); err != nil {
		ended = fmt.Errorf("stop role-init %d: %w", roleInit, err)
	}
	for ended == nil {
		var listed []descendant
		listed, unread = roleDescendants(roleInit)
		live := false
		for _, process := range listed {
			if !process.live {
				continue
			}
			live = true
			if err := signalDescendant(roleInit, process.pid, len(listed)+1, syscall.SIGKILL); err != nil {
				ended = err
				break
			}
		}
		if !live {
			break
		}
		time.Sleep(namespaceReapPoll)
	}
	ended = cmp.Or(ended, unread)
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
	state, _, _, ok, err := readStat("/proc", pid)
	if err != nil || !ok {
		return false, err
	}
	task, err := readLiveTask("/proc", pid, state)
	if err != nil || task == 0 {
		return false, err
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

func waitForGroup(cmd *exec.Cmd) error {
	group := cmd.Process.Pid
	for {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PID, group, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
			break
		}
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
	return cmd.Wait()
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

func signalRoleTree(active *child, sig syscall.Signal) error {
	active.userMu.Lock()
	defer active.userMu.Unlock()
	if active.user != nil {
		return signalUserNamespace(active.user, sig)
	}
	var first error
	if f := fault.ProcHandleSignalError(active.process.Signal(sig)); f != nil && f.Class != fault.Gone {
		first = fmt.Errorf("signal role-init %d: %w", active.pid, f.Err)
	}
	return cmp.Or(first, signalDescendants(active.pid, sig))
}

func signalUserNamespace(user *os.File, sig syscall.Signal) error {
	var role unix.Stat_t
	if err := unix.Fstat(int(user.Fd()), &role); err != nil {
		return fmt.Errorf("read the role's user namespace: %w", err)
	}
	pids, err := procPIDs("/proc")
	if err != nil {
		return fmt.Errorf("list the role's processes: %w", err)
	}
	self := os.Getpid()
	var first error
	for _, pid := range pids {
		if pid == self {
			continue
		}
		in, err := inUserNamespace(pid, role)
		if err == nil && in {
			err = signalThroughPidfd(pid, sig, "signal", func() (bool, error) { return inUserNamespace(pid, role) })
		}
		first = cmp.Or(first, err)
	}
	return first
}

func unstoppedRoleTree(active *child) ([]int, error) {
	active.userMu.Lock()
	defer active.userMu.Unlock()
	var members []int
	if active.user != nil {
		var role unix.Stat_t
		if err := unix.Fstat(int(active.user.Fd()), &role); err != nil {
			return nil, fmt.Errorf("read the role's user namespace: %w", err)
		}
		pids, err := procPIDs("/proc")
		if err != nil {
			return nil, fmt.Errorf("list the role's processes: %w", err)
		}
		self := os.Getpid()
		for _, pid := range pids {
			if pid == self {
				continue
			}
			in, err := inUserNamespace(pid, role)
			if err != nil {
				return nil, err
			}
			if in {
				members = append(members, pid)
			}
		}
	} else {
		listed, err := roleDescendants(active.pid)
		if err != nil {
			return nil, err
		}
		members = append(members, active.pid)
		for _, process := range listed {
			if process.live {
				members = append(members, process.pid)
			}
		}
	}
	var running []int
	for _, pid := range members {
		state, _, _, ok, err := readStat("/proc", pid)
		if err != nil {
			return nil, err
		}
		if ok && !stoppedState(state) && !exitedState(state) {
			running = append(running, pid)
		}
	}
	return running, nil
}
