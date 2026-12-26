package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestSharedCheckoutRejectsLinkedOwnerBeforeWriting(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	place, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	owner := filepath.Dir(filepath.Dir(place.Dir))
	if err := os.MkdirAll(filepath.Dir(owner), 0o700); err != nil {
		t.Fatal(err)
	}
	sibling := t.TempDir()
	if err := os.Symlink(sibling, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionCheckout(t.Context(), run, req, Checkout{}); err == nil {
		t.Error("shared checkout accepted a linked owner directory")
	}
	entries, err := os.ReadDir(sibling)
	if err != nil || len(entries) != 0 {
		t.Fatalf("the rejected checkout wrote through the owner link: entries=%v, error=%v", entries, err)
	}
}

func TestOutsideRepositoryAttachmentKeepsAnOpenSparseWorkspace(t *testing.T) {
	t.Parallel()
	run, req, issue, _, _ := exactCrashFixture(t)
	runSetup(t, issue.Dir, "jj", "sparse", "set", "--clear")
	draft := filepath.Join(issue.Dir, "draft.txt")
	if err := os.WriteFile(draft, []byte("outside draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(issue.Dir, "seed.txt")
	if _, err := os.Lstat(seed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the sparse control still has its unselected file: %v", err)
	}
	before := commitOf(t, issue.Dir, "@-")
	got, err := ProvisionOutsideRepository(t.Context(), run, req, Checkout{RequestID: "outside-shared"})
	if err != nil || got.Dir != issue.Dir {
		t.Fatalf("attach outside shared workspace = %s, %v; want %s", got.Dir, err, issue.Dir)
	}
	if _, err := os.Lstat(seed); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("attaching the outside workspace materialized an unselected file: %v", err)
	}
	if got := commitOf(t, issue.Dir, "@-"); got != before {
		t.Errorf("the outside workspace's parent moved from %s to %s", before, got)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "outside draft\n" {
		t.Errorf("the outside draft = %q, %v; want its original bytes", got, err)
	}
	if err := os.Rename(filepath.Join(issue.Dir, ".jj"), filepath.Join(issue.Dir, "held-jj")); err != nil {
		t.Fatal(err)
	}
	if _, err := ProvisionOutsideRepository(t.Context(), run, req, Checkout{RequestID: "outside-shared"}); !errors.Is(err, ErrWorkspaceUnopenable) || !strings.Contains(err.Error(), issue.Dir) {
		t.Errorf("attach damaged outside shared workspace = %v; want workspace_unopenable for %s", err, issue.Dir)
	}
}

func TestConfirmedOutsideRepositoryCreatesItsAbsentSharedWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "main", "seed.txt")
	req := provisionRequest(t)
	place, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(place.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("before provisioning %s = %v, want an absent copy", place.Dir, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	got, err := ProvisionOutsideRepository(ctx, run, req, Checkout{RequestID: "outside-shared"})
	if err != nil || got.Dir != place.Dir {
		t.Fatalf("provision absent outside shared workspace = %s, %v; want %s", got.Dir, err, place.Dir)
	}
	if _, err := os.ReadFile(filepath.Join(got.Dir, "seed.txt")); err != nil {
		t.Fatalf("the outside shared workspace has no checked-out seed: %v", err)
	}
}

func TestConfirmedOutsideRepositoryWaitsForSharedBootstrap(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	pushRemoteBranch(t, run.remote, "main", "seed.txt")
	req := provisionRequest(t)
	place, err := Location(req.StateDir, req.Repo, req.Issue)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	var launches sync.WaitGroup
	defer func() {
		cancel()
		launches.Wait()
	}()
	enter, resume := make(chan struct{}), make(chan struct{})
	first, second := make(chan error, 1), make(chan error, 1)
	blocked := exactCheckoutFault{Runner: run, dir: place.Dir, interrupt: func(ctx context.Context, command Command) (Result, error) {
		close(enter)
		select {
		case <-ctx.Done():
			return Result{}, ctx.Err()
		case <-resume:
			return run.Run(ctx, command)
		}
	}}
	launches.Add(1)
	go func() {
		defer launches.Done()
		_, err := ProvisionOutsideRepository(ctx, blocked, req, Checkout{RequestID: "outside-first"})
		first <- err
	}()
	select {
	case <-ctx.Done():
		t.Fatal("the first launch never reached its checkout")
	case <-enter:
	}

	waited := make(chan struct{}, 1)
	req2 := req
	req2.Log = func(message string) {
		if strings.Contains(message, "holds its lock") {
			select {
			case waited <- struct{}{}:
			default:
			}
		}
	}
	launches.Add(1)
	go func() {
		defer launches.Done()
		_, err := ProvisionOutsideRepository(ctx, run, req2, Checkout{RequestID: "outside-second"})
		second <- err
	}()
	select {
	case err := <-second:
		t.Fatalf("the second launch returned while the first was checking out: %v", err)
	case <-ctx.Done():
		t.Fatal("the second launch never waited for the working-copy lock")
	case <-waited:
		close(resume)
	}
	for name, result := range map[string]<-chan error{"first": first, "second": second} {
		if err := <-result; err != nil {
			t.Fatalf("the %s launch returned %v", name, err)
		}
	}
	if _, err := os.ReadFile(filepath.Join(place.Dir, "seed.txt")); err != nil {
		t.Fatalf("the shared workspace has no checked-out seed: %v", err)
	}
}

func TestConfirmedOutsideRepositoryKeepsItsSeparateCopyWithoutTheSharedCopy(t *testing.T) {
	t.Parallel()
	run, req, issue, _, target := exactCrashFixture(t)
	copy, err := ProvisionCheckout(t.Context(), run, req, target)
	if err != nil {
		t.Fatal(err)
	}
	draft := filepath.Join(copy.Dir, "draft.txt")
	if err := os.WriteFile(draft, []byte("outside task draft\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(issue.Dir, ".git")); err != nil {
		t.Fatal(err)
	}
	provisioned, err := ProvisionOutsideRepository(t.Context(), run, req, target)
	if err != nil || provisioned.Dir != copy.Dir {
		t.Fatalf("attach outside task without the shared Git pointer = %s, %v; want the existing task copy %s", provisioned.Dir, err, copy.Dir)
	}
	if got, err := os.ReadFile(draft); err != nil || string(got) != "outside task draft\n" {
		t.Fatalf("the separate draft = %q, %v; want its original bytes", got, err)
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
	_, err := reopenCrashCase(t.Context(), run, req, issue, target)
	var unopenable interface{ WorkspaceOpenPath() string }
	if !errors.As(err, &unopenable) || unopenable.WorkspaceOpenPath() != at.Dir || !strings.Contains(err.Error(), ".git") {
		t.Fatalf("completed attachment without its Git pointer = %v, want a workspace-open failure for %s naming .git", err, at.Dir)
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
