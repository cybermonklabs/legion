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
	"strings"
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

// killListed kills the process that was listed, and no other one that has got its number since. One
// that was listed by its place below this process has to be there still.
func killListed(process descendant) error {
	return signalThroughPidfd(process.pid, syscall.SIGKILL, "signal", func() (bool, error) {
		_, _, _, start, ok, err := readStat("/proc", process.pid)
		return ok && start == process.start && (process.depth == 0 || descends(process.pid, os.Getpid(), process.depth)), err
	})
}

// endBelow ends what below lists. Before each look it calls take to take the dead orphans away, so no
// look depends on a signal.
func (g *pidGuard) endBelow(take func() error) error {
	return endEvery(func() ([]descendant, error) {
		untaken := take()
		left, err := g.below()
		return left, errors.Join(untaken, err)
	})
}

// endEvery kills what look lists, and returns nil once two looks in a row found nothing. Nobody takes
// an orphan away during a look, so none can come and go unseen: one that dies meanwhile counts, and the
// next look sees what it left. The program of the run and its commands are waited for elsewhere, so the
// first look can miss what one of them leaves. The second look sees it, because no other one starts by
// then.
func endEvery(look func() ([]descendant, error)) error {
	return endEveryWith(look, killListed)
}

func endEveryWith(look func() ([]descendant, error), end func(descendant) error) error {
	bound := time.Now().Add(roleEndRetry)
	for empty := 0; ; time.Sleep(namespaceReapPoll) {
		left, err := look()
		for _, process := range left {
			err = errors.Join(err, end(process))
		}
		switch {
		case err != nil || len(left) != 0:
			empty = 0
			if !time.Now().Before(bound) {
				return errors.Join(fmt.Errorf("%w: it counts %d processes", errRoleMayRun, len(left)), err)
			}
		case empty == 1:
			return nil
		default:
			empty++
		}
	}
}

// within lists the processes in the user namespaces of spaces and below these. A dead one counts too,
// as in below: it keeps its namespace until it is taken away. This look takes the dead orphans away
// itself, so it depends on no signal.
func (g *pidGuard) within(spaces []*roleSpace) ([]descendant, error) {
	var failed error
	var roles []unix.Stat_t
	for _, space := range spaces {
		var role unix.Stat_t
		if err := unix.Fstat(int(space.user.Fd()), &role); err != nil {
			failed = fmt.Errorf("read the role's user namespace: %w", err)
			continue
		}
		roles = append(roles, role)
	}
	if len(roles) == 0 {
		return nil, failed
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	root := cmp.Or(g.namespaceRoot, "/proc")
	open := g.openNamespace
	if open == nil {
		open = os.Open
	}
	pids, err := procPIDs(root)
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	if !slices.Contains(pids, os.Getpid()) {
		return nil, errors.New("cannot verify the launcher in the process listing")
	}
	var left []descendant
	for _, pid := range pids {
		if pid == os.Getpid() {
			continue
		}
		process, in, err := inUserNamespacesAt(root, pid, roles, open)
		failed = cmp.Or(failed, err)
		switch {
		case !in:
			continue
		case process.live:
		case slices.ContainsFunc(spaces, func(space *roleSpace) bool { return space.init == pid }):
			continue // It is waited for elsewhere, and the next look sees what it left.
		case process.parent == os.Getpid():
			_, _ = syscall.Wait4(pid, nil, syscall.WNOHANG, nil)
		}
		left = append(left, process)
	}
	return left, failed
}

// endNamespace ends what a program of the launcher's own left in its user namespace.
func (g *pidGuard) endNamespace(user *os.File) error {
	role, err := probeNamespace(user)
	if err != nil {
		return errors.Join(errRoleMayRun, err)
	}
	return endEveryWith(func() ([]descendant, error) {
		return g.within([]*roleSpace{{user: user}})
	}, func(p descendant) error {
		return signalThroughPidfd(p.pid, syscall.SIGKILL, "end probe process", func() (bool, error) {
			return sameProbeProcess(p, role)
		})
	})
}

// The probe is created with CLONE_NEWUSER directly below this launcher.
// Refuse an unverified descriptor before listing any signal targets.
func probeNamespace(user *os.File) (unix.Stat_t, error) {
	var role, parent, self unix.Stat_t
	if err := unix.Fstat(int(user.Fd()), &role); err != nil {
		return role, err
	}
	up, err := namespaceParent(user)
	if err != nil {
		return role, err
	}
	defer up.Close()
	if err := unix.Fstat(int(up.Fd()), &parent); err != nil {
		return role, err
	}
	if err := unix.Stat("/proc/self/ns/user", &self); err != nil {
		return role, err
	}
	if sameStat(role, self) || !sameStat(parent, self) {
		return role, errors.New("probe did not hold a private child user namespace")
	}
	return role, nil
}

// A PID can be reused within a single clock tick. Recheck ancestry as well
// as the start time after opening the pidfd that will receive the signal.
func sameProbeProcess(p descendant, role unix.Stat_t) (bool, error) {
	if p.start == 0 {
		return false, errors.New("unknown probe process start time")
	}
	current, in, err := inUserNamespaces(p.pid, []unix.Stat_t{role})
	if err != nil || !in {
		return false, err
	}
	return current.live && current.start == p.start, nil
}

// endSpaces ends every process in spaces, and lets go of them only once it has seen that none is left.
// It takes the hold that holdLocked did not get.
func (m *manager) endSpaces(spaces ...*roleSpace) error {
	err := endEveryWith(func() ([]descendant, error) {
		m.mu.Lock()
		defer m.mu.Unlock()
		var held []*roleSpace
		var unheld error
		for _, space := range spaces {
			if !m.spaces[space] {
				continue
			}
			if space.user == nil {
				user, err := holdRoleNamespace(space.init)
				if err != nil {
					unheld = err
					continue
				}
				space.user = user
			}
			held = append(held, space)
		}
		left, err := m.guard.within(held)
		return left, errors.Join(unheld, err)
	}, func(p descendant) error {
		return signalThroughPidfd(p.pid, syscall.SIGKILL, "end role process", func() (bool, error) {
			m.mu.Lock()
			defer m.mu.Unlock()
			for _, space := range spaces {
				if !m.spaces[space] || space.user == nil {
					continue
				}
				var role unix.Stat_t
				if err := unix.Fstat(int(space.user.Fd()), &role); err != nil {
					return false, err
				}
				if same, err := sameProbeProcess(p, role); err != nil || same {
					return same, err
				}
			}
			return false, nil
		})
	})
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, space := range spaces {
		m.letGoLocked(space)
	}
	return nil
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
	return false, errors.New("user namespace ancestry exceeded the kernel nesting limit")
}

func inUserNamespaces(pid int, roles []unix.Stat_t) (descendant, bool, error) {
	return inUserNamespacesAt("/proc", pid, roles, os.Open)
}

func inUserNamespacesAt(root string, pid int, roles []unix.Stat_t, open func(string) (*os.File, error)) (descendant, bool, error) {
	state, parent, _, start, ok, err := readStat(root, pid)
	if err != nil {
		return descendant{}, false, err
	}
	if !ok {
		// A malformed stat for a still-visible process is not proof of exit.
		_, err := os.Stat(root + "/" + strconv.Itoa(pid))
		if err == nil {
			err = fmt.Errorf("cannot identify process %d", pid)
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		return descendant{}, false, err
	}
	task, err := readLiveTask(root, pid, state)
	if err != nil {
		return descendant{}, false, err
	}
	process := descendant{pid: pid, parent: parent, start: start, live: task != 0}
	// The group leader may already have exited while a thread still runs.
	// Keep the group in the path so a reused thread ID cannot cross groups.
	base := root + "/" + strconv.Itoa(pid)
	if task != 0 && task != pid {
		base += "/task/" + strconv.Itoa(task)
	}
	dir, err := os.Open(base)
	if err != nil {
		return process, false, err
	}
	defer dir.Close()
	file, err := open(base + "/ns/user")
	if err != nil {
		if len(roles) != 0 && errors.Is(err, os.ErrPermission) && outsideRoleScope(root, base, dir, process) {
			return process, false, nil
		}
		// Losing the selected thread does not prove that its siblings exited.
		// Retry the scan unless the group already had no live task.
		if f := fault.ProcNamespaceLinkError(err); f != nil && f.Class == fault.Gone && !process.live {
			return process, false, nil
		}
		return process, false, fmt.Errorf("open the user namespace of process %d: %w", pid, err)
	}
	defer func() { _ = file.Close() }()
	in, err := walkUserNamespaces(file, "the user namespace of process "+strconv.Itoa(pid), func(each unix.Stat_t) bool {
		return slices.ContainsFunc(roles, func(role unix.Stat_t) bool { return sameStat(each, role) })
	})
	return process, in, err
}

// A role maps one launcher UID. Nested user namespaces can only narrow
// that map. A wider map cannot belong to a role, even after reparenting.
// This check can only exclude a task. It cannot authorize a signal.
func outsideRoleScope(root, base string, dir *os.File, p descendant) bool {
	if !p.live || p.start == 0 {
		return false
	}
	body, err := os.ReadFile(base + "/uid_map")
	if err != nil {
		return false
	}
	wide, mapped := false, false
	for line := range strings.Lines(string(body)) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			return false
		}
		inside, a := strconv.ParseUint(fields[0], 10, 32)
		outside, b := strconv.ParseUint(fields[1], 10, 32)
		count, c := strconv.ParseUint(fields[2], 10, 32)
		if a != nil || b != nil || c != nil || count == 0 || inside+count > 1<<32-1 || (outside != 1<<32-1 && outside+count > 1<<32-1) {
			return false
		}
		// An unmapped outside ID does not change the extent width.
		mapped = true
		wide = wide || count > 1
	}
	if !mapped || !wide && !inLauncherSession(root, p) {
		return false
	}
	// A lost task or recycled PID must invalidate the scan. Keep the task
	// directory pinned across both lookups and recheck the group start.
	_, _, _, start, ok, err := readStat(root, p.pid)
	if err != nil || !ok || start != p.start {
		return false
	}
	held, err := dir.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(base)
	return err == nil && os.SameFile(held, current)
}

// A successful microVM role launch has called setsid before exec. Neither
// reparenting nor a further setsid can put its descendants back into the
// launcher's live session. Other session IDs give no ownership evidence.
func inLauncherSession(root string, p descendant) bool {
	session := func(pid int, wantStart uint64) int {
		data, err := os.ReadFile(root + "/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			return 0
		}
		line := string(data)
		end := strings.LastIndexByte(line, ')')
		if end < 0 || !strings.HasPrefix(line, strconv.Itoa(pid)+" (") {
			return 0
		}
		fields := strings.Fields(line[end+1:])
		if len(fields) < 20 {
			return 0
		}
		start, err := strconv.ParseUint(fields[19], 10, 64)
		if err != nil || start == 0 || wantStart != 0 && start != wantStart {
			return 0
		}
		sid, err := strconv.Atoi(fields[3])
		if err != nil || sid <= 0 {
			return 0
		}
		return sid
	}
	own := session(os.Getpid(), 0)
	return own != 0 && session(p.pid, p.start) == own
}

// waitForGroup waits for the first process of a group, ends the others and waits until none is left.
func waitForGroup(cmd *exec.Cmd) error {
	group := cmd.Process.Pid
	for {
		var info unix.Siginfo
		if err := unix.Waitid(unix.P_PID, group, &info, unix.WEXITED|unix.WNOWAIT, nil); !errors.Is(err, unix.EINTR) {
			break
		}
	}
	_ = syscall.Kill(-group, syscall.SIGKILL)
	err := cmd.Wait()
	for groupLeft(group) {
		// At the launcher's own end nothing else takes its orphans.
		if taken, _ := syscall.Wait4(-group, nil, syscall.WNOHANG, nil); taken <= 0 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	return err
}

// groupLeft tells whether a group whose first process was taken still has a process. No process can have the
// number of the group until the group is gone, so one that has it shows that the number was given again.
func groupLeft(group int) bool {
	return !errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) && errors.Is(syscall.Kill(group, 0), syscall.ESRCH)
}
