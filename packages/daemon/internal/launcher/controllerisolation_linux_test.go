//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

// isolationRig is a direct controller launcher whose shim is the launch probe, with the faults the
// isolation cases inject and the routes they observe. A gVisor rig takes itself for the container's
// first process; a native rig is a microVM's launcher.
type isolationRig struct {
	*wiringRig
	log *lockedBuffer

	mu           sync.Mutex
	routed       []int
	sweepArmed   bool
	sweepRefused int
}

func newIsolationRig(t *testing.T, microVM, capable bool) *isolationRig {
	t.Helper()
	w := newWiringRig(t, capable)
	r := &isolationRig{wiringRig: w, log: &lockedBuffer{}}
	w.m.cfg.MicroVM = microVM
	w.m.cfg.launchReceiveGate = nil
	w.m.cfg.sweepFault = func(uint64) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !r.sweepArmed {
			return nil
		}
		r.sweepRefused++
		return errors.New("the case refuses this look for what the generation left")
	}
	// The generation route of a stop, which as the container's first process signals every process
	// the launcher can. Here it records the process and signals its group.
	w.m.signal = func(pid int, sig syscall.Signal) error {
		r.mu.Lock()
		r.routed = append(r.routed, pid)
		r.mu.Unlock()
		return signalGroup(pid, sig)
	}
	w.m.stderr = r.log
	w.m.guard = &pidGuard{}
	// Cleanups run last first: this one runs before the rig's own stop.
	t.Cleanup(func() { r.arm(false) })
	return r
}

func (r *isolationRig) arm(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sweepArmed = on
}

func (r *isolationRig) refusedSweeps() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sweepRefused
}

func (r *isolationRig) routedSignals() []int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.routed)
}

func (r *isolationRig) agentCommand(generation uint64, env ...string) shimwire.LauncherStart {
	r.t.Helper()
	command := r.command(generation, []string{r.entry, "--print", "hi"}, env...)
	command.TaskScope = true
	return command
}

// launch starts generation and returns its child, its command and its shim's record.
func (r *isolationRig) launch(generation uint64, env ...string) (*child, shimwire.LauncherStart, reportProbe) {
	r.t.Helper()
	command := r.agentCommand(generation, env...)
	if result := r.start(command); !result.OK {
		r.t.Fatalf("start generation %d: %+v; the launcher's log: %s", generation, result, r.log.String())
	}
	r.m.mu.Lock()
	active := r.m.child
	r.m.mu.Unlock()
	if active == nil || active.generation != generation {
		r.t.Fatalf("the launcher runs %+v after the start of generation %d", active, generation)
	}
	return active, command, readProbe(r.t, r.probes, active.pid)
}

func (r *isolationRig) stopWith(generation uint64, grace time.Duration) shimwire.LauncherStopResult {
	r.t.Helper()
	return r.m.stop(shimwire.LauncherStop{ID: fmt.Sprintf("stop-%d", generation), Generation: generation,
		GraceMs: int(grace.Milliseconds()), ProveScope: true})
}

func (r *isolationRig) lastExit() *shimwire.LauncherExit {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	if r.m.lastExit == nil {
		return nil
	}
	exit := *r.m.lastExit
	return &exit
}

func (r *isolationRig) running() *child {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	return r.m.child
}

// heldSpaceLocked is the user namespace the launcher holds for active's shim as a role space, or nil.
// r.m.mu is held.
func (r *isolationRig) heldSpaceLocked(active *child) *os.File {
	if active.space == nil || !r.m.spaces[active.space] {
		return nil
	}
	return active.space.user
}

// requireClosed requires that the launcher made generation's report socket pair and holds neither end.
func (r *isolationRig) requireClosed(generation uint64) {
	r.t.Helper()
	receiver, sender, made := r.inodes(generation)
	if !made {
		r.t.Fatalf("UNKNOWN: the launcher made no report socket for generation %d, so no end can be looked for", generation)
	}
	held := heldInodes()
	for name, inode := range map[string]uint64{"receive": receiver, "send": sender} {
		if slices.Contains(held, inode) {
			r.t.Errorf("the launcher still holds the %s end (inode %d) of generation %d's report socket", name, inode, generation)
		}
	}
}

// requireIsolated requires the shim of active to run in a user namespace of its generation that the
// launcher holds, with the process group and session its runtime gives it, and the receiver to have
// taken its slot.
func (r *isolationRig) requireIsolated(active *child, probe reportProbe, auxiliary *watchedProcess) {
	r.t.Helper()
	own := nsInode("/proc/self/ns/user")
	session, err := unix.Getsid(0)
	if err != nil {
		r.t.Fatal(err)
	}
	if !active.isolated {
		r.t.Fatalf("generation %d is not recorded as isolated", active.generation)
	}
	if probe.UserNS == 0 || probe.UserNS == own {
		r.t.Fatalf("the shim's user namespace is %d, the launcher's %d: want one of its own", probe.UserNS, own)
	}
	r.m.mu.Lock()
	handle := r.heldSpaceLocked(active)
	if !r.m.cfg.MicroVM {
		if handle != nil {
			r.t.Errorf("a gVisor generation holds a sweep namespace; its end is the PID 1 drain")
		}
		handle = active.signer
	}
	var held unix.Stat_t
	heldErr := errors.New("no namespace is held")
	if handle != nil {
		heldErr = unix.Fstat(int(handle.Fd()), &held)
	}
	r.m.mu.Unlock()
	if heldErr != nil || held.Ino != probe.UserNS {
		r.t.Fatalf("the launcher holds namespace inode %d (%v), want the shim's %d", held.Ino, heldErr, probe.UserNS)
	}
	if probe.Group != probe.PID {
		r.t.Errorf("the shim %d runs in process group %d, want its own", probe.PID, probe.Group)
	}
	switch {
	case r.m.cfg.MicroVM && probe.Session != session:
		r.t.Errorf("the native shim runs in session %d, want the launcher's %d", probe.Session, session)
	case !r.m.cfg.MicroVM && probe.Session != probe.PID:
		r.t.Errorf("the gVisor shim %d runs in session %d, want one of its own", probe.PID, probe.Session)
	case !r.m.cfg.MicroVM && probe.Session == session:
		r.t.Errorf("the gVisor shim runs in the launcher's session %d", session)
	}
	if auxiliary != nil {
		_, theirs, err := readGroupAndSession("/proc", auxiliary.pid)
		if err != nil || theirs == probe.Session && !r.m.cfg.MicroVM {
			r.t.Errorf("the auxiliary %d runs in session %d (%v), the gVisor shim's is %d", auxiliary.pid, theirs, err, probe.Session)
		}
	}
	if !testwait.Holds(waitBound(r.t), testwait.Poll, func() bool {
		slot, _, _ := active.report.reported()
		return slot != nil
	}) {
		_, _, refused := active.report.reported()
		r.t.Fatalf("the launcher took no slot from the isolated shim; refused %q", refused)
	}
}

// pinUserNamespace opens a descriptor of the case's own on the user namespace the launcher holds for
// active's shim, and keeps it until the case ends. The kernel gives a freed namespace's inode number
// to the next namespace it makes, so a later generation's namespace can carry the number of an ended
// one; while this descriptor holds the namespace, a later one that shows the same number is that
// namespace.
func (r *isolationRig) pinUserNamespace(active *child, probe reportProbe) {
	r.t.Helper()
	r.m.mu.Lock()
	handle := r.heldSpaceLocked(active)
	if !r.m.cfg.MicroVM {
		handle = active.signer
	}
	fd, err := -1, errors.New("no namespace is held")
	if handle != nil {
		fd, err = unix.FcntlInt(handle.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	}
	r.m.mu.Unlock()
	if err != nil {
		r.t.Fatalf("UNKNOWN: the case cannot hold generation %d's user namespace: %v", active.generation, err)
	}
	r.t.Cleanup(func() { _ = unix.Close(fd) })
	var held unix.Stat_t
	if err := unix.Fstat(fd, &held); err != nil || held.Ino != probe.UserNS {
		r.t.Fatalf("the case holds namespace inode %d (%v), want the shim's %d", held.Ino, err, probe.UserNS)
	}
}

// watchedProcess observes one process through a process descriptor, so a reused number is never read
// as the same process.
type watchedProcess struct {
	t   *testing.T
	pid int
	fd  int
}

func watchProcess(t *testing.T, pid int) *watchedProcess {
	t.Helper()
	if pid <= 0 {
		t.Fatalf("UNKNOWN: process %d cannot be watched", pid)
	}
	fd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Fatalf("watch process %d: %v", pid, err)
	}
	w := &watchedProcess{t: t, pid: pid, fd: fd}
	t.Cleanup(func() {
		_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
		_ = unix.Close(fd)
	})
	return w
}

// alive reports whether the process still runs: its descriptor is not yet readable. An interrupted
// poll is asked again, and any other answer fails the case, so neither reads as the process's end.
func (w *watchedProcess) alive() bool {
	w.t.Helper()
	for {
		fds := []unix.PollFd{{Fd: int32(w.fd), Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 0)
		switch {
		case errors.Is(err, unix.EINTR):
			continue
		case err != nil:
			w.t.Fatalf("whether process %d still runs cannot be read: %v", w.pid, err)
		case n == 0:
			return true
		case fds[0].Revents&unix.POLLIN == 0:
			w.t.Fatalf("process %d's descriptor answered %#x, which tells neither its end nor its run", w.pid, fds[0].Revents)
		}
		return false
	}
}

func requireAlive(t *testing.T, what string, w *watchedProcess) {
	t.Helper()
	if !w.alive() {
		t.Errorf("%s (process %d) has ended, want it alive", what, w.pid)
	}
}

func requireGone(t *testing.T, what string, w *watchedProcess) {
	t.Helper()
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return !w.alive() }) {
		t.Errorf("%s (process %d) still runs", what, w.pid)
	}
}

// startAuxiliary starts a process the launcher holds for itself, in its own process group of the
// launcher's session, as the launcher starts its workspace reads.
func startAuxiliary(t *testing.T, m *manager) *watchedProcess {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pid, err := m.guard.start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		m.guard.done(pid)
	})
	return watchProcess(t, pid)
}

// startForeign starts a process the launcher neither started nor holds.
func startForeign(t *testing.T) *watchedProcess {
	t.Helper()
	cmd := exec.Command("/bin/sleep", "600")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return watchProcess(t, cmd.Process.Pid)
}

// readProbe waits for the record of the probe that runs as pid.
func readProbe(t *testing.T, dir string, pid int) reportProbe {
	t.Helper()
	for _, probe := range readProbesWhere(t, dir, func(p reportProbe) bool { return p.PID == pid }) {
		return probe
	}
	t.Fatalf("no record of the probe %d", pid)
	return reportProbe{}
}

func readProbesWhere(t *testing.T, dir string, keep func(reportProbe) bool) []reportProbe {
	t.Helper()
	var kept []reportProbe
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		kept = kept[:0]
		for _, probe := range readProbes(t, dir, 0) {
			if keep(probe) {
				kept = append(kept, probe)
			}
		}
		return len(kept) > 0
	}) {
		t.Fatalf("UNKNOWN: no probe record in %s is the one the case waits for", dir)
	}
	return kept
}

// askAccess has the probe observer read the memory of target and returns its answer.
func askAccess(t *testing.T, dir string, observer, target int) string {
	t.Helper()
	ask := filepath.Join(dir, fmt.Sprintf("ask-%d", observer))
	if err := os.WriteFile(ask+".tmp", []byte(strconv.Itoa(target)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(ask+".tmp", ask); err != nil {
		t.Fatal(err)
	}
	answer := filepath.Join(dir, fmt.Sprintf("answer-%d-%d", observer, target))
	var raw []byte
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		var err error
		raw, err = os.ReadFile(answer)
		return err == nil
	}) {
		t.Fatalf("UNKNOWN: the probe %d did not answer the ask about %d", observer, target)
	}
	_ = os.Remove(answer)
	return string(raw)
}

func requireIsolationKernel(t *testing.T, microVM bool) {
	t.Helper()
	requireRoleNamespaces(t)
	if microVM {
		requireNamespaceParents(t)
	}
}

func TestControllerLaunchIsolationGVisor(t *testing.T) {
	t.Parallel()
	requireIsolationKernel(t, false)
	t.Run("legacy-start", func(t *testing.T) {
		t.Parallel()
		legacyControllerStart(t, false)
	})
	t.Run("isolation-refused", func(t *testing.T) {
		t.Parallel()
		refusedControllerIsolation(t, false)
	})
	t.Run("normal-stop", func(t *testing.T) {
		t.Parallel()
		stoppedIsolatedController(t, false, 5*time.Second)
	})
	t.Run("grace-expired", func(t *testing.T) {
		t.Parallel()
		stoppedIsolatedController(t, false, 300*time.Millisecond)
	})
	t.Run("held-auxiliary-group", func(t *testing.T) {
		t.Parallel()
		r := newIsolationRig(t, false, true)
		auxiliary := startAuxiliary(t, r.m)
		active, _, probe := r.launch(1, probeDescendantEnv+"="+strconv.Itoa(auxiliary.pid))
		r.requireIsolated(active, probe, auxiliary)
		if probe.Descendant != 0 {
			watchProcess(t, probe.Descendant)
		}
		if probe.Descendant != 0 || !strings.Contains(probe.DescendantErr, unix.EPERM.Error()) {
			t.Fatalf("the shim's descendant joining the auxiliary's group %d: process %d, %q; want the kernel's refusal across sessions",
				auxiliary.pid, probe.Descendant, probe.DescendantErr)
		}
		if members := groupMembers(t, auxiliary.pid); !slices.Equal(members, []int{auxiliary.pid}) {
			t.Fatalf("the auxiliary's process group %d holds %v, want the auxiliary alone", auxiliary.pid, members)
		}
		shim := watchProcess(t, probe.PID)
		if result := r.stopWith(1, 5*time.Second); !result.OK {
			t.Fatalf("stop generation 1: %+v", result)
		}
		requireGone(t, "the shim", shim)
		requireAlive(t, "the auxiliary", auxiliary)
		r.requireClosed(1)
		if routed := r.routedSignals(); len(routed) != 0 {
			t.Errorf("the stop took the generation route to %v; an isolated shim's stop goes to its own group", routed)
		}
		next, _, nextProbe := r.launch(2)
		r.requireIsolated(next, nextProbe, auxiliary)
		if result := r.stopWith(2, 5*time.Second); !result.OK {
			t.Fatalf("stop generation 2: %+v", result)
		}
		requireAlive(t, "the auxiliary", auxiliary)
	})
	// A deployed launcher of one role is the first process of its container's PID namespace: Run makes it
	// reap orphans, so the end of each generation drains what the shim left. The case runs as such a
	// first process, in a PID namespace of its own.
	t.Run("replace-after-drain", func(t *testing.T) {
		t.Parallel()
		t.Logf("%s", runAsPIDOne(t, "TestControllerReplaceAfterDrainGVisorPIDOneHelper"))
	})
	// A launcher that is not the container's first process has no drain of its PID namespace by Run's
	// rule, so it starts no reporting controller: no shim runs, and it holds no namespace.
	t.Run("not-first-process", func(t *testing.T) {
		t.Parallel()
		r := newIsolationRig(t, false, true)
		r.m.cfg.containerInit = func() bool { return false }
		result := r.start(r.agentCommand(1))
		if result.OK || !strings.Contains(result.Error, "only the container's first process starts a reporting controller") {
			t.Fatalf("a reporting start in a launcher that is not the container's first process: %+v, want it refused", result)
		}
		if running := r.running(); running != nil {
			t.Fatalf("the launcher runs %+v after a refused start", running)
		}
		if probes := readProbes(t, r.probes, 0); len(probes) != 0 {
			t.Fatalf("a shim ran for the refused start: %+v", probes)
		}
		r.requireClosed(1)
	})
}

// TestControllerReplaceAfterDrainGVisorPIDOneHelper is the replace-after-drain case of a gVisor
// controller as the first process of a PID namespace. The rig reaps orphans by Run's rule and runs
// Run's reaper, so the end of generation 1 ends the descendant that left its shim, and the slot, before
// generation 2 starts in a user namespace of its own.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestControllerReplaceAfterDrainGVisorPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the replace-after-drain helper is not PID 1")
	}
	r := newIsolationRig(t, false, true)
	r.m.cfg.ReapOrphans = r.m.cfg.reapsOrphans()
	if !r.m.cfg.ReapOrphans {
		t.Fatalf("a launcher of one role (roles directory %q) that is PID 1 does not reap orphans", r.m.cfg.RolesDir)
	}
	reapLikeRun(t, r.m)
	auxiliary := startAuxiliary(t, r.m)
	// The shim exits once the case watches its descendant and its slot: the drain can end them as soon
	// as the shim is gone.
	gate := filepath.Join(t.TempDir(), "exit")
	active, _, probe := r.launch(1, probeExitEnv+"="+gate, probeDescendantEnv+"=detach")
	if probe.DescendantErr != "" {
		t.Fatalf("the shim's detached descendant: %s", probe.DescendantErr)
	}
	descendant, slot := watchProcess(t, probe.Descendant), watchProcess(t, probe.Slot)
	r.pinUserNamespace(active, probe)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the end of generation 1 after its shim exits", active.done)
	if exit := r.lastExit(); exit == nil || exit.Generation != 1 || exit.Code != 0 || exit.Signal != "" {
		t.Fatalf("the launcher's last exit is %+v, want generation 1's own exit 0", exit)
	}
	r.requireClosed(1)
	r.m.mu.Lock()
	signer := active.signer
	r.m.mu.Unlock()
	if signer != nil {
		t.Errorf("the launcher still holds generation 1's signer namespace after its end")
	}
	requireGone(t, "the shim's detached descendant", descendant)
	requireGone(t, "the shim's slot", slot)
	requireAlive(t, "the auxiliary", auxiliary)
	next, _, nextProbe := r.launch(2)
	r.requireIsolated(next, nextProbe, auxiliary)
	if nextProbe.UserNS == probe.UserNS {
		t.Errorf("generation 2 runs in generation 1's user namespace %d", probe.UserNS)
	}
	if result := r.stopWith(2, 5*time.Second); !result.OK {
		t.Fatalf("stop generation 2: %+v", result)
	}
	requireAlive(t, "the auxiliary", auxiliary)
}

// reapLikeRun does for m what Run does for a launcher that reaps orphans: the test binary becomes the
// child subreaper of what it starts and takes dead orphans away at each SIGCHLD, until the case ends.
func reapLikeRun(t *testing.T, m *manager) {
	t.Helper()
	if err := adoptOrphans(); err != nil {
		t.Fatal(err)
	}
	exits := make(chan os.Signal, 1)
	signal.Notify(exits, syscall.SIGCHLD)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { reapOrphans(ctx, exits, []*manager{m}, m.guard); close(done) }()
	t.Cleanup(func() {
		signal.Stop(exits)
		cancel()
		testwait.Receive(t, "the reaper's return after the case", done)
	})
}

func TestControllerLaunchIsolationNative(t *testing.T) {
	t.Parallel()
	requireIsolationKernel(t, true)
	t.Run("legacy-start", func(t *testing.T) {
		t.Parallel()
		legacyControllerStart(t, true)
	})
	t.Run("isolation-refused", func(t *testing.T) {
		t.Parallel()
		refusedControllerIsolation(t, true)
	})
	t.Run("normal-stop", func(t *testing.T) {
		t.Parallel()
		stoppedIsolatedController(t, true, 5*time.Second)
	})
	t.Run("grace-expired", func(t *testing.T) {
		t.Parallel()
		stoppedIsolatedController(t, true, 300*time.Millisecond)
	})
	t.Run("zero-exit-unproven-sweep", func(t *testing.T) {
		t.Parallel()
		r := newIsolationRig(t, true, true)
		foreign := startForeign(t)
		r.arm(true)
		active, _, probe := r.launch(1, probeExitEnv+"=1", probeDescendantEnv+"=detach")
		if probe.DescendantErr != "" {
			t.Fatalf("the shim's detached descendant: %s", probe.DescendantErr)
		}
		descendant, slot := watchProcess(t, probe.Descendant), watchProcess(t, probe.Slot)
		testwait.Receive(t, "the launcher's failed look for what generation 1 left", active.unproven)
		// Two more looks fail while the case watches.
		if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return r.refusedSweeps() >= 3 }) {
			t.Fatalf("UNKNOWN: the launcher looked %d times for what generation 1 left, want it to look again", r.refusedSweeps())
		}
		r.m.mu.Lock()
		var held unix.Stat_t
		heldErr := errors.New("no namespace is held")
		if user := r.heldSpaceLocked(active); user != nil {
			heldErr = unix.Fstat(int(user.Fd()), &held)
		}
		r.m.mu.Unlock()
		if heldErr != nil || held.Ino != probe.UserNS {
			t.Fatalf("through the failed looks the launcher holds namespace %d (%v), want the shim's %d", held.Ino, heldErr, probe.UserNS)
		}
		select {
		case <-active.done:
			t.Fatal("generation 1 ended while no look could tell what it left")
		default:
		}
		if running := r.running(); running != active {
			t.Fatalf("the launcher runs %+v through the failed looks, want generation 1", running)
		}
		if exit := r.lastExit(); exit == nil || exit.Generation != 1 || exit.Code != 0 || exit.ScopeEnded {
			t.Fatalf("the launcher's last exit is %+v, want generation 1's exit 0 with its scope unproven", exit)
		}
		if !strings.Contains(r.log.String(), "end what is left of the role") {
			t.Errorf("the launcher's log records no failed look: %s", r.log.String())
		}
		early := r.agentCommand(2)
		early.ID = "start-2-early"
		if result := r.start(early); result.OK || !strings.Contains(result.Error, "still running") {
			t.Fatalf("a start while generation 1 may still run: %+v, want it refused", result)
		}
		requireAlive(t, "the shim's detached descendant", descendant)
		requireAlive(t, "the foreign process", foreign)
		r.requireClosed(1)

		r.arm(false)
		testwait.Receive(t, "the end of generation 1 once a look works", active.done)
		requireGone(t, "the shim's detached descendant", descendant)
		requireGone(t, "the shim's slot", slot)
		requireAlive(t, "the foreign process", foreign)
		r.m.mu.Lock()
		user := r.heldSpaceLocked(active)
		r.m.mu.Unlock()
		if user != nil {
			t.Errorf("the launcher still holds generation 1's namespace after its end")
		}
		if exit := r.lastExit(); exit == nil || exit.Generation != 1 || !exit.ScopeEnded {
			t.Errorf("the launcher's last exit is %+v, want generation 1 with its scope ended", exit)
		}
		next, _, nextProbe := r.launch(2)
		r.requireIsolated(next, nextProbe, nil)
		if result := r.stopWith(2, 5*time.Second); !result.OK {
			t.Fatalf("stop generation 2: %+v", result)
		}
	})
	t.Run("replace-after-sweep", func(t *testing.T) {
		t.Parallel()
		r := newIsolationRig(t, true, true)
		foreign := startForeign(t)
		gate := filepath.Join(t.TempDir(), "exit")
		active, _, probe := r.launch(1, probeExitEnv+"="+gate, probeDescendantEnv+"=detach")
		if probe.DescendantErr != "" {
			t.Fatalf("the shim's detached descendant: %s", probe.DescendantErr)
		}
		descendant, slot := watchProcess(t, probe.Descendant), watchProcess(t, probe.Slot)
		r.pinUserNamespace(active, probe)
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the end of generation 1 after its shim exits", active.done)
		requireGone(t, "the shim's detached descendant", descendant)
		requireGone(t, "the shim's slot", slot)
		requireAlive(t, "the foreign process", foreign)
		r.requireClosed(1)
		if exit := r.lastExit(); exit == nil || exit.Generation != 1 || exit.Code != 0 || !exit.ScopeEnded {
			t.Fatalf("the launcher's last exit is %+v, want generation 1's exit 0 with its scope ended", exit)
		}
		next, _, nextProbe := r.launch(2)
		r.requireIsolated(next, nextProbe, nil)
		if nextProbe.UserNS == probe.UserNS {
			t.Errorf("generation 2 runs in generation 1's user namespace %d", probe.UserNS)
		}
		if result := r.stopWith(2, 5*time.Second); !result.OK {
			t.Fatalf("stop generation 2: %+v", result)
		}
	})
}

func TestControllerSiblingIsolationNative(t *testing.T) {
	t.Parallel()
	requireIsolationKernel(t, true)
	// siblings starts two native controller generations, each under a manager of its own, whose shims
	// are non-dumpable and answer asks to read memory.
	siblings := func(t *testing.T) (a, b *isolationRig, pa, pb reportProbe) {
		t.Helper()
		a, b = newIsolationRig(t, true, true), newIsolationRig(t, true, true)
		_, _, pa = a.launch(1, probeSubjectEnv+"=1")
		_, _, pb = b.launch(1, probeSubjectEnv+"=1")
		for _, probe := range []reportProbe{pa, pb} {
			if probe.SubjectErr != "" || probe.Subject == 0 {
				t.Fatalf("the probe %d's subject: %d, %q", probe.PID, probe.Subject, probe.SubjectErr)
			}
		}
		own := nsInode("/proc/self/ns/user")
		if pa.UserNS == pb.UserNS || pa.UserNS == own || pb.UserNS == own {
			t.Fatalf("the two shims run in user namespaces %d and %d, the launcher in %d: want three apart", pa.UserNS, pb.UserNS, own)
		}
		return a, b, pa, pb
	}
	t.Run("live-siblings", func(t *testing.T) {
		t.Parallel()
		a, b, pa, pb := siblings(t)
		live := []*watchedProcess{watchProcess(t, pa.PID), watchProcess(t, pa.Subject), watchProcess(t, pb.PID), watchProcess(t, pb.Subject)}
		// The owner of b's namespace may read its non-dumpable shim: the check can say permitted.
		if got := memoryAccess(pb.PID); got != "permitted" {
			t.Fatalf("the launcher reading its own generation's shim %d: %s, want permitted", pb.PID, got)
		}
		for _, ask := range []struct {
			dir              string
			observer, target int
		}{{a.probes, pa.PID, pb.PID}, {a.probes, pa.PID, pb.Subject}, {b.probes, pb.PID, pa.PID}, {b.probes, pb.PID, pa.Subject}} {
			if got := askAccess(t, ask.dir, ask.observer, ask.target); got != "denied" {
				t.Errorf("the sibling generation's shim %d reading %d: %s, want denied", ask.observer, ask.target, got)
			}
		}
		for _, process := range live {
			requireAlive(t, "a subject of the two live generations", process)
		}
		if result := a.stopWith(1, 5*time.Second); !result.OK || !result.ScopeEnded {
			t.Fatalf("stop the first generation: %+v", result)
		}
		requireGone(t, "the first generation's shim", live[0])
		requireGone(t, "the first generation's subject", live[1])
		requireAlive(t, "the sibling generation's shim", live[2])
		requireAlive(t, "the sibling generation's subject", live[3])
		if result := b.stopWith(1, 5*time.Second); !result.OK || !result.ScopeEnded {
			t.Fatalf("stop the sibling generation: %+v", result)
		}
	})
	t.Run("live-same-namespace", func(t *testing.T) {
		t.Parallel()
		a, _, pa, pb := siblings(t)
		live := []*watchedProcess{watchProcess(t, pa.Subject), watchProcess(t, pb.PID)}
		got := askAccess(t, a.probes, pa.PID, pa.Subject)
		for _, process := range live {
			requireAlive(t, "a subject of the two live generations", process)
		}
		if os.Getuid() != 0 {
			t.Skipf("BLOCKED: the launcher runs as uid %d, so its shim keeps no capability in its own user namespace across exec "+
				"and cannot read a non-dumpable process there (it answered %s); the same-namespace positive needs uid 0", os.Getuid(), got)
		}
		if got != "permitted" {
			t.Fatalf("the shim %d reading the subject %d of its own namespace: %s, want permitted", pa.PID, pa.Subject, got)
		}
	})
}

// legacyControllerStart starts a controller whose installed files lack launch reporting: it runs as
// before, in the launcher's user namespace and session, with the producer's arguments and environment,
// and its stop takes the generation route.
func legacyControllerStart(t *testing.T, microVM bool) {
	t.Helper()
	r := newIsolationRig(t, microVM, false)
	active, command, probe := r.launch(1)
	session, err := unix.Getsid(0)
	if err != nil {
		t.Fatal(err)
	}
	if active.isolated || active.signer != nil || active.space != nil {
		t.Errorf("an old start is recorded as isolated: %t, signer %v, space %v", active.isolated, active.signer, active.space)
	}
	if own := nsInode("/proc/self/ns/user"); probe.UserNS != own {
		t.Errorf("the old shim runs in user namespace %d, want the launcher's %d", probe.UserNS, own)
	}
	if probe.Group != probe.PID || probe.Session != session {
		t.Errorf("the old shim %d runs in group %d and session %d, want its own group in the launcher's session %d",
			probe.PID, probe.Group, probe.Session, session)
	}
	// The launcher adds only what it added before: a direct controller's shim reaps orphans.
	if want := slices.Concat([]string{shimArgument, "--reap-orphans"}, command.Argv[2:]); !slices.Equal(probe.Args, want) {
		t.Errorf("the old shim's arguments = %q, want the producer's with the old launcher's own flag: %q", probe.Args, want)
	}
	// An old start passes the launcher's environment on as before, less only the launch chain's names.
	var inherited []string
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if slices.Contains(shimwire.ReservedLaunchNames, name) && !strings.HasPrefix(name, "LEGION_LAUNCH") {
			inherited = append(inherited, name)
		}
	}
	slices.Sort(inherited)
	reserved := slices.Sorted(slices.Values(probe.Reserved))
	if !slices.Equal(reserved, inherited) || probe.Sentinel != "caller" || len(probe.sockets()) != 0 {
		t.Errorf("the old shim was handed reserved names %q, sentinel %q and sockets %+v; want the launcher's own %q, the caller's, none",
			reserved, probe.Sentinel, probe.sockets(), inherited)
	}
	if _, _, made := r.inodes(1); made {
		t.Errorf("the launcher made a report socket for an old start")
	}
	if result := r.stopWith(1, 5*time.Second); !result.OK {
		t.Fatalf("stop generation 1: %+v", result)
	}
	if routed := r.routedSignals(); len(routed) == 0 || routed[0] != probe.PID {
		t.Errorf("the old stop signalled %v by the generation route, want the shim %d first", routed, probe.PID)
	}
}

// refusedControllerIsolation fails the isolation of a reporting controller before and after its shim
// starts: each start is refused, no shim runs and neither end of its report socket stays open. A later
// generation starts isolated.
func refusedControllerIsolation(t *testing.T, microVM bool) {
	t.Helper()
	r := newIsolationRig(t, microVM, true)
	r.m.cfg.isolateShim = func(*syscall.SysProcAttr) error { return errors.New("the case refuses this isolation") }
	if result := r.start(r.agentCommand(1)); result.OK || !strings.Contains(result.Error, "the case refuses this isolation") {
		t.Fatalf("a start whose isolation fails before its shim: %+v, want it refused", result)
	}
	if running := r.running(); running != nil {
		t.Fatalf("the launcher runs %+v after a refused start", running)
	}
	if probes := readProbes(t, r.probes, 0); len(probes) != 0 {
		t.Fatalf("a shim ran for the refused start: %+v", probes)
	}
	r.requireClosed(1)
	r.m.cfg.isolateShim = nil

	var mu sync.Mutex
	var shim *watchedProcess
	r.m.cfg.holdShim = func(pid int) (*os.File, error) {
		mu.Lock()
		defer mu.Unlock()
		shim = watchProcess(t, pid)
		return nil, errors.New("the case refuses to hold this namespace")
	}
	if result := r.start(r.agentCommand(2)); result.OK || !strings.Contains(result.Error, "the case refuses to hold this namespace") {
		t.Fatalf("a start whose isolation fails after its shim starts: %+v, want it refused", result)
	}
	mu.Lock()
	started := shim
	mu.Unlock()
	if started == nil {
		t.Fatal("UNKNOWN: the launcher never asked to hold a started shim's namespace")
	}
	if started.alive() {
		t.Errorf("the shim %d of the refused start still runs", started.pid)
	}
	if running := r.running(); running != nil {
		t.Fatalf("the launcher runs %+v after a refused start", running)
	}
	r.requireClosed(2)
	for _, probe := range readProbes(t, r.probes, 0) {
		if probe.PID == started.pid && probe.Slot != 0 {
			if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return gonePID(probe.Slot) }) {
				t.Errorf("the refused shim's slot %d still runs", probe.Slot)
			}
		}
	}
	r.m.cfg.holdShim = nil

	active, _, probe := r.launch(3)
	r.requireIsolated(active, probe, nil)
	if result := r.stopWith(3, 5*time.Second); !result.OK {
		t.Fatalf("stop generation 3: %+v", result)
	}
}

// stoppedIsolatedController stops a reporting controller with grace while a held auxiliary and a
// foreign process run. The stop reaches the shim's group and never the generation route; past the
// grace it kills. A native stop also ends the descendant that left the shim's group.
func stoppedIsolatedController(t *testing.T, microVM bool, grace time.Duration) {
	t.Helper()
	r := newIsolationRig(t, microVM, true)
	auxiliary, foreign := startAuxiliary(t, r.m), startForeign(t)
	expired := grace < time.Second
	var env []string
	if expired {
		env = append(env, probeIgnoreTermEnv+"=1")
	}
	if microVM {
		env = append(env, probeDescendantEnv+"=detach")
	}
	active, _, probe := r.launch(1, env...)
	r.requireIsolated(active, probe, auxiliary)
	shim, slot := watchProcess(t, probe.PID), watchProcess(t, probe.Slot)
	var descendant *watchedProcess
	if microVM {
		if probe.DescendantErr != "" {
			t.Fatalf("the shim's detached descendant: %s", probe.DescendantErr)
		}
		descendant = watchProcess(t, probe.Descendant)
	}
	began := time.Now()
	result := r.stopWith(1, grace)
	took := time.Since(began)
	if !result.OK || microVM && !result.ScopeEnded {
		t.Fatalf("stop generation 1: %+v; the launcher's log: %s", result, r.log.String())
	}
	if routed := r.routedSignals(); len(routed) != 0 {
		t.Errorf("the stop took the generation route to %v; an isolated shim's stop goes to its own group", routed)
	}
	requireGone(t, "the shim", shim)
	requireGone(t, "the shim's slot", slot)
	if descendant != nil {
		requireGone(t, "the shim's detached descendant", descendant)
	}
	requireAlive(t, "the auxiliary", auxiliary)
	requireAlive(t, "the foreign process", foreign)
	r.requireClosed(1)
	want := syscall.SIGTERM.String()
	if expired {
		want = syscall.SIGKILL.String()
		if took < grace {
			t.Errorf("the stop took %s, under its grace %s", took, grace)
		}
	}
	if exit := r.lastExit(); exit == nil || exit.Generation != 1 || exit.Signal != want {
		t.Errorf("the launcher's last exit is %+v, want generation 1 ended by %s", exit, want)
	}
}

// groupMembers lists the processes of process group.
func groupMembers(t *testing.T, group int) []int {
	t.Helper()
	pids, err := procPIDs("/proc")
	if err != nil {
		t.Fatal(err)
	}
	var members []int
	for _, pid := range pids {
		if theirs, _, err := readGroupAndSession("/proc", pid); err == nil && theirs == group {
			members = append(members, pid)
		}
	}
	if len(members) == 0 {
		t.Fatalf("UNKNOWN: no process of group %d was read", group)
	}
	return members
}

// gonePID reports whether pid has no live process: none, or a zombie.
func gonePID(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	end := strings.LastIndexByte(string(stat), ')')
	return end < 0 || strings.HasPrefix(strings.TrimSpace(string(stat[end+1:])), "Z")
}
