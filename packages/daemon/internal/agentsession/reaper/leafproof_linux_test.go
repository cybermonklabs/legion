package reaper

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// journalLines is every line the attempts journal in dir holds for one attempt, in order.
func journalLines(t *testing.T, dir string, id uuid.UUID) []attemptLine {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, attemptsName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var found []attemptLine
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var line attemptLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatalf("journal line %q: %v", lines.Text(), err)
		}
		if line.AttemptID == id {
			found = append(found, line)
		}
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

// journalLine is the one line of op the journal holds for the attempt.
func journalLine(t *testing.T, dir string, id uuid.UUID, op string) attemptLine {
	t.Helper()
	var found []attemptLine
	for _, line := range journalLines(t, dir, id) {
		if line.Op == op {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the journal holds %d %s lines for %s: %+v; want one", len(found), op, id, found)
	}
	return found[0]
}

// notAnExecutable is a file this reaper may execute that the kernel cannot run, so the clone is
// made and its exec fails inside the child.
func notAnExecutable(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "not-an-executable")
	if err := os.WriteFile(path, []byte("\x7fthis is not an executable format\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// listenBound starts a supervisor bound to a real cgroup v2 instance, so each launch is cloned
// into a call leaf of its own beneath it, or skips where the machine has no cgroup v2 delegation.
func listenBound(t *testing.T, dir string) (*Supervisor, string, uint64) {
	t.Helper()
	instance := leafCgroup(t)
	pinned, err := Pin(instance)
	if err != nil {
		t.Fatalf("Pin refused a real cgroup: %v", err)
	}
	id := pinned.KernelID
	if err := pinned.Close(); err != nil {
		t.Fatal(err)
	}
	s := listenUnbound(t, dir, 7)
	if err := s.Bind(id, instance); err != nil {
		t.Fatal(err)
	}
	return s, instance, id
}

// A clone whose exec fails inside its own call leaf leaves a durable proof that nothing of it
// runs: the leaf's kernel id is kept on the cloned line before the clone, and the failed line
// keeps that the same leaf read populated 0 once Start had reaped the child. A restarted reaper
// reads the proof back, and an executor reads it across the socket.
func TestAFailedExecInItsLeafKeepsTheLeafEmptyAcrossARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, instance, instanceID := listenBound(t, dir)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	_, err := s.startWith(id, []string{notAnExecutable(t, dir)}, dir, nullStdio(t), false)
	if err == nil {
		t.Fatal("a file in no executable format started a process")
	}
	if RefusedBeforeFork(err) {
		t.Fatalf("%v is classified as preceding the fork, but Start had already cloned", err)
	}
	got := attemptOf(s, id)
	if got == nil || got.State != StateFailed || !got.Cloned || got.Child.PID != 0 || !strings.Contains(got.ExecError, "exec format error") {
		t.Fatalf("the failed exec is recorded as %+v; want failed, cloned, no child, with its exec format error", got)
	}
	if got.LeafID == 0 || got.LeafID == instanceID || !got.LeafEmpty {
		t.Fatalf("the failed exec keeps leaf %d empty=%v; want its own leaf, not instance %d, read empty", got.LeafID, got.LeafEmpty, instanceID)
	}
	if cloned := journalLine(t, dir, id, opCloned); cloned.LeafID != got.LeafID {
		t.Fatalf("the cloned line names leaf %d; the attempt's leaf is %d", cloned.LeafID, got.LeafID)
	}
	if failed := journalLine(t, dir, id, opFailed); failed.LeafID != got.LeafID || !failed.LeafEmpty {
		t.Fatalf("the failed line is %+v; want leaf %d read empty", failed, got.LeafID)
	}
	if _, err := os.Stat(filepath.Join(instance, callLeafPrefix+id.String())); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the empty leaf of the failed exec was not retired: %v", err)
	}
	// The proof says nothing runs, never that nothing was cloned.
	if proof, err := s.NoFork(id); err != nil || proof {
		t.Fatalf("NoFork answered %v, %v for a clone; want false", proof, err)
	}
	c, err := Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	held, err := c.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	var across *Attempt
	for i := range held {
		if held[i].AttemptID == id {
			across = &held[i]
		}
	}
	if across == nil || across.LeafID != got.LeafID || !across.LeafEmpty || across.State != StateFailed {
		t.Fatalf("across the socket the failed exec is %+v; want leaf %d read empty", across, got.LeafID)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// The generation record names the instance, so the restarted reaper needs no bind.
	again := listenUnbound(t, dir, 7)
	after := attemptOf(again, id)
	if after == nil || after.State != StateFailed || !after.Cloned || after.LeafID != got.LeafID || !after.LeafEmpty {
		t.Fatalf("after a restart the failed exec is %+v; want failed, cloned, leaf %d read empty", after, got.LeafID)
	}
	if err := again.Abort(id); !errors.Is(err, ErrStarted) {
		t.Fatalf("after a restart a cloned attempt was aborted: %v", err)
	}
}

// The control: the same failed exec, but with a live process in its leaf when the leaf is read.
// The reading is populated, so nothing is proved: the failed line names the leaf and says it did
// not read empty, the leaf is kept pinned under the attempt for the drain to kill and read, and a
// restart still proves nothing. A build that kept the proof without reading the leaf, or that
// read any cgroup but this one, fails here.
//
// The kept leaf is also one the drain must read although no child of the attempt is recorded:
// callsEnded answers not ended while the process runs in it, before a restart and after one that
// pins the leaf again from the journal, and KillCalls ends that process. Restrict callsEnded's
// leaf reading to started attempts, as it was, and this fails at "callsEnded answered true".
func TestAFailedExecBesideALiveProcessInItsLeafProvesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, instance, _ := listenBound(t, dir)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	leafPath := filepath.Join(instance, callLeafPrefix+id.String())
	var planted error
	var plant *exec.Cmd
	s.beforeClone = func(uuid.UUID) {
		fd, err := unix.Open(leafPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			planted = err
			return
		}
		defer unix.Close(fd)
		inside := exec.Command("/bin/sleep", "300")
		inside.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
		if err := inside.Start(); err != nil {
			planted = err
			return
		}
		plant = inside
		t.Cleanup(func() {
			_ = inside.Process.Kill()
			_, _ = inside.Process.Wait()
			_ = os.Remove(leafPath)
		})
	}
	_, err := s.startWith(id, []string{notAnExecutable(t, dir)}, dir, nullStdio(t), false)
	if planted != nil {
		t.Fatalf("plant a live process in the call leaf: %v", planted)
	}
	if err == nil {
		t.Fatal("a file in no executable format started a process")
	}
	got := attemptOf(s, id)
	if got == nil || got.State != StateFailed || !got.Cloned || got.LeafID == 0 || got.LeafEmpty || !strings.Contains(got.ExecError, "exec format error") {
		t.Fatalf("the failed exec beside a live process is %+v; want failed with its exec format error, cloned, its leaf named, not read empty", got)
	}
	if failed := journalLine(t, dir, id, opFailed); failed.LeafID != got.LeafID || failed.LeafEmpty {
		t.Fatalf("the failed line is %+v; want leaf %d not read empty", failed, got.LeafID)
	}
	if _, err := os.Stat(leafPath); err != nil {
		t.Fatalf("the populated leaf of the failed exec was retired: %v", err)
	}
	if err := s.Seal(); err != nil {
		t.Fatal(err)
	}
	if ended, err := s.callsEnded(); err != nil || ended {
		t.Fatalf("callsEnded answered %v, %v while a process runs in a failed exec's leaf; want false, nil", ended, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	again := listenUnbound(t, dir, 7)
	if after := attemptOf(again, id); after == nil || after.State != StateFailed || after.LeafEmpty {
		t.Fatalf("after a restart the failed exec is %+v; want failed with no proof", after)
	}
	if ended, err := again.callsEnded(); err != nil || ended {
		t.Fatalf("after a restart callsEnded answered %v, %v while a process runs in a failed exec's leaf; want false, nil", ended, err)
	}
	// The kill reaches the leaf the restart pinned again, and the drain then answers ended.
	if err := again.KillCalls(); err != nil {
		t.Fatal(err)
	}
	reaped := make(chan error, 1)
	go func() {
		_, err := plant.Process.Wait()
		reaped <- err
	}()
	testwait.Receive(t, "the kill to end the process in the failed exec's leaf", reaped)
	testwait.Eventually(t, "the drain to answer that the calls ended", func() bool {
		ended, err := again.callsEnded()
		if err != nil {
			t.Logf("read the calls: %v", err)
		}
		return ended
	})
}

// A standalone reaper clones into no leaf, so its failed exec has no reading to keep: the lines
// name no leaf, the attempt proves nothing, and a restart proves nothing either. The right of
// such an attempt stays owed.
func TestAStandaloneFailedExecKeepsNoLeafProof(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.startWith(id, []string{notAnExecutable(t, dir)}, dir, nullStdio(t), false); err == nil {
		t.Fatal("a file in no executable format started a process")
	}
	got := attemptOf(s, id)
	if got == nil || got.State != StateFailed || !got.Cloned || got.LeafID != 0 || got.LeafEmpty || !strings.Contains(got.ExecError, "exec format error") {
		t.Fatalf("the standalone failed exec is %+v; want failed with its exec format error, cloned, no leaf and no proof", got)
	}
	for _, line := range journalLines(t, dir, id) {
		if line.LeafID != 0 || line.LeafEmpty {
			t.Fatalf("a standalone journal line names a leaf: %+v", line)
		}
	}
	s = restart(t, s, dir)
	if after := attemptOf(s, id); after == nil || after.State != StateFailed || after.LeafID != 0 || after.LeafEmpty {
		t.Fatalf("after a restart the standalone failed exec is %+v; want failed with no proof", after)
	}
}

// The journal's reading counts only for the leaf the cloned line named before the clone. A
// failed line that names another leaf, or none, or that did not read empty, proves nothing, and
// neither does one whose clone named no leaf.
func TestTheLeafReadingCountsOnlyForTheClonedLeaf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		cloned       uint64
		failed       uint64
		failedEmpty  bool
		wantProof    bool
		wantLeafKept uint64
	}{
		{name: "the same leaf read empty", cloned: 5, failed: 5, failedEmpty: true, wantProof: true, wantLeafKept: 5},
		{name: "another leaf read empty", cloned: 5, failed: 6, failedEmpty: true, wantLeafKept: 5},
		{name: "the same leaf read populated", cloned: 5, failed: 5, wantLeafKept: 5},
		{name: "a reading naming no leaf", cloned: 5, failed: 0, failedEmpty: true, wantLeafKept: 5},
		{name: "a clone that named no leaf", cloned: 0, failed: 5, failedEmpty: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			id := uuid.New()
			var journal strings.Builder
			for _, line := range []attemptLine{
				{AttemptID: id, Op: opClaim},
				{AttemptID: id, Op: opCloned, LeafID: tc.cloned},
				{AttemptID: id, Op: opFailed, ExecError: "exec format error", LeafID: tc.failed, LeafEmpty: tc.failedEmpty},
			} {
				body, err := json.Marshal(line)
				if err != nil {
					t.Fatal(err)
				}
				journal.Write(append(body, '\n'))
			}
			path := filepath.Join(t.TempDir(), attemptsName)
			if err := os.WriteFile(path, []byte(journal.String()), 0o600); err != nil {
				t.Fatal(err)
			}
			held, err := readAttempts(path)
			if err != nil {
				t.Fatal(err)
			}
			at := held[id]
			if at == nil || at.state != StateFailed || !at.cloned {
				t.Fatalf("the journal read back as %+v; want a failed clone", at)
			}
			if at.leafEmpty != tc.wantProof || at.leafID != tc.wantLeafKept {
				t.Fatalf("the journal read back leaf %d empty=%v; want leaf %d empty=%v", at.leafID, at.leafEmpty, tc.wantLeafKept, tc.wantProof)
			}
		})
	}
}
