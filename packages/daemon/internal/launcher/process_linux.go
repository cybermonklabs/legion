//go:build linux

package launcher

import (
	"bytes"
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

func reapDescendants(self int, dead func(child int)) (bool, error) {
	reaping.Lock()
	defer reaping.Unlock()
	listed, err := roleDescendants(self)
	if err != nil {
		return false, err
	}
	remaining := false
	for _, process := range listed {
		if process.parent == self && !process.live {
			dead(process.pid)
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
		if _, err := reapDescendants(self, killGroup); err != nil {
			return err
		}
		time.Sleep(namespaceReapPoll)
	}
}

func killGroup(child int) {
	_, _, group, ok := statStateParentAndGroup("/proc", child)
	if ok && group > 1 && group != syscall.Getpgrp() {
		_ = syscall.Kill(-group, syscall.SIGKILL)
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
	bound := time.Now().Add(roleEndRetry)
	for empty := 0; ; time.Sleep(namespaceReapPoll) {
		left, err := look()
		for _, process := range left {
			err = errors.Join(err, killListed(process))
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
	pids, err := procPIDs("/proc")
	if err != nil {
		return nil, fmt.Errorf("list the role's processes: %w", err)
	}
	var left []descendant
	for _, pid := range pids {
		if pid == os.Getpid() {
			continue
		}
		process, in, err := inUserNamespaces(pid, roles)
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
	return endEvery(func() ([]descendant, error) { return g.within([]*roleSpace{{user: user}}) })
}

// endSpaces ends every process in spaces, and lets go of them only once it has seen that none is left.
// It takes the hold that holdLocked did not get.
func (m *manager) endSpaces(spaces ...*roleSpace) error {
	err := endEvery(func() ([]descendant, error) {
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
	return false, nil
}

func inUserNamespaces(pid int, roles []unix.Stat_t) (descendant, bool, error) {
	state, parent, _, start, ok, err := readStat("/proc", pid)
	if err != nil || !ok {
		return descendant{}, false, err
	}
	task, err := readLiveTask("/proc", pid, state)
	if err != nil {
		return descendant{}, false, err
	}
	process := descendant{pid: pid, parent: parent, start: start, live: task != 0}
	// All threads of a process are in one user namespace, and a main thread that is dead still names it.
	file, err := os.Open("/proc/" + strconv.Itoa(pid) + "/ns/user")
	if err != nil {
		if f := fault.ProcNamespaceLinkError(err); f != nil && f.Class != fault.Gone {
			return process, false, fmt.Errorf("open the user namespace of process %d: %w", pid, f.Err)
		}
		return process, false, nil
	}
	defer func() { _ = file.Close() }()
	in, err := walkUserNamespaces(file, "the user namespace of process "+strconv.Itoa(pid), func(each unix.Stat_t) bool {
		return slices.ContainsFunc(roles, func(role unix.Stat_t) bool { return sameStat(each, role) })
	})
	return process, in, err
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

func (c Config) recordedHelper() string { return cmp.Or(c.recordedHelperPath, launchSessionHelper) }

// isolateControllerShim makes a reporting controller's worker shim start in a fresh user namespace of
// its generation, mapping uid and gid one to one with setgroups disabled, as role-init maps the user
// namespace of a role's shim. The shim keeps the container's PID namespace and mounts.
func isolateControllerShim(attr *syscall.SysProcAttr, uid, gid int) error {
	switch {
	case attr == nil:
		return errors.New("the shim has no process attributes to isolate")
	case attr.Cloneflags&syscall.CLONE_NEWUSER != 0:
		return errors.New("the shim already starts in a user namespace of its own")
	case uid < 0 || gid < 0:
		return fmt.Errorf("uid %d and gid %d map to no user namespace", uid, gid)
	}
	attr.Cloneflags |= syscall.CLONE_NEWUSER
	attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}}
	attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}}
	attr.GidMappingsEnableSetgroups = false
	return nil
}

// holdControllerIsolation binds the started controller shim to its user namespace before the
// generation is published: it holds the namespace, refuses one that is the launcher's own, and on
// gVisor checks that the shim leads a POSIX session apart from the launcher's and from each held
// auxiliary's. A native microVM ends the generation by that namespace; gVisor keeps it only as the
// signer's and drains its own PID namespace.
func (m *manager) holdControllerIsolation(active *child) error {
	hold := m.cfg.holdShim
	if hold == nil {
		hold = holdRoleNamespace
	}
	user, err := hold(active.pid)
	if err != nil {
		return fmt.Errorf("hold the shim's user namespace: %w", err)
	}
	keep := false
	defer func() {
		if !keep {
			_ = user.Close()
		}
	}()
	var held, own unix.Stat_t
	if err := unix.Fstat(int(user.Fd()), &held); err != nil {
		return fmt.Errorf("read the shim's user namespace: %w", err)
	}
	if err := unix.Stat("/proc/self/ns/user", &own); err != nil {
		return fmt.Errorf("read the launcher's user namespace: %w", err)
	}
	if sameStat(held, own) {
		return errors.New("the shim runs in the launcher's own user namespace")
	}
	if !m.cfg.MicroVM {
		var auxiliaries []int
		if m.guard != nil {
			m.guard.mu.Lock()
			auxiliaries = m.guard.held()
			m.guard.mu.Unlock()
		}
		if err := checkControllerSession("/proc", active.pid, auxiliaries); err != nil {
			return err
		}
		active.signer = user
	} else {
		// The launcher holds it as it holds a role-init's, until it has seen that nothing is left in it.
		// The caller holds m.mu.
		active.space = &roleSpace{init: active.pid, user: user}
		if m.spaces == nil {
			m.spaces = map[*roleSpace]bool{}
		}
		m.spaces[active.space] = true
	}
	active.isolated, keep = true, true
	return nil
}

// checkControllerSession requires shim to lead its own process group and POSIX session, apart from the
// launcher's session and from the session of each auxiliary.
func checkControllerSession(root string, shim int, auxiliaries []int) error {
	group, session, err := readGroupAndSession(root, shim)
	if err != nil {
		return fmt.Errorf("read the shim's session: %w", err)
	}
	if group != shim || session != shim {
		return fmt.Errorf("the shim %d runs in process group %d and session %d, not one of its own", shim, group, session)
	}
	own, err := unix.Getsid(0)
	if err != nil {
		return fmt.Errorf("read the launcher's session: %w", err)
	}
	if own == session {
		return fmt.Errorf("the shim %d runs in the launcher's session %d", shim, own)
	}
	for _, pid := range auxiliaries {
		_, theirs, err := readGroupAndSession(root, pid)
		if err != nil {
			continue
		}
		if theirs == session {
			return fmt.Errorf("the launcher's auxiliary %d runs in the shim's session %d", pid, session)
		}
	}
	return nil
}

func readGroupAndSession(root string, pid int) (group, session int, err error) {
	stat, err := os.ReadFile(root + "/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, 0, err
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 {
		return 0, 0, fmt.Errorf("process %d has an unreadable stat", pid)
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 4 {
		return 0, 0, fmt.Errorf("process %d has a short stat", pid)
	}
	group, errGroup := strconv.Atoi(fields[2])
	session, errSession := strconv.Atoi(fields[3])
	if errGroup != nil || errSession != nil {
		return 0, 0, fmt.Errorf("process %d has an unreadable group or session", pid)
	}
	return group, session, nil
}

// auxiliarySession checks that a process the launcher just started for itself runs in the launcher's
// POSIX session or in one of its own, and so never in the session of a reporting controller's shim,
// whose descendants could then join the auxiliary's process group and share its exemption.
func auxiliarySession(pid int) error {
	_, session, err := readGroupAndSession("/proc", pid)
	if err != nil {
		return fmt.Errorf("read its session: %w", err)
	}
	own, err := unix.Getsid(0)
	if err != nil {
		return fmt.Errorf("read the launcher's session: %w", err)
	}
	if session != own && session != pid {
		return fmt.Errorf("it runs in session %d, neither the launcher's %d nor one of its own", session, own)
	}
	return nil
}

// endUnisolatedShim ends a controller shim whose isolation could not be held, with its process group,
// and waits for it.
func endUnisolatedShim(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}
