package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixturegit"
)

// A pod's later start of a task that names another revision opens the copy the task already has.
// The copy keeps the revision it is at, its files and its unpushed commit: the newly named revision
// moves nothing, and the start succeeds. Only a copy that cannot be opened is a checkout mismatch,
// named by the requested revision, and what stands at that path is left as it was.
func TestAPodTaskCopyStartedAgainAtAnotherRevisionKeepsItsWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	first := pushRemoteBranch(t, run.remote, "first-source", "first.txt")
	second := pushRemoteBranch(t, run.remote, "second-source", "second.txt")
	fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "--branch", "first-source", "--branch", "second-source", "--ignore-working-copy", "-R", issue.Clone)
	open := func(name, revision string) (Workspace, error) {
		return ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, revision, req.Origin, req.Log)
	}

	const name = "legion/WIDGETS-42.d"
	made, err := open(name, first)
	if err != nil {
		t.Fatalf("the first start at %s: %v", first, err)
	}
	if made.Dir == issue.Dir {
		t.Fatalf("the task's copy is the issue's shared copy %s, want a separate one", issue.Dir)
	}
	head := func() string {
		t.Helper()
		return strings.TrimSpace(runSetup(t, made.Dir, "git", "rev-parse", "HEAD"))
	}
	if got := head(); got != first {
		t.Fatalf("the new copy starts at %s, want the named revision %s", got, first)
	}
	runSetup(t, made.Dir, "git", "switch", "-c", "local-work")
	runSetup(t, made.Dir, "git", "commit", "--allow-empty", "-m", "Unpushed work")
	unpushed := head()
	const dirty, unsaved = "a local change after the unpushed commit\n", "a file no commit holds\n"
	if err := os.WriteFile(filepath.Join(made.Dir, "first.txt"), []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(made.Dir, "unsaved.txt"), []byte(unsaved), 0o600); err != nil {
		t.Fatal(err)
	}

	again, err := open(name, second)
	if err != nil || again.Dir != made.Dir {
		t.Fatalf("the start at another revision %s returned %q (%v), want the task's copy %s", second, again.Dir, err, made.Dir)
	}
	if branch := strings.TrimSpace(runSetup(t, made.Dir, "git", "rev-parse", "--abbrev-ref", "HEAD")); branch != "local-work" || head() != unpushed {
		t.Errorf("after the start at %s the copy is on branch %q at %s, want local-work at its unpushed commit %s", second, branch, head(), unpushed)
	}
	for file, want := range map[string]string{"first.txt": dirty, "unsaved.txt": unsaved, "second.txt": ""} {
		got, err := os.ReadFile(filepath.Join(made.Dir, file))
		if errors.Is(err, os.ErrNotExist) {
			got, err = nil, nil
		}
		if err != nil || string(got) != want {
			t.Errorf("after the start at %s, %s holds %q (%v), want %q", second, file, got, err, want)
		}
	}

	const blockedName, obstruction = "legion/WIDGETS-42.blocked", "not a working copy\n"
	blocked, err := TaskLocation(issue, blockedName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocked.Dir, []byte(obstruction), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := open(blockedName, second)
	var mismatch *TaskCheckoutUnavailable
	if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.Revision != second {
		t.Errorf("the start whose copy cannot be opened returned %q (%v), want a checkout mismatch at %s", got.Dir, err, second)
	}
	if data, err := os.ReadFile(blocked.Dir); err != nil || string(data) != obstruction {
		t.Errorf("the failed start changed what stands at %s: %q (%v)", blocked.Dir, data, err)
	}
}

func TestRetroCheckoutRejectsTheSameTreeOnTheWrongParent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	reviewed := pushRemoteBranch(t, run.remote, "reviewed", "reviewed.txt")
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	// Make a commit whose tree is identical to the reviewed tree, but that does not contain it.
	git := []string{"git", "--git-dir", run.remote}
	tree := strings.TrimSpace(runSetup(t, issue.Dir, append(git, "rev-parse", reviewed+"^{tree}")...))
	base := strings.TrimSpace(runSetup(t, issue.Dir, append(git, "rev-parse", "refs/heads/main")...))
	wrong := strings.TrimSpace(runSetup(t, issue.Dir, append(git, "commit-tree", tree, "-p", base, "-m", "A different commit with the same tree")...))
	runSetup(t, issue.Dir, append(git, "update-ref", "refs/heads/wrong", wrong)...)
	fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "--branch", "reviewed", "--branch", "wrong", "--ignore-working-copy", "-R", issue.Clone)
	name := NativeRetroWorktree(req.Issue, "retro/first", reviewed)
	open := func(revision string) (Workspace, error) {
		return ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, revision, req.Origin, req.Log, RequireBase)
	}
	// Populate the assigned path with the wrong commit, as an earlier launch could have done.
	copy, err := open(wrong)
	if err != nil {
		t.Fatal(err)
	}
	const localEdit = "don't replace this file\n"
	edit := filepath.Join(copy.Dir, "local.txt")
	writeEdit := func(t *testing.T) {
		t.Helper()
		if err := os.WriteFile(edit, []byte(localEdit), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reject := func(t *testing.T) {
		t.Helper()
		got, err := open(reviewed)
		var mismatch *TaskCheckoutUnavailable
		if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.Revision != reviewed {
			t.Fatalf("opening the wrong working copy at %s returned %v, %v", reviewed, got, err)
		}
		if data, err := os.ReadFile(edit); err != nil || string(data) != localEdit {
			t.Fatalf("the refusal changed the existing edit: %q, %v", data, err)
		}
	}
	t.Run("checked out", func(t *testing.T) {
		writeEdit(t)
		reject(t)
	})
	t.Run("registered before checkout", func(t *testing.T) {
		runSetup(t, copy.Dir, "jj", "sparse", "set", "--clear", "-R", copy.Dir)
		tracked := filepath.Join(copy.Dir, "reviewed.txt")
		if _, err := os.Stat(tracked); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the unfinished fixture already contains the tracked file: %v", err)
		}
		writeEdit(t)
		reject(t)
		if _, err := os.Stat(tracked); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the refused launch checked out a file from the wrong parent: %v", err)
		}
	})
}

func TestRetroCheckoutRestoresTheReviewedParentBeforeAndAfterSquash(t *testing.T) {
	t.Parallel()
	for _, afterSquash := range []bool{false, true} {
		label := "before squash"
		if afterSquash {
			label = "after branch deletion"
		}
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			run, req := newLocalRunner(t), provisionRequest(t)
			const branch = "pull-source"
			d := t.TempDir()
			git := []string{"git", "--git-dir", run.remote}
			publishReview := func() string {
				reviewed := pushRemoteBranch(t, run.remote, branch, "reviewed.txt")
				runSetup(t, d, append(git, "update-ref", "refs/pull/5/head", reviewed)...)
				return reviewed
			}
			var reviewed string
			main := strings.TrimSpace(runSetup(t, d, append(git, "rev-parse", "refs/heads/main")...))
			if afterSquash {
				reviewed = publishReview()
				tree := strings.TrimSpace(runSetup(t, d, append(git, "rev-parse", reviewed+"^{tree}")...))
				main = strings.TrimSpace(runSetup(t, d, append(git, "commit-tree", tree, "-p", main, "-m", "Squash the reviewed work")...))
				runSetup(t, d, append(git, "update-ref", "refs/heads/main", main)...)
				runSetup(t, d, append(git, "update-ref", "-d", "refs/heads/"+branch)...)
			}
			// Recreate the issue copy with no issue branch. The remote pull ref, if needed, holds the review.
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatal(err)
			}
			if !afterSquash {
				reviewed = publishReview()
				if out, err := fixturegit.Isolated(t, d).Try(issue.Clone, "git", "cat-file", "-e", reviewed+"^{commit}"); err == nil || !strings.Contains(out, "Not a valid object name") {
					t.Fatalf("the reviewed commit should be absent from the replacement clone before it is fetched: %q (%v)", out, err)
				}
			}
			// A launcher without the checkout creator's per-repository config uses this default.
			runSetup(t, issue.Clone, "jj", "config", "set", "--repo", "git.abandon-unreachable-commits", "true", "-R", issue.Clone)
			if got := commitOf(t, issue.Dir, "@-"); got != main || main == reviewed {
				t.Fatalf("the recreated issue copy is on %s, want main %s, not the review %s", got, main, reviewed)
			}
			if out := strings.TrimSpace(runSetup(t, d, "git", "ls-remote", run.remote, "refs/heads/"+branch)); (out == "") != afterSquash {
				t.Fatalf("unexpected delivery branch after squash=%t: %s", afterSquash, out)
			}
			name := NativeRetroWorktree(req.Issue, "retro/recover", reviewed)
			open := func() (Workspace, error) {
				return ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, reviewed, req.Origin, req.Log, RequireBase)
			}
			copy, err := open()
			if err != nil {
				t.Fatal(err)
			}
			if copy.Dir == issue.Dir || commitOf(t, copy.Dir, "@-") != reviewed ||
				strings.TrimSpace(runSetup(t, copy.Dir, "git", "rev-parse", "HEAD")) != reviewed {
				t.Fatalf("the replacement copy %s does not have the exact reviewed parent %s", copy.Dir, reviewed)
			}
			if err := os.WriteFile(filepath.Join(copy.Dir, "unpublished.txt"), []byte("only in this copy\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			runSetup(t, copy.Dir, "jj", "commit", "-m", "Keep unpublished work", "-R", copy.Dir)
			advanced := commitOf(t, copy.Dir, "@-")
			if advanced == reviewed {
				t.Fatal("the replacement fixture did not advance the workspace past the reviewed commit")
			}
			edited := filepath.Join(copy.Dir, "reviewed.txt")
			const local = "keep this edit\n"
			if err := os.WriteFile(edited, []byte(local), 0o600); err != nil {
				t.Fatal(err)
			}
			if again, err := open(); err != nil || again.Dir != copy.Dir {
				t.Fatalf("reopen the assigned edited copy: %v, %v", again, err)
			}
			if bytes, err := os.ReadFile(edited); err != nil || string(bytes) != local {
				t.Fatalf("reopening changed the edit: %q, %v", bytes, err)
			}
			if got := commitOf(t, copy.Dir, "@-"); got != advanced {
				t.Fatalf("reopening moved the copy from unpublished revision %s to %s", advanced, got)
			}
			if got := commitOf(t, issue.Dir, "@-"); got != main {
				t.Fatalf("opening the retro moved the shared workspace from %s to %s", main, got)
			}
		})
	}
}
