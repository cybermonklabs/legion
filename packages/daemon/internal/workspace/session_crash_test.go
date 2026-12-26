package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var errInterruptedExactCheckout = errors.New("checkout interrupted by test")

type exactCheckoutFault struct {
	Runner
	afterRegister bool
	dir           string
	interrupt     func(context.Context, Command) (Result, error)
}

func (f exactCheckoutFault) Run(ctx context.Context, c Command) (Result, error) {
	if f.afterRegister && slices.Contains(c.Argv, f.dir) && commandWith(c.Argv, "jj", "workspace", "add") {
		result, err := f.Runner.Run(ctx, c)
		if err == nil && result.ExitCode == 0 {
			err = errInterruptedExactCheckout
		}
		return result, err
	}
	if c.Dir == f.dir && commandWith(c.Argv, "jj", "sparse", "reset") {
		return f.interrupt(ctx, c)
	}
	return f.Runner.Run(ctx, c)
}

func exactCrashFixture(t *testing.T) (*recordingRunner, Request, Workspace, Workspace, Checkout) {
	t.Helper()
	run := newLocalRunner(t)
	seed := pushRemoteBranch(t, run.remote, "main", "seed.txt")
	req := provisionRequest(t)
	issue, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	target := Checkout{Commit: seed, CopyKey: "crash", RequestID: "crash"}
	at, err := KeyedCopy(issue, target.CopyKey)
	if err != nil {
		t.Fatal(err)
	}
	return run, req, issue, at, target
}

func reopenCrashCase(ctx context.Context, run Runner, req Request, issue Workspace, target Checkout) (Copy, error) {
	return PrepareCheckout(ctx, run, issue, ReviewOrigin{}, CloneLock(issue.Clone), target, req.Log)
}

func TestExactCrashTornCreationRecord(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	fault := exactCheckoutFault{Runner: run, dir: at.Dir, interrupt: func(context.Context, Command) (Result, error) {
		if err := os.Truncate(filepath.Join(at.Dir, ".jj", createdFile), 0); err != nil {
			return Result{}, err
		}
		return Result{}, errInterruptedExactCheckout
	}}
	if _, err := reopenCrashCase(t.Context(), fault, req, issue, target); !errors.Is(err, errInterruptedExactCheckout) {
		t.Fatalf("failed to interrupt the first checkout: %v", err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatalf("the openable copy with a torn creation record failed to recover: %v", err)
	}
	if _, ok, err := Created(at.Dir); !ok || err != nil {
		t.Errorf("recovered creation record: present=%t err=%v", ok, err)
	}
	if _, err := os.Stat(filepath.Join(at.Dir, "seed.txt")); err != nil {
		t.Error(err)
	}
}

func TestExactCompletedCopyKeepsWorkWithATornCreationRecord(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(at.Dir, "seed.txt")
	if err := os.WriteFile(path, []byte("local commit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runSetup(t, at.Dir, "jj", "commit", "-m", "Unpublished task work")
	parent := runSetup(t, at.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id")
	if parent == "" || strings.TrimSpace(parent) == target.Commit {
		t.Fatalf("the fixture did not create its unpublished parent: %q", parent)
	}
	const draft = "uncommitted draft\n"
	if err := os.WriteFile(path, []byte(draft), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(at.Dir, ".jj", createdFile), 0); err != nil {
		t.Fatal(err)
	}
	target.Commit = strings.Repeat("a", len(target.Commit))
	target.RequestID = "relaunch"
	copy, err := reopenCrashCase(t.Context(), run, req, issue, target)
	if err != nil || copy.Dir != at.Dir {
		t.Fatalf("open the completed copy = %s, %v; want %s with its local work", copy.Dir, err, at.Dir)
	}
	if got := runSetup(t, at.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"); got != parent {
		t.Errorf("unpublished parent moved from %s to %s", parent, got)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != draft {
		t.Errorf("retained draft = %q, %v; want %q", got, err, draft)
	}
}

func TestExactCrashCompletedSparseCopyKeepsItsPatterns(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	runSetup(t, at.Dir, "jj", "sparse", "set", "--clear")
	if err := writeCheckoutMarker(at.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(at.Dir, "seed.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("attachment rematerialized the intentionally empty checkout: %v", err)
	}

	if err := writeCheckoutMarker(at.Dir); err != nil {
		t.Fatal(err)
	}
	lock := strings.TrimSpace(runSetup(t, at.Dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index.lock"))
	if err := os.WriteFile(lock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatalf("a completed copy could not attach while Git held the index lock: %v", err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Errorf("attachment removed another Git command's lock: %v", err)
	}
}

func TestExactCrashRestoresPrunedMetadataBeforeCheckingTheIndex(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if err := setExactCreationPending(at.Dir, true); err != nil {
		t.Fatal(err)
	}
	if err := registerWorkspace(t.Context(), run, at, target.Commit, nil); err != nil {
		t.Fatal(err)
	}
	worktree := strings.TrimSpace(runSetup(t, at.Dir, "git", "rev-parse", "--absolute-git-dir"))
	if filepath.Dir(worktree) != filepath.Join(at.Clone, ".git", "worktrees") {
		t.Fatalf("refusing to prune %s outside the fixture clone's worktrees", worktree)
	}
	if err := os.RemoveAll(worktree); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatalf("reopen the marked copy after Git pruned its metadata: %v", err)
	}
	if _, err := os.Stat(filepath.Join(at.Dir, "seed.txt")); err != nil {
		t.Errorf("recovered copy has no seed file: %v", err)
	}
}

func TestExactCrashCheckoutCannotSucceedWithLockedGitIndex(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	var lock string
	fault := exactCheckoutFault{Runner: run, dir: at.Dir, interrupt: func(ctx context.Context, c Command) (Result, error) {
		index := strings.TrimSpace(runSetup(t, at.Dir, "git", "rev-parse", "--path-format=absolute", "--git-path", "index"))
		before, err := os.ReadFile(index)
		if err != nil {
			return Result{}, err
		}
		result, err := run.Run(ctx, c)
		if err != nil || result.ExitCode != 0 {
			return result, err
		}
		lock = index + ".lock"
		if err := os.Rename(index, lock); err != nil {
			return Result{}, err
		}
		if err := os.WriteFile(index, before, 0o600); err != nil {
			return Result{}, err
		}
		return Result{}, errInterruptedExactCheckout
	}}
	if _, err := reopenCrashCase(t.Context(), fault, req, issue, target); !errors.Is(err, errInterruptedExactCheckout) || lock == "" {
		t.Fatalf("failed to interrupt index publication: %v", err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err == nil || !strings.Contains(err.Error(), "index.lock") {
		t.Fatalf("the copy reopened with a locked Git index: %v", err)
	}
	if marked, err := HasCheckoutMarker(at.Dir); !marked || err != nil {
		t.Fatalf("unfinished checkout marker: present=%t err=%v", marked, err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	before := commitOf(t, at.Dir, "@")
	edited := filepath.Join(at.Dir, "seed.txt")
	const draft = "tracked edit made before retry\n"
	if err := os.WriteFile(edited, []byte(draft), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	if got := commitOf(t, at.Dir, "@"); got != before {
		t.Errorf("index repair snapshotted the working copy: got %s, want %s", got, before)
	}
	if got, err := os.ReadFile(edited); err != nil || string(got) != draft {
		t.Errorf("index repair changed the tracked draft: %q, %v", got, err)
	}
	runSetup(t, at.Dir, "git", "add", "--", "seed.txt")
}

func TestExactCrashKeyedAttachmentNeedsNoRevision(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	if _, err := reopenCrashCase(t.Context(), run, req, issue, target); err != nil {
		t.Fatal(err)
	}
	attachment := Checkout{CopyKey: target.CopyKey}
	for _, open := range []func() (Copy, error){
		func() (Copy, error) { return reopenCrashCase(t.Context(), run, req, issue, attachment) },
		func() (Copy, error) { return ProvisionCheckout(t.Context(), run, req, attachment) },
	} {
		if got, err := open(); got.Dir != at.Dir || err != nil {
			t.Errorf("keyed attachment got %s, %v, want %s", got.Dir, err, at.Dir)
		}
	}
}

func TestExactCrashSharedAttachmentKeepsSparseFiles(t *testing.T) {
	t.Parallel()
	run, req, issue, _, _ := exactCrashFixture(t)
	runSetup(t, issue.Dir, "jj", "sparse", "set", "--clear")
	got, err := ProvisionCheckout(t.Context(), run, req, Checkout{})
	if got.Dir != issue.Dir || err != nil {
		t.Fatalf("shared attachment got %s, %v, want %s", got.Dir, err, issue.Dir)
	}
	if _, err := os.Stat(filepath.Join(issue.Dir, "seed.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("shared attachment changed the working copy: %v", err)
	}
}

func TestExactCrashRemovalWaitsForTheCheckoutLock(t *testing.T) {
	t.Parallel()
	run, req, issue, at, target := exactCrashFixture(t)
	holding, release := make(chan struct{}), make(chan struct{})
	fault := exactCheckoutFault{Runner: run, dir: at.Dir, interrupt: func(ctx context.Context, c Command) (Result, error) {
		close(holding)
		select {
		case <-release:
			return run.Run(ctx, c)
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := reopenCrashCase(ctx, fault, req, issue, target)
		done <- err
	}()
	select {
	case <-holding:
	case err := <-done:
		t.Fatalf("the checkout never reached the pause: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	removeCtx, cancelRemoval := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancelRemoval()
	if err := Remove(removeCtx, run, at, CloneLock(issue.Clone)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("removal did not wait for the paused checkout: %v", err)
	}
	if _, err := os.Stat(at.Dir); err != nil {
		t.Errorf("the paused checkout lost its directory: %v", err)
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the checkout failed after it was released: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := os.Stat(at.Dir + taskCopyLockSuffix); err != nil {
		t.Fatalf("the released checkout lock file should still exist: %v", err)
	}
	if err := Remove(ctx, run, at, CloneLock(issue.Clone)); err != nil {
		t.Fatalf("remove after checkout released its lock: %v", err)
	}
}
