package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestHarnessExecsItsSibling(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	legion := filepath.Join(dir, "legion")
	if err := copyFixtureExecutable(fixtureExecutable(t, "LEGION_TEST_FIXTURE_CLI"), legion); err != nil {
		t.Fatal(err)
	}
	// The CLI fixture reads adjacent wait bounds; an empty file keeps the product's bounds.
	if err := os.WriteFile(legion+".deadline", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	sibling := filepath.Join(dir, "legion-harness")
	missing := exec.CommandContext(testwait.Context(t), legion, "harness", "--help")
	if out, err := missing.CombinedOutput(); missing.ProcessState == nil || missing.ProcessState.ExitCode() != 1 || !bytes.Contains(out, []byte(sibling)) {
		t.Fatalf("missing sibling: %v, %q; want exit 1 naming %s", err, out, sibling)
	}

	const body = `#!/bin/sh
read -r input
printf '%s\n' "$$" "$LEGION_HANDOFF_TEST" "$input" "$@"
printf '%s\n' 'diagnostic' >&2
exit 37
`
	if err := execfile.Write(sibling, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), legion, "harness", "run", "--example", "two words", "", "--", "-x")
	cmd.Env = append(os.Environ(), "LEGION_HANDOFF_TEST=preserved")
	cmd.Stdin = strings.NewReader("from stdin\n")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 37 {
		t.Fatalf("handoff: %v, stderr %q; want exit 37", err, stderr.String())
	}
	want := "preserved\nfrom stdin\nharness\nrun\n--example\ntwo words\n\n--\n-x\n"
	pid, rest, _ := strings.Cut(stdout.String(), "\n")
	if pid != strconv.Itoa(cmd.Process.Pid) {
		t.Errorf("sibling PID %q, want original PID %d", pid, cmd.Process.Pid)
	}
	if rest != want || stderr.String() != "diagnostic\n" {
		t.Errorf("handoff stdout %q, stderr %q; want %q and diagnostic", rest, stderr.String(), want)
	}
}
