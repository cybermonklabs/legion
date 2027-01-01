package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheRunRefusesToStartWithoutBothCheckoutsAndAnOutput(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--head", t.TempDir(), "--database-url", "postgres://localhost/postgres"},
		{"--base", t.TempDir(), "--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres", "stray"},
	} {
		var stdout, stderr bytes.Buffer
		if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), "--base, --head, --out and --database-url") {
			t.Errorf("%q: exit %d, stderr %q; want exit 2 naming what the run needs", args, exit, stderr.String())
		}
	}
}

// A malformed route is refused as the flags are read, before the run builds either side's server.
func TestTheRunRefusesAMalformedRouteBeforeItBuilds(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	args := []string{"--base", t.TempDir(), "--head", t.TempDir(), "--out", t.TempDir(), "--database-url", "postgres://localhost/postgres",
		"--route", "GET /api/v2/asks", "--route", "ANY */_test/*"}
	if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), `the route "ANY */_test/*" is not <METHOD> <pattern>`) ||
		strings.Contains(stderr.String(), "build") {
		t.Errorf("exit %d, stderr %q; want exit 2 naming the malformed route, before any build", exit, stderr.String())
	}
}

// An earlier run's files in --out would be read as this one's.
func TestTheRunRefusesAnOutputThatHoldsFiles(t *testing.T) {
	t.Parallel()
	out := t.TempDir()
	writeFile(t, out, "report.json", "{}")
	var stdout, stderr bytes.Buffer
	args := []string{"--base", t.TempDir(), "--head", t.TempDir(), "--out", out, "--database-url", "postgres://localhost/postgres"}
	if exit := run(t.Context(), args, &stdout, &stderr); exit != 2 || !strings.Contains(stderr.String(), out+" holds 1 files") {
		t.Errorf("exit %d, stderr %q; want exit 2 naming the folder", exit, stderr.String())
	}
}

// The report names each checkout by its commit, which says nothing of a file that no commit holds.
func TestACheckoutWithAChangeThatNoCommitHoldsIsRefused(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeFile(t, root, "go.mod", "module example\n")
	for _, args := range [][]string{{"init", "-q"}, {"add", "."}, {"-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "one"}} {
		if said, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, said)
		}
	}
	commit, tree, err := checkout(t.Context(), root)
	if err != nil || len(commit) != 40 || len(tree) != 40 {
		t.Fatalf("a checkout of one commit is read as %q, %q: %v", commit, tree, err)
	}
	writeFile(t, root, "later_test.go", "package example\n")
	if _, _, err := checkout(t.Context(), root); err == nil || !strings.Contains(err.Error(), filepath.Base(root)) || !strings.Contains(err.Error(), "later_test.go") {
		t.Errorf("a checkout with a file that no commit holds: %v, want it refused by the file's name", err)
	}
}
