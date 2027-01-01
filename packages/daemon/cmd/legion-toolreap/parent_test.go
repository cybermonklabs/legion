//go:build linux

package main

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tool a launch starts is a child of the reaper binary, not of the process that asked for the
// launch. This is the case the in-process supervisor test cannot make: here the reaper is a
// separate program with its own pid, so "the parent is the reaper" and "the parent is the caller"
// are different answers. The parent is read from /proc while the child is still alive, and the
// identity is checked against the reaper's own tuple rather than against anything the child says
// about itself.
func TestTheToolsParentIsTheReaperBinaryAndNotTheCaller(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd, client := reap(t, dir, 7)
	if cmd.Process.Pid == os.Getpid() {
		t.Fatal("the reaper is this process, so this test cannot tell a reaper parent from a caller parent")
	}

	id := uuid.New()
	if err := client.Claim(id); err != nil {
		t.Fatal(err)
	}
	// The tool blocks reading its standard input, so it is held alive while its parent is read.
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, f := range []*os.File{stdinW, stdoutR, stderrR} {
			_ = f.Close()
		}
	})
	child, err := client.Launch(id, []string{"/bin/sh", "-c", `echo ready; read done`}, dir,
		[3]*os.File{stdinR, stdoutW, stderrW}, false)
	for _, f := range []*os.File{stdinR, stdoutW, stderrW} {
		_ = f.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })

	// All three streams are the caller's: the tool's output arrives here, and it is still running
	// because its standard input has not ended.
	if line, err := bufio.NewReader(stdoutR).ReadString('\n'); err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("the tool's standard output read %q, %v; want its own first line", line, err)
	}

	parent := parentOf(t, child.PID)
	if parent == os.Getpid() {
		t.Fatalf("the tool's parent is this test process %d; the reaper must be the forking process", parent)
	}
	if parent != cmd.Process.Pid {
		t.Fatalf("the tool's parent is %d; the reaper binary is %d", parent, cmd.Process.Pid)
	}

	// The reaper's own tuple, read from the live reaper over its authenticated socket, is the
	// identity an inside fork right is bound to. It must name the reaper binary, not this caller.
	identity, err := client.Identity()
	if err != nil {
		t.Fatal(err)
	}
	if identity.PID != cmd.Process.Pid {
		t.Fatalf("the reaper reports its identity as pid %d; its process is %d", identity.PID, cmd.Process.Pid)
	}
	if identity.PID == os.Getpid() {
		t.Fatal("the reaper reports this caller's pid as its own identity")
	}
	for name, got := range map[string]any{"start ticks": identity.Start, "boot id": identity.BootID, "pid namespace": identity.PIDNS, "cgroup namespace": identity.CgroupNS} {
		if got == nil || got == "" || got == uint64(0) {
			t.Fatalf("the reaper's identity names no %s, so a reused pid could match it", name)
		}
	}

	// The child was still alive while its parent was read, so the parent is the real one and not
	// whoever adopted an exited child.
	if err := syscall.Kill(child.PID, 0); err != nil {
		t.Fatalf("the tool ended before its parent was read, so the reading proves nothing: %v", err)
	}
	if _, err := io.WriteString(stdinW, "go\n"); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the tool to finish once its input arrives", func() bool {
		return syscall.Kill(child.PID, 0) != nil
	})
}

// parentOf reads a process's parent from /proc, which is the kernel's answer rather than the
// process's own claim about itself.
func parentOf(t *testing.T, pid int) int {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		t.Fatalf("read the tool's state: %v", err)
	}
	// The command name is in brackets and may hold spaces, so the fields after it are counted
	// from the last bracket: state, then parent.
	after := strings.Fields(string(body[strings.LastIndexByte(string(body), ')')+1:]))
	if len(after) < 2 {
		t.Fatalf("the tool's state names no parent: %q", body)
	}
	parent, err := strconv.Atoi(after[1])
	if err != nil {
		t.Fatal(err)
	}
	return parent
}
