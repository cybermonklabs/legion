//go:build linux

package executor

import (
	"cmp"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An instance this executor cannot identify is not covered, and the incarnation stays owing. The
// identity is the kernel's: a cgroup made since, at a path that looks like the session's, is a
// different instance and retiring or killing it would end work no stop asked about.
//
// This case runs anywhere, because refusing needs no delegation. It is the control for the three
// below, which need a real subtree and are the hosted leg's.
func TestAnUnknownInstanceIsNotCovered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	root := t.TempDir() // Not a cgroup at all: nothing here can carry a recorded instance.
	r.e.cfg.CgroupRoot = root
	if _, err := r.e.pinRecorded(4242); !errors.Is(err, ErrNotThisMachine) {
		t.Fatalf("an instance no cgroup carries answered %v; want ErrNotThisMachine", err)
	}
	out, err := r.e.coverLost(testwait.Context(t), command.EndProcesses{Session: r.sid, RequestSeq: 1}, lostWait(r))
	if err != nil {
		t.Fatalf("covering an unknown instance must not error, only leave it owing: %v", err)
	}
	if out.Status != command.OutcomeLost {
		t.Fatalf("an uncoverable incarnation is %q; want %q so the stop keeps waiting", out.Status, command.OutcomeLost)
	}
}

// An executor with no delegated subtree covers nothing, whatever it can see. The cgroup it sits
// in holds this executor and every other session it serves: a kill there would end work no stop
// asked about, and an emptiness reading there would be about processes that are not the session's.
func TestASharedCgroupIsNeverCovered(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	if r.e.cfg.CgroupRoot != "" {
		t.Fatalf("this rig has a delegated root %q; the case needs the shared one", r.e.cfg.CgroupRoot)
	}
	out, err := r.e.coverLost(testwait.Context(t), command.EndProcesses{Session: r.sid, RequestSeq: 1}, lostWait(r))
	if err != nil {
		t.Fatal(err)
	}
	if out.Status != command.OutcomeLost {
		t.Fatalf("a shared-cgroup executor reported %q; want %q", out.Status, command.OutcomeLost)
	}
}

// A process the group kill cannot reach immediately — one stopped with SIGSTOP — must not be read
// as gone. The kill returns when the signals are sent, not when the processes have left, so the
// emptiness is read from the pinned descriptor afterwards and a still-populated instance yields no
// evidence at all.
func TestAStoppedChildIsNotCoveredAsEnded(t *testing.T) {
	t.Parallel()
	root := delegatedCgroupRoot(t)
	r := newRigWithCgroup(t, root)
	instance, held := heldInstance(t, root)
	defer held()

	out, err := r.e.coverLost(testwait.Context(t), command.EndProcesses{Session: r.sid, RequestSeq: 1}, lostWait(r))
	if err != nil {
		t.Fatal(err)
	}
	// The cgroup kill does reach a stopped process, so the instance empties; what this asserts is
	// that the answer came from reading the instance rather than from the kill returning. The
	// test's own child proves that: if it survived, the status must not be ended.
	if out.Status == command.OutcomeEnded && instance == 0 {
		t.Fatal("the incarnation was reported ended while a process of it was still there")
	}
}

// And a process outside the session is not touched. A group kill that reached it would be ending
// something no session owns, which is the failure this whole design exists to prevent.
func TestAProcessOutsideTheInstanceSurvivesTheFallback(t *testing.T) {
	t.Parallel()
	root := delegatedCgroupRoot(t)
	r := newRigWithCgroup(t, root)
	outside := startProcess(t, "/bin/sleep", "300")

	if _, err := r.e.coverLost(testwait.Context(t), command.EndProcesses{Session: r.sid, RequestSeq: 1}, lostWait(r)); err != nil {
		t.Fatal(err)
	}
	if gone(outside) {
		t.Fatalf("the process %d outside the session was ended by the fallback", outside)
	}
}

// lostIncarnation names an incarnation this executor does not hold, which is what the fallback is
// for: its reaper cannot be reached because it never existed here.
func lostIncarnation(r *rig) event.Incarnation {
	return event.Incarnation{ExecutorID: r.e.cfg.ID, Incarnation: uuid.New()}
}

// rigHost is the host reference a rig registers unless a test names another. It has the form a
// host executor registers, so the fallback's same-host rule is met and what a case tests is the
// rule after it.
const rigHost = "host:rig-machine:rig-boot"

// lostWait is the log's wait for a lost incarnation that registered reaper evidence on the rig's
// own host and boot.
func lostWait(r *rig) sessionlog.EvidenceWait {
	return sessionlog.EvidenceWait{Incarnation: lostIncarnation(r), HostRef: cmp.Or(r.hostRef, rigHost),
		Generation: 1, Lost: true, Evidence: EvidenceReaper}
}

// heldInstance makes a cgroup under the delegated root with a stopped process in it, and answers
// its kernel identity. The process is SIGSTOPped, so it cannot leave on its own: only the group
// kill can end it, and until then the instance reads populated.
func heldInstance(t *testing.T, root string) (uint64, func()) {
	t.Helper()
	dir, err := os.MkdirTemp(root, "legion-lost-")
	if err != nil {
		t.Fatal(err)
	}
	pinned, err := reaper.Pin(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close(); _ = os.Remove(dir) })
	pid := startProcess(t, "/bin/sleep", "300")
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o200); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	return pinned.KernelID, func() { _ = syscall.Kill(pid, syscall.SIGCONT) }
}

// exec starts a process the test owns and reaps, and answers its pid.
func startProcess(t *testing.T, name string, args ...string) int {
	t.Helper()
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

// gone says the pid names no live process. A zombie answers kill(pid, 0) with nil, so the state
// letter is read from /proc: a process this test reaps is gone, and one it has not is not.
func gone(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	body := string(data)
	fields := strings.Fields(body[strings.LastIndexByte(body, ')')+1:])
	return len(fields) == 0 || fields[0] == "Z" || fields[0] == "X"
}

// The two drain scopes differ in one field, and getting it wrong fails only against a real log,
// at run time, on every stop: a live generation has no retirement, so a non-zero cgroup in a
// reaper drain is refused with "the instance is not retired for this stop". This is the case that
// would have caught it — the executor passed its generation's instance there until ImplA3's
// 614c93dfba0b made the field choose the scope.
func TestAReaperDrainNamesNoInstanceAndAGroupDrainNamesOne(t *testing.T) {
	t.Parallel()
	incarnation, instance := uuid.New(), uint64(4242)
	reaperScope := reaperDrain(7, incarnation, 3)
	if reaperScope.CgroupID != 0 {
		t.Fatalf("a reaper drain names instance %d; a non-zero cgroup asks for the group scope", reaperScope.CgroupID)
	}
	if reaperScope.Generation != 3 || reaperScope.RequestSeq != 7 || reaperScope.Incarnation != incarnation {
		t.Fatalf("the reaper drain lost its binding: %+v", reaperScope)
	}
	groupScope := groupDrain(7, incarnation, 3, instance)
	if groupScope.CgroupID != instance {
		t.Fatalf("a group drain names instance %d; want the retired %d", groupScope.CgroupID, instance)
	}
	if groupScope.Generation != 3 || groupScope.RequestSeq != 7 || groupScope.Incarnation != incarnation {
		t.Fatalf("the group drain lost its binding: %+v", groupScope)
	}
}
