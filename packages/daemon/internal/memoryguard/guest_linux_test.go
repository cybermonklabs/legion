//go:build linux

package memoryguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
)

func TestGuestRaisesARealChild(t *testing.T) {
	self := filepath.Join("/proc", "self", "oom_score_adj")
	start, err := readScore(self, make([]byte, 64))
	if err != nil {
		t.Skipf("the machine lacks a readable %s: %v", self, err)
	}
	if start >= raisedScore {
		t.Skipf("the machine lacks an oom_score_adj below %d: the test process runs at %d, so its child starts at the score a raise would set", raisedScore, start)
	}
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	childScore := filepath.Join("/proc", strconv.Itoa(pid), "oom_score_adj")
	if before, err := readScore(childScore, make([]byte, 64)); err != nil || before != start {
		t.Fatalf("the child %d reads oom_score_adj %d (%v) before any scan, want its parent's %d", pid, before, err, start)
	}

	h := newGuestHarness(t, "/proc", newFakeCgroup(t, cgroupV2).dir, map[int]Class{
		os.Getpid(): {Role: "implementer", Protected: true},
		pid:         {Role: "implementer"},
	}).run()
	if got, err := readScore(childScore, make([]byte, 64)); err != nil || got != raisedScore {
		t.Fatalf("the child %d reads oom_score_adj %d (%v) after one scan, want %d; the log:\n%s", pid, got, err, raisedScore, h.logged())
	}
	if got, err := readScore(self, make([]byte, 64)); err != nil || got != start {
		t.Fatalf("the test process reads oom_score_adj %d (%v) after one scan, want its starting %d", got, err, start)
	}
	if failed := h.lines("score failed"); len(failed) != 0 {
		t.Fatalf("the watch logged %q, want no failed score write", failed)
	}
}
