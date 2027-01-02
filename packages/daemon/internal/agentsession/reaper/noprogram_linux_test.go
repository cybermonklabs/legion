package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

// A launch whose program cannot be opened is refused before anything is cloned, and the right it
// was granted still proves that nothing ran.
//
// The pair below is the point. Both cases fail to start a tool and neither leaves a process, but
// only the first can honestly say nothing was cloned: Go's Start clones and then execs inside the
// child, so a program that disappears before the exec produces a real process that is reaped
// immediately. ImplA9 measured exactly that under strace — the clone, the ENOENT, and this
// reaper's own wait4 — against a build where NoFork answered from the attempt's state, which both
// of these leave short of StateStarted. A durable not_started written on the second would be a
// true outcome resting on a false proof, so the second must not be reported as one.
func TestAMissingProgramIsRefusedBeforeAnythingIsCloned(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	stdio := nullStdio(t)
	_, err := s.startWith(id, []string{filepath.Join(dir, "no-such-helper")}, dir, stdio, false)
	if !errors.Is(err, ErrNoProgram) {
		t.Fatalf("a missing program was refused with %v; want ErrNoProgram", err)
	}
	if !RefusedBeforeFork(err) {
		t.Fatalf("%v is not classified as a refusal that precedes the fork", err)
	}
	proof, err := s.NoFork(id)
	if err != nil {
		t.Fatal(err)
	}
	if !proof {
		t.Fatal("the right was granted and never used, and NoFork did not prove it")
	}
}

// The control: a program that exists and that this reaper may execute, but that the kernel
// cannot run — an executable file that is no executable format. The clone happens, the exec
// fails inside the child, and the child is reaped by Start. No process survives and the call
// still did not run, but nothing proves nothing was cloned, so NoFork must say so.
func TestAProgramThatFailsToExecIsNotProofNothingWasCloned(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	notAnExecutable := filepath.Join(dir, "not-an-executable")
	if err := os.WriteFile(notAnExecutable, []byte("\x7fthis is not an executable format\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s := listenTest(t, dir, 7)
	id := uuid.New()
	if err := s.Claim(id); err != nil {
		t.Fatal(err)
	}
	stdio := nullStdio(t)
	_, err := s.startWith(id, []string{notAnExecutable}, dir, stdio, false)
	if err == nil {
		t.Fatal("a file in no executable format started a process")
	}
	if errors.Is(err, ErrNoProgram) {
		t.Fatalf("the exec failure was reported as a program that could not be opened: %v", err)
	}
	if RefusedBeforeFork(err) {
		t.Fatalf("%v is classified as preceding the fork, but Start had already cloned", err)
	}
	proof, err := s.NoFork(id)
	if err != nil {
		t.Fatal(err)
	}
	if proof {
		t.Fatal("NoFork proved nothing was cloned for an attempt whose child was cloned and reaped")
	}
}

// nullStdio is three descriptors a launch can take without a tool on the other end.
func nullStdio(t *testing.T) [stdioRights]*os.File {
	t.Helper()
	var files [stdioRights]*os.File
	for i := range files {
		f, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		files[i] = f
	}
	return files
}

// A program is trusted by where it really is, not by the name it was reached under. A symlink
// into a world-writable directory must be refused under both names: anyone who can write that
// directory can replace the program, whichever path the caller used. ReviewA45 found the first
// version trusting the symlinked name and refusing the direct one — the same file, two answers,
// and the trusted answer was the one an attacker would arrange.
func TestASymlinkedNameIsTrustedByWhereItReallyIs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	pub := filepath.Join(root, "pub")
	bin := filepath.Join(pub, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(bin, "prog")
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(pub, 0o777); err != nil {
		t.Fatal(err)
	}
	safe := filepath.Join(root, "safe")
	if err := os.Symlink(bin, safe); err != nil {
		t.Fatal(err)
	}
	direct := trustedPath(program, true)
	through := trustedPath(filepath.Join(safe, "prog"), true)
	if direct == nil {
		t.Fatal("a program under a world-writable directory was trusted by its own name")
	}
	if through == nil {
		t.Fatal("the same program was trusted through a symlink, so the check reads a different chain than the kernel")
	}
}
