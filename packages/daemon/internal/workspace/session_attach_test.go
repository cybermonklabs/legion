package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExactAttachmentNewCopyKeepsSparseSharedWork(t *testing.T) {
	t.Parallel()
	run, req, issue, _, target := exactCrashFixture(t)
	if err := os.WriteFile(filepath.Join(issue.Dir, "local-commit.txt"), []byte("unpushed work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSetup(t, issue.Dir, "jj", "commit", "-m", "unpushed shared work")
	runSetup(t, issue.Dir, "jj", "sparse", "set", "--clear")
	draft := filepath.Join(issue.Dir, "draft.txt")
	if err := os.WriteFile(draft, []byte("shared draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeCheckoutMarker(issue.Dir); err != nil {
		t.Fatal(err)
	}
	before, unpushed := commitOf(t, issue.Dir, "@"), commitOf(t, issue.Dir, "@-")
	if unpushed == "" || unpushed == target.Commit {
		t.Fatalf("fixture did not create an unpushed revision: %s", unpushed)
	}
	copy, err := ProvisionCheckout(t.Context(), run, req, target)
	if err != nil || copy.Dir == issue.Dir {
		t.Fatalf("seed the separate copy: %s, %v", copy.Dir, err)
	}
	if got := commitOf(t, copy.Dir, "@-"); got != target.Commit {
		t.Errorf("separate copy revision = %s, want %s", got, target.Commit)
	}
	if got := commitOf(t, issue.Dir, "@"); got != before {
		t.Errorf("seeding the separate copy moved the shared revision: got %s, want %s", got, before)
	}
	if got := commitOf(t, issue.Dir, "@-"); got != unpushed {
		t.Errorf("seeding the separate copy moved the shared copy off its unpushed commit: got %s, want %s", got, unpushed)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "shared draft\n" {
		t.Errorf("seeding the separate copy changed the shared draft: %q, %v", got, err)
	}
}

func TestExactAttachmentRequiresLinkedGitPointer(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(at.Dir, ".git")); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err == nil || !strings.Contains(err.Error(), ".git") {
		t.Fatalf("completed attachment without its Git pointer = %v, want an open error naming .git", err)
	}

	t.Run("missing linked HEAD", func(t *testing.T) {
		worktree := strings.TrimSpace(runSetup(t, issue.Dir, "git", "rev-parse", "--absolute-git-dir"))
		if err := os.Remove(filepath.Join(worktree, "HEAD")); err != nil {
			t.Fatal(err)
		}
		if _, err := ProvisionCheckout(t.Context(), run, req, Checkout{}); err == nil || !strings.Contains(err.Error(), issue.Dir) {
			t.Fatalf("shared attachment with missing Git HEAD = %v, want an open error naming %s", err, issue.Dir)
		}
	})
}

func TestExactAttachmentRefusesPendingSharedCheckout(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "main", "seed.txt")
	req := provisionRequest(t)
	issue, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	fault := exactCheckoutFault{Runner: run, dir: issue.Dir, interrupt: func(context.Context, Command) (Result, error) {
		return Result{}, errInterruptedExactCheckout
	}}
	if _, err := ProvisionCheckout(t.Context(), fault, req, Checkout{}); !errors.Is(err, errInterruptedExactCheckout) {
		t.Fatalf("failed to interrupt shared workspace creation: %v", err)
	}
	if _, err := ProvisionCheckout(t.Context(), run, req, Checkout{}); !errors.Is(err, ErrWorkspaceCheckoutPending) {
		t.Errorf("shared attachment during pending checkout = %v, want a pending checkout mismatch", err)
	}
	if _, err := os.Stat(filepath.Join(issue.Dir, "seed.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("read-only shared attachment materialized a file: %v", err)
	}
	if marked, err := HasCheckoutMarker(issue.Dir); !marked || err != nil {
		t.Errorf("shared attachment changed the pending marker: %t, %v", marked, err)
	}
}

func TestExactAttachmentKeepsLegacyCompletedSparseCopy(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	runSetup(t, at.Dir, "jj", "sparse", "set", "--clear")
	if err := os.Remove(filepath.Join(at.Dir, ".jj", exactCheckoutCompleteFile)); err != nil {
		t.Fatal(err)
	}
	if err := writeCheckoutMarker(at.Dir); err != nil {
		t.Fatal(err)
	}
	before := commitOf(t, at.Dir, "@")
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(at.Dir, "seed.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("stale legacy marker rematerialized the intentionally sparse copy: %v", err)
	}
	if got := commitOf(t, at.Dir, "@"); got != before {
		t.Errorf("legacy sparse attachment changed the revision: got %s, want %s", got, before)
	}
}
