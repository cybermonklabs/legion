package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTheTopOfNoDirectoryIsRefused(t *testing.T) {
	t.Parallel()
	const want = "specgraph: the top of a clone: no directory is named, so git would read the clone of the working directory of the process"
	if top, err := cloneTop(""); err == nil || err.Error() != want || top != "" {
		t.Errorf("cloneTop of no directory = %q, %v; want %s", top, err, want)
	}
}

func TestTheTopOfACloneIsReadWithNoGitVariableOfTheProcess(t *testing.T) {
	clone, other := t.TempDir(), t.TempDir()
	for _, dir := range []string{clone, other} {
		gitIn(t, dir, "init", "-q")
	}
	below := filepath.Join(clone, "a")
	if err := os.Mkdir(below, 0o755); err != nil {
		t.Fatal(err)
	}
	want := gitIn(t, below, "rev-parse", "--show-toplevel")
	t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
	if top, err := cloneTop(below); err != nil || top != want {
		t.Errorf("cloneTop of %s with GIT_DIR naming another clone = %q, %v; want %s", below, top, err, want)
	}
}
