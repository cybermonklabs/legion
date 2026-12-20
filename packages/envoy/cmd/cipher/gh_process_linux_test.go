//go:build linux

// packages/envoy/cmd/cipher/gh_process_linux_test.go
//
// The parent-death signal agent-secrets gh gives the gh it starts (gh_process.go, runGhOnce, through
// procgroup.EndWithParent). Linux-only: no other platform has the signal.
package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestGhDiesWithAStepThatIsKilled: a step killed outright (SIGKILL, which it cannot catch and so
// cannot forward) leaves no gh behind: the kernel sends gh the parent-death signal, and gh, whose
// sleep would otherwise last 300 s, is gone within Eventually's minute. The control is in the same
// run: gh is alive while the step is, which is what makes its death afterwards mean something.
func TestGhDiesWithAStepThatIsKilled(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "sleep"), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "run", "watch", "9")...)
	testwait.Until(t, "the fake gh to say it started (what it recorded so far)", func() (string, bool) {
		said := gh.file("signals")
		return said, strings.Contains(said, "started") || c.ended()
	})
	if c.ended() {
		t.Fatalf("the step ended before gh started: stderr %q", c.stderr.String())
	}
	runs := gh.runs(t)
	if len(runs) != 1 || runs[0].pid == 0 {
		t.Fatalf("gh ran %d times and recorded pid %v, want one run with its pid", len(runs), runs)
	}
	alive := func() bool { return processRuns(runs[0].pid) }
	if !alive() {
		t.Fatalf("gh (pid %d) is not alive while the step runs, so its death after the kill would say nothing", runs[0].pid)
	}
	if err := c.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	c.end(t)
	testwait.Eventually(t, "gh to be gone after the step was killed, well before its 300 s sleep ends", func() bool { return !alive() })
}

// processRuns reports whether pid names a process that has not ended: one that answers signal 0
// and is no zombie, which answers signal 0 until its new parent reaps it.
func processRuns(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	// The state follows the command's closing parenthesis: "pid (comm) S ...".
	end := strings.LastIndexByte(string(stat), ')')
	return end < 0 || end+2 >= len(stat) || (stat[end+2] != 'Z' && stat[end+2] != 'X')
}
