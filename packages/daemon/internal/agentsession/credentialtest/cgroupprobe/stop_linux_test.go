package cgroupprobe

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
)

// stopRealSession is the positive end to end: a real reaper of its own generation, a tool held
// alive inside the session's delegated cgroup with a descendant of its own, an independent
// process outside it, then the whole stop — kill the group, read emptiness under the log's drain
// challenge through the pinned descriptor, and see the challenge echoed in what is reported.
//
// Everything here is real: a delegated cgroup v2 subtree, a separate reaper process, a held
// descendant, and an outside survivor. The one thing it must never do is end a process that is
// not the session's, so the outside survivor is checked alive afterwards and its state read, not
// merely its pid signalled.
func stopRealSession(t *testing.T) {
	t.Helper()
	const root = "/sys/fs/cgroup"
	var fs unix.Statfs_t
	if err := unix.Statfs(root, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		t.Fatalf("need cgroup v2 at %s: type=%#x error=%v", root, fs.Type, err)
	}
	binary := os.Getenv("LEGION_TEST_TOOLREAP")
	if binary == "" {
		t.Fatal("LEGION_TEST_TOOLREAP names no reaper binary, so this cannot test the real one")
	}

	leaf := makeLeaf(t, root, "legion-stop-")
	dir := t.TempDir()
	socket := filepath.Join(dir, "reap.sock")

	// The reaper is a separate process of its own generation, as a session's is.
	const generation = int64(1)
	reaperCmd := exec.Command(binary, "--socket", socket, "--generation", strconv.FormatInt(generation, 10))
	reaperCmd.Stderr = os.Stderr
	if _, err := orphans.Start(reaperCmd); err != nil {
		t.Fatal(err)
	}
	reaperGone := make(chan struct{})
	go func() { _ = reaperCmd.Wait(); close(reaperGone) }()
	t.Cleanup(func() {
		_ = reaperCmd.Process.Signal(syscall.SIGTERM)
		<-reaperGone
	})

	client := dialWithin(t, socket, generation, 10*time.Second)
	defer client.Close()
	pinned, err := reaper.Pin(leaf)
	if err != nil {
		t.Fatalf("pin the session's cgroup: %v", err)
	}
	defer pinned.Close()
	if err := client.Bind(pinned.KernelID, leaf); err != nil {
		t.Fatalf("bind the session's cgroup to its reaper: %v", err)
	}

	// An independent process outside the session. A group kill that reached it would be ending
	// something no session owns, which is the failure this whole design exists to prevent.
	outside := exec.Command("/bin/sleep", "300")
	if err := outside.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = outside.Process.Kill(); _ = outside.Wait() })

	// The tool: held alive on its standard input, and it forks a descendant of its own, so the
	// kill has to reach more than the process the reaper started.
	attempt := uuid.New()
	if err := client.Claim(attempt); err != nil {
		t.Fatal(err)
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, f := range []*os.File{stdinW, outR, errR} {
			_ = f.Close()
		}
	})
	child, err := client.Launch(attempt,
		[]string{"/bin/sh", "-c", `/bin/sleep 300 & echo $!; read done`}, dir,
		[3]*os.File{stdinR, outW, errW}, false)
	for _, f := range []*os.File{stdinR, outW, errW} {
		_ = f.Close()
	}
	if err != nil {
		t.Fatalf("launch the tool through its reaper: %v", err)
	}
	descendant := readPID(t, outR)
	if descendant == child.PID {
		t.Fatal("the tool reported itself as its own descendant")
	}

	// Membership before the kill: the tool and its descendant are in a leaf of the session's
	// instance, which is the difference the whole case rests on. The leaf is the reaper's, not
	// this test's: nothing here writes cgroup.procs.
	toolCgroup, descendantCgroup := cgroupOf(t, child.PID), cgroupOf(t, descendant)
	if toolCgroup != descendantCgroup {
		t.Fatalf("the tool is in %q and its descendant in %q; a descendant must inherit the leaf", toolCgroup, descendantCgroup)
	}
	// The call leaf's name is the reaper's own convention; the test asserts its shape rather
	// than reconstructing the path, so a tool left in the session instance itself fails here.
	if !strings.Contains(toolCgroup, "/call-") {
		t.Fatalf("the tool is in %q, which is not a call leaf of the session's instance", toolCgroup)
	}
	if !strings.Contains(toolCgroup, filepath.Base(leaf)+"/") {
		t.Fatalf("the tool's cgroup %q is not under the session instance %q", toolCgroup, leaf)
	}
	// The reaper itself must NOT be in the leaf that is about to be ended, or the kill would end
	// the witness and there would be nobody left to report.
	if reaperCgroup := cgroupOf(t, reaperCmd.Process.Pid); reaperCgroup == toolCgroup {
		t.Fatalf("the reaper is in the call leaf %q it will end; its own kill would end it", reaperCgroup)
	}
	if empty, err := pinned.Empty(); err != nil || empty {
		t.Fatalf("the session's cgroup read empty=%v, %v while its tool runs", empty, err)
	}

	// Seal admission before anything is ended: a reading taken while another call could still be
	// launched proves nothing about the moment after it.
	if err := client.Seal(); err != nil {
		t.Fatalf("seal admission: %v", err)
	}
	// The challenge is this test's own, not one the log issued: what it proves is that a
	// challenge naming another request is refused, with a difference the test introduced.
	challenge := reaper.Challenge{
		DrainID: uuid.NewString(), Cutoff: 11, Generation: generation,
		RequestSeq: 3, InstanceID: pinned.KernelID,
	}
	if err := client.Kill(); err != nil {
		t.Fatalf("ask the reaper to end its calls: %v", err)
	}
	var seen reaper.Observation
	deadline := time.Now().Add(20 * time.Second)
	for {
		seen, err = client.Report(challenge, generation, 3)
		if err != nil {
			t.Fatalf("the reaper's challenged observation: %v", err)
		}
		if seen.Empty || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !seen.Empty {
		t.Fatal("the session's cgroup never read empty after its group was killed")
	}
	if seen.Challenge != challenge || seen.InstanceID != pinned.KernelID {
		t.Fatalf("the observation is %+v; it must echo the challenge and name the pinned instance %d", seen, pinned.KernelID)
	}

	// Both of the session's processes are gone, and the one outside it is not.
	for name, pid := range map[string]int{"the tool": child.PID, "its descendant": descendant} {
		if syscall.Kill(pid, 0) == nil {
			t.Fatalf("%s survived the group kill", name)
		}
	}
	requireRunning(t, outside.Process.Pid, "the process outside the session")

	// The reaper is still there to report: it must not be killed before it can answer, and it
	// answers the same observation for the same drain however often it is asked.
	again, err := client.Report(challenge, generation, 3)
	if err != nil {
		t.Fatalf("the reaper did not survive to repeat its report: %v", err)
	}
	if again != seen {
		t.Fatalf("the same drain was answered %+v then %+v; a retry must repeat the first report", seen, again)
	}
	// A challenge for another request is refused, so a reading cannot be relabelled.
	stale := challenge
	stale.RequestSeq = 4
	if _, err := client.Report(stale, generation, 4); !errors.Is(err, reaper.ErrChallengeBinding) {
		t.Fatalf("a challenge for another request was accepted: %v", err)
	}
	t.Logf("tool %d and descendant %d ended in cgroup %d; outside %d alive; drain %s echoed",
		child.PID, descendant, pinned.KernelID, outside.Process.Pid, challenge.DrainID)
}

func dialWithin(t *testing.T, socket string, generation int64, within time.Duration) *reaper.Client {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		client, err := reaper.Dial(socket, generation)
		if err == nil {
			return client
		}
		if time.Now().After(deadline) {
			t.Fatalf("the reaper did not answer on %s: %v", socket, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// readPID reads the pid the tool prints for the descendant it forked.
func readPID(t *testing.T, r *os.File) int {
	t.Helper()
	buf := make([]byte, 64)
	n, err := r.Read(buf)
	if err != nil {
		t.Fatalf("read the descendant's pid: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(buf[:n])))
	if err != nil {
		t.Fatalf("the tool printed %q, not a pid", buf[:n])
	}
	return pid
}

// cgroupOf is the cgroup a process is in, as the kernel names it.
func cgroupOf(t *testing.T, pid int) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cgroup"))
	if err != nil {
		t.Fatalf("read the cgroup of %d: %v", pid, err)
	}
	for _, line := range strings.Split(string(body), "\n") {
		if rest, found := strings.CutPrefix(line, "0::"); found {
			return strings.TrimSpace(rest)
		}
	}
	t.Fatalf("process %d names no cgroup v2 membership", pid)
	return ""
}

// requireRunning fails unless the pid is a live process, read from /proc rather than inferred
// from a signal, so a zombie is not taken for a survivor.
func requireRunning(t *testing.T, pid int, what string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatalf("%s is gone: %v", what, err)
	}
	fields := strings.Fields(string(body[strings.LastIndexByte(string(body), ')')+1:]))
	if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
		t.Fatalf("%s is not running: state %q", what, fields)
	}
}
