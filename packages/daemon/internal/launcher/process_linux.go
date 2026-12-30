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
	start              uint64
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
		state, ppid, _, start, ok, err := readStat("/proc", pid)
		unread = cmp.Or(unread, err)
		if !ok {
			continue
		}
		task, err := readLiveTask("/proc", pid, state)
		unread = cmp.Or(unread, err)
		read[pid] = descendant{pid: pid, parent: ppid, start: start, live: task != 0}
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

func adoptOrphans() error {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("make this process the child subreaper of what it starts: %w", err)
	}
	return nil
}

// below lists the processes below this one, but for those the launcher has started for itself and what
// these started. A dead child counts too: it can have left a process that this look did not see.
func (g *pidGuard) below() ([]descendant, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	listed, err := roleDescendants(os.Getpid())
	var left []descendant
	spared := map[int]bool{}
	for _, process := range listed {
		began := g.began[process.pid]
		if g.pids[process.pid] && !g.run[process.pid] && (began == 0 || began == process.start) || spared[process.parent] {
			spared[process.pid] = true
		} else if process.live || process.parent == os.Getpid() {
			left = append(left, process)
		}
	}
	return left, err
}

// killListed kills the process that was listed if it is still below this one, and no other one that
// has got its number since.
func killListed(process descendant) error { return signalListed(process, syscall.SIGKILL) }

func signalListed(process descendant, sig syscall.Signal) error {
	return signalThroughPidfd(process.pid, sig, "signal", func() (bool, error) {
		_, _, _, start, ok, err := readStat("/proc", process.pid)
		return ok && start == process.start && descends(process.pid, os.Getpid(), process.depth), err
	})
}

func (g *pidGuard) signalBelow(sig syscall.Signal) error {
	left, err := g.below()
	for _, process := range left {
		if process.live {
			err = errors.Join(err, signalListed(process, sig))
		}
	}
	return err
}

func (g *pidGuard) unstoppedBelow() ([]int, error) {
	left, err := g.below()
	if err != nil {
		return nil, err
	}
	var running []int
	for _, process := range left {
		if !process.live {
			continue
		}
		state, _, _, _, ok, err := readStat("/proc", process.pid)
		if err != nil {
			return nil, err
		}
		if ok && !stoppedState(state) && !exitedState(state) {
			running = append(running, process.pid)
		}
	}
	return running, nil
}

// endBelow kills what below lists, and returns nil once two looks in a row found nothing. Before each
// look it calls take to take the dead orphans away, so no look depends on a signal. Nobody takes one
// away during a look, so an orphan cannot come and go unseen: one that dies meanwhile counts, and the
// next look sees what it left. The program of the run and its commands are waited for elsewhere, so the
// first look can miss what one of them leaves. The second look sees it, because no other one starts by
// then.
func (g *pidGuard) endBelow(take func() error) error {
	bound := time.Now().Add(roleEndRetry)
	for empty := 0; ; time.Sleep(namespaceReapPoll) {
		untaken := take()
		left, err := g.below()
		err = errors.Join(untaken, err)
		for _, process := range left {
			err = errors.Join(err, killListed(process))
		}
		switch {
		case err != nil || len(left) != 0:
			empty = 0
			if !time.Now().Before(bound) {
				return errors.Join(fmt.Errorf("%w: it counts %d processes below it", errRoleMayRun, len(left)), err)
			}
		case empty == 1:
			return nil
		default:
			empty++
		}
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
	state, _, _, _, ok, err := readStat("/proc", pid)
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
		state, _, _, _, ok, err := readStat("/proc", pid)
		if err != nil {
			return nil, err
		}
		if ok && !stoppedState(state) && !exitedState(state) {
			running = append(running, pid)
		}
	}
	return running, nil
}
