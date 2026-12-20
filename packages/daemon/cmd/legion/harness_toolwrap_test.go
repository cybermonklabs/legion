package main

import (
	"bufio"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// `legion harness toolwrap` holds its tool in a process group of its own until the executor's go
// line, then runs it and records its exit. The tool's mark is checked before go, where it must be
// absent, and after, where it must be there: the one check sees both.
func TestHarnessToolwrapRunsItsToolOnlyAfterGo(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	spec := executor.Spec{
		Session: uuid.New(), Call: "call", Epoch: 1,
		Record: filepath.Join(dir, "call.json"), Output: filepath.Join(dir, "call.out"),
		Argv: []string{"sh", "-c", "touch ran; echo out; exit 4"}, Env: []string{"PATH=/usr/bin:/bin"},
		Dir: dir, Grace: 500,
	}
	line, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(legionCopy(t), "harness", "toolwrap")
	cmd.Env = append(os.Environ(), testMainEnv+"=1")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write(append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	answer, err := bufio.NewReader(stdout).ReadBytes('\n')
	if err != nil {
		t.Fatalf("toolwrap answered nothing: %v", err)
	}
	var ready struct{ PID int }
	if err := json.Unmarshal(answer, &ready); err != nil || ready.PID <= 0 {
		t.Fatalf("toolwrap answered %q, want the held tool's pid", answer)
	}
	ran := filepath.Join(dir, "ran")
	if testwait.Holds(300*time.Millisecond, testwait.Poll, func() bool { _, err := os.Stat(ran); return err == nil }) {
		t.Fatal("the tool ran before the go line")
	}
	if _, err := stdin.Write([]byte("go\n")); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("toolwrap: %v", err)
	}
	data, err := os.ReadFile(spec.Record)
	if err != nil {
		t.Fatal(err)
	}
	var rec executor.Record
	if err := json.Unmarshal(data, &rec); err != nil {
		t.Fatal(err)
	}
	out, _ := os.ReadFile(spec.Output)
	if _, err := os.Stat(ran); err != nil || rec.State != executor.StateExited || rec.ExitCode == nil || *rec.ExitCode != 4 ||
		rec.PID != ready.PID || rec.PGID != ready.PID || string(out) != "out\n" {
		t.Fatalf("record %s, output %q, mark %v; want an exited record of exit 4 for the pid toolwrap answered, its output, and the mark", data, out, err)
	}
}
