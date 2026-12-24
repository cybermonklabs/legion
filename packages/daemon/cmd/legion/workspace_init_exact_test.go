package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestWorkspaceInitProvisionsNamedCommitInKeyedCopy(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	const reviewRef = "refs/heads/review"
	v.commitAddingAFile(t, remote, "refs/heads/main", reviewRef, "review.txt", "first revision\n")
	commit := v.git(t, "--git-dir="+remote, "rev-parse", reviewRef)
	v.commitAddingAFile(t, remote, reviewRef, reviewRef, "later.txt", "second revision\n")
	v.provisionEnv()

	args := append(v.args("LEGION-42"), "--checkout-ref", reviewRef, "--checkout-commit", commit, "--copy-key", "review", "--request-id", "a7c6fa3c-8d72-47f4-a641-f049dbe72298")
	code, stdout, stderr := v.run(args)
	if code != 0 {
		t.Fatalf("workspace-init exit %d: %s", code, stderr)
	}
	shared := v.workspace("LEGION-42")
	line := strings.Split(strings.TrimSpace(stdout), "\n")
	keyed, _, found := strings.Cut(strings.TrimPrefix(line[len(line)-1], "workspace-init: "), " on ")
	if !found || keyed == shared || filepath.Dir(keyed) != filepath.Dir(shared) {
		t.Fatalf("workspace-init did not start a sibling copy of %s: %s", shared, stdout)
	}
	if got := v.jj(t, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", keyed); got != commit {
		t.Fatalf("keyed copy is at %s, want named commit %s", got, commit)
	}
	if got := v.jj(t, "log", "-r", "@-", "--no-graph", "-T", "description.first_line()", "--ignore-working-copy", "-R", shared); got != "seed" {
		t.Fatalf("shared copy is at %q, want seed", got)
	}
	if got := v.git(t, "-C", keyed, "rev-parse", "--git-common-dir"); filepath.Clean(filepath.Join(keyed, got)) != filepath.Join(v.clone(), ".git") && got != filepath.Join(v.clone(), ".git") {
		t.Fatalf("keyed copy uses %s, want the issue's object store", got)
	}
}

func TestWorkspaceInitSharedCopyPinsTargetWithoutReset(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	const reviewRef = "refs/heads/review"
	const request = "3e498c0b-2f46-4b59-9107-357c67d9e411"
	v.commitAddingAFile(t, remote, "refs/heads/main", reviewRef, "review.txt", "review\n")
	commit := v.git(t, "--git-dir="+remote, "rev-parse", reviewRef)
	v.provisionEnv()
	if code, _, stderr := v.run(v.args("LEGION-42")); code != 0 {
		t.Fatalf("legacy argv exit %d: %s", code, stderr)
	}
	dir := v.workspace("LEGION-42")
	before := v.git(t, "-C", dir, "rev-parse", "HEAD")
	file := filepath.Join(dir, "implementer.txt")
	if err := os.WriteFile(file, []byte("work in progress\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{reviewRef, "refs/heads/main"} {
		id := request
		if ref != reviewRef {
			id = "6c0b7f43-1d55-4e8e-9a0f-0c7d1f2b8a11"
		}
		args := append(v.args("LEGION-42"), "--checkout-ref", ref, "--checkout-commit", commit, "--request-id", id)
		code, _, stderr := v.run(args)
		if ref == reviewRef && code != 0 || ref != reviewRef && (code != workspace.InitExitCheckoutMismatch || !strings.Contains(stderr, "checkout_mismatch")) {
			t.Fatalf("workspace-init for %s: exit %d, stderr %q", ref, code, stderr)
		}
	}
	if got := v.git(t, "-C", dir, "rev-parse", "HEAD"); got != before {
		t.Fatalf("shared HEAD moved from %s to %s", before, got)
	}
	if got := v.git(t, "-C", dir, "rev-parse", "refs/legion/target/"+request); got != commit {
		t.Fatalf("shared target = %s, want %s", got, commit)
	}
	if content, err := os.ReadFile(file); err != nil || string(content) != "work in progress\n" {
		t.Fatalf("shared copy changed implementer's work: %q, %v", content, err)
	}
}
