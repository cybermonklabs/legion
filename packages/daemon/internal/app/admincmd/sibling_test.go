package admincmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/programfile"
	"github.com/sjawhar/legion/daemon/internal/execfile"
)

// Capture the production resolver before TestMain supplies the in-process fixture.
var productionControllerLegionExecutable = controllerLegionExecutable

func TestControllerFindsTheSiblingLegion(t *testing.T) {
	t.Parallel()
	if os.Getenv("CONTROLLER_SIBLING_CHILD") == "1" {
		got, err := productionControllerLegionExecutable()
		if err != nil {
			t.Fatalf("controller executable: %v", err)
		}
		want := filepath.Join(filepath.Dir(os.Args[0]), "legion")
		resolvedGot, errGot := filepath.EvalSymlinks(got)
		resolvedWant, errWant := filepath.EvalSymlinks(want)
		if errGot != nil || errWant != nil || resolvedGot != resolvedWant {
			t.Fatalf("controller executable = %q (resolved %q, %v); want sibling %q (resolved %q, %v)",
				got, resolvedGot, errGot, want, resolvedWant, errWant)
		}
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The binaries sit in a directory reached through a symlink, as one under a symlinked TMPDIR
	// is: the resolver answers the path with the links resolved.
	target := t.TempDir()
	dir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(dir, "legiond")
	if err := os.Link(self, child); err != nil {
		src, err := os.Open(self)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = src.Close() }()
		if err := programfile.Write(child, os.O_EXCL, 0o700, src); err != nil {
			t.Fatal(err)
		}
	}
	if err := execfile.Write(filepath.Join(dir, "legion"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(child, "-test.run=^TestControllerFindsTheSiblingLegion$")
	cmd.Env = append(os.Environ(), "CONTROLLER_SIBLING_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("resolve sibling from copied daemon test binary: %v\n%s", err, out)
	}
}
