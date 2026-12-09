package main

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

func releaseGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out))
}

func archiveRelease(t *testing.T, root, commit, out string) {
	t.Helper()
	archive := exec.Command("git", "-C", root, "archive", commit, "packages/envoy")
	extract := exec.Command("tar", "-x", "-C", out)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var problems bytes.Buffer
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		_ = pipe.Close()
		t.Fatal(err)
	}
	if err := archive.Start(); err != nil {
		_ = pipe.Close()
		_ = extract.Wait()
		t.Fatal(err)
	}
	// If tar stops early, close our reader before waiting for git's writer.
	extractErr := extract.Wait()
	_ = pipe.Close()
	archiveErr := archive.Wait()
	if archiveErr != nil || extractErr != nil {
		t.Fatalf("archive %s: git %v, tar %v: %s", commit, archiveErr, extractErr, problems.String())
	}
}
