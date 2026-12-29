package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

func TestVirtualWorkspaceBackendMustNameItsOwnClone(t *testing.T) {
	t.Parallel()
	ws, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(ws.Clone, ".jj", "repo", "store")
	for _, dir := range []string{store, filepath.Join(ws.Clone, ".git"), filepath.Join(ws.Dir, ".jj")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ws.Dir, ".jj", "repo"), []byte(filepath.Join(ws.Clone, ".jj", "repo")), 0o644); err != nil {
		t.Fatal(err)
	}
	pointer := filepath.Join(store, "git_target")
	if err := os.WriteFile(pointer, []byte("../../../.git"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyVirtualGitBackend(ws); err != nil {
		t.Fatalf("own backend rejected: %v", err)
	}
	other := t.TempDir()
	if err := os.WriteFile(pointer, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyVirtualGitBackend(ws); err == nil {
		t.Fatal("accepted another directory as the shared clone's backend")
	}
}

//nolint:paralleltest // points the package's virtual root and its state directory at directories of its own.
func TestVirtualWorkspaceOf(t *testing.T) {
	t.Run("lookup", testVirtualWorkspaceLookup)
	t.Run("first_task_copy", testFirstVirtualTaskCopy)
	t.Run("restore_published_task_copy", func(t *testing.T) { testRestoreVirtualTaskCopy(t, true) })
	t.Run("skip_unpublished_task_copy", func(t *testing.T) { testRestoreVirtualTaskCopy(t, false) })
	t.Run("refuse_locally_deleted_task_bookmark", testRefuseLocallyDeletedVirtualTaskBookmark)
	t.Run("skip_task_branch_removed_after_preflight", testSkipTaskBranchRemovedAfterPreflight)
}

func useVirtualWorkspaceRoots(t *testing.T) {
	t.Helper()
	scratch := t.TempDir()
	savedRoot, savedStateDir := virtualRoot, virtualStateDir
	virtualRoot, virtualStateDir = filepath.Join(scratch, "vws", "workspaces"), filepath.Join(scratch, "legion")
	t.Cleanup(func() { virtualRoot, virtualStateDir = savedRoot, savedStateDir })
}

func testVirtualWorkspaceLookup(t *testing.T) {
	useVirtualWorkspaceRoots(t)
	clone := filepath.Join(virtualStateDir, "repos", "github.com", "acme", "widgets")
	virtual := filepath.Join(virtualRoot, "acme", "widgets", "widgets-42")
	checkout := filepath.Join(virtualStateDir, "workspaces", "acme", "widgets", "widgets-42")
	entry := filepath.Join(clone, ".git", "worktrees", "widgets-42")
	for _, dir := range []string{entry, filepath.Join(clone, ".jj", "repo", "store"), filepath.Join(virtual, ".jj"), filepath.Join(checkout, ".jj")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, value := range map[string]string{
		filepath.Join(clone, ".jj", "repo", "store", "git_target"): "../../../.git",
		filepath.Join(virtual, ".jj", "repo"):                      filepath.Join(clone, ".jj", "repo"),
		filepath.Join(checkout, ".jj", "repo"):                     filepath.Join(clone, ".jj", "repo"),
		filepath.Join(entry, "gitdir"):                             filepath.Join(checkout, ".git") + "\n",
		filepath.Join(checkout, ".git"):                            "gitdir: " + entry + "\n",
	} {
		if err := os.WriteFile(path, []byte(value), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := WorkspaceOf(checkout); err != nil {
		t.Fatalf("checkout control: %v", err)
	}
	got, err := WorkspaceOf(virtual)
	if err != nil || got.Clone != clone {
		t.Fatalf("virtual WorkspaceOf = %+v, %v; want clone %s", got, err, clone)
	}
	if err := os.WriteFile(filepath.Join(virtual, ".jj", "repo"), []byte(filepath.Join(virtualStateDir, "unrelated")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkspaceOf(virtual); err == nil {
		t.Fatal("accepted a virtual workspace pointing to another repository")
	}
	if err := os.WriteFile(filepath.Join(virtual, ".jj", "repo"), []byte(filepath.Join(clone, ".jj", "repo")), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, ".jj", "repo", "store", "git_target"), []byte(virtualStateDir), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WorkspaceOf(virtual); err == nil {
		t.Fatal("accepted a virtual workspace whose git backend names another directory")
	}
}

func newVirtualTaskIssue(t *testing.T) (Workspace, *recordingRunner) {
	t.Helper()
	useVirtualWorkspaceRoots(t)
	run := newLocalRunner(t)
	clone := filepath.Join(virtualStateDir, "repos", "github.com", "acme", "widgets")
	virtual := filepath.Join(virtualRoot, "acme", "widgets", "widgets-42")
	for _, dir := range []string{filepath.Dir(clone), filepath.Dir(virtual)} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	runSetup(t, filepath.Dir(clone), "jj", "git", "clone", "--colocate", run.remote, clone)
	runSetup(t, clone, "jj", "workspace", "add", virtual, "--name", "widgets-42", "--revision", "main@origin", "--no-colocate")
	issue, err := WorkspaceOf(virtual)
	if err != nil || issue.Dir != virtual || issue.Clone != clone {
		t.Fatalf("WorkspaceOf(%s) = %+v, %v; want the virtual issue of %s", virtual, issue, err, clone)
	}
	return issue, run
}

func testFirstVirtualTaskCopy(t *testing.T) {
	issue, run := newVirtualTaskIssue(t)
	virtual, clone := issue.Dir, issue.Clone
	issueHead := commitOf(t, virtual, "@")

	const branch, publishedFile = "legion/WIDGETS-42.d", "task.txt"
	published := pushRemoteBranch(t, run.remote, branch, publishedFile)
	parent := filepath.Join(virtualStateDir, "workspaces", "acme", "widgets")
	want := filepath.Join(parent, "widgets-42.d")
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("physical workspace parent %s must be absent before ProvisionTask: %v", parent, err)
	}

	ctx := t.Context()
	task, err := ProvisionTask(ctx, ctx, run, virtual, branch, func(line string) { t.Log(line) })
	if err != nil {
		t.Fatalf("ProvisionTask(%s): %v", branch, err)
	}
	if task.Dir != want || task.Clone != clone || task.Bookmark != branch {
		t.Fatalf("ProvisionTask(%s) = %+v; want %s sharing %s on %s", branch, task, want, clone, branch)
	}
	checkVirtualTaskCheckout(t, want, publishedFile, published)
	if got := commitOf(t, virtual, "@"); got != issueHead {
		t.Errorf("the virtual issue's working copy moved to %s; want %s", got, issueHead)
	}
	if _, err := os.Lstat(filepath.Join(virtual, ".git")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the virtual issue's .git must stay absent: %v", err)
	}
}

func testRestoreVirtualTaskCopy(t *testing.T, published bool) {
	issue, run := newVirtualTaskIssue(t)
	request := provisionRequest(t)
	request.StateDir = virtualStateDir
	issue.DefaultBranch = request.DefaultBranch

	const branch, publishedFile = "legion/WIDGETS-42.d", "task.txt"
	var head string
	if published {
		head = pushRemoteBranch(t, run.remote, branch, publishedFile)
		runSetup(t, issue.Clone, "jj", "git", "fetch", "--branch", "exact:"+branch, "-R", issue.Clone)
	} else {
		runSetup(t, issue.Clone, "jj", "bookmark", "set", branch, "-r", "main@origin", "-R", issue.Clone)
	}
	parent := filepath.Join(virtualStateDir, "workspaces", "acme", "widgets")
	want := filepath.Join(parent, "widgets-42.d")
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("physical workspace parent %s must be absent before RestoreTaskCopies: %v", parent, err)
	}

	if err := RestoreTaskCopies(t.Context(), run, request, issue, []string{branch}); err != nil {
		t.Fatalf("RestoreTaskCopies(%s): %v", branch, err)
	}
	if published {
		checkVirtualTaskCheckout(t, want, publishedFile, head)
		return
	}
	for _, path := range []string{parent, want + ".lock", want} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("skipping the unpublished task must leave %s absent: %v", path, err)
		}
	}
}

func testRefuseLocallyDeletedVirtualTaskBookmark(t *testing.T) {
	issue, run := newVirtualTaskIssue(t)
	request := provisionRequest(t)
	request.StateDir = virtualStateDir
	issue.DefaultBranch = request.DefaultBranch

	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "task.txt")
	runSetup(t, issue.Clone, "jj", "git", "fetch", "--branch", "exact:"+branch, "-R", issue.Clone)
	runSetup(t, issue.Clone, "jj", "bookmark", "track", branch+"@origin", "-R", issue.Clone)
	runSetup(t, issue.Clone, "jj", "bookmark", "delete", "exact:"+branch, "-R", issue.Clone)

	parent := filepath.Join(virtualStateDir, "workspaces", "acme", "widgets")
	task := filepath.Join(parent, "widgets-42.d")
	if _, err := os.Lstat(parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("physical workspace parent %s must be absent before RestoreTaskCopies: %v", parent, err)
	}
	err := RestoreTaskCopies(t.Context(), run, request, issue, []string{branch})
	if !errors.Is(err, ErrTaskRestoreRefused) || !strings.Contains(err.Error(), "Bookmark "+branch+" was deleted in the shared clone") {
		t.Errorf("RestoreTaskCopies(%s) = %v; want a refusal for the local bookmark deletion", branch, err)
	}
	for _, path := range []string{parent, task + ".lock", task} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("refusing the deleted task bookmark must leave %s absent: %v", path, err)
		}
	}
}

type taskBranchRemovedAfterRead struct {
	*recordingRunner
	remove func(string)
}

func (r *taskBranchRemovedAfterRead) Run(ctx context.Context, command Command) (Result, error) {
	result, err := r.recordingRunner.Run(ctx, command)
	if remove := r.remove; remove != nil && err == nil && result.ExitCode == 0 &&
		commandWith(command.Argv, "jj", "bookmark", "list") {
		r.remove = nil
		remove(result.Stdout)
	}
	return result, err
}

func testSkipTaskBranchRemovedAfterPreflight(t *testing.T) {
	issue, run := newVirtualTaskIssue(t)
	request := provisionRequest(t)
	request.StateDir = virtualStateDir
	issue.DefaultBranch = request.DefaultBranch

	const branch = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, branch, "task.txt")
	runSetup(t, issue.Clone, "jj", "git", "fetch", "--branch", "exact:"+branch, "-R", issue.Clone)

	ctx := t.Context()
	race := &taskBranchRemovedAfterRead{recordingRunner: run, remove: func(printed string) {
		before, bad, ok := parseBookmarkRows(printed)
		if !ok || !before.origin.present {
			t.Fatalf("preflight must see a published bookmark, invalid row %q in %q", bad, printed)
		}
		runSetup(t, run.remote, "git", "update-ref", "-d", "refs/heads/"+branch)
		fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "-R", issue.Clone)
		runSetup(t, issue.Clone, "jj", "bookmark", "set", branch, "-r", "main@origin", "-R", issue.Clone)
		after, err := readBookmark(ctx, run, issue, branch)
		if err != nil || after.origin.present || !after.local.present || after.local.conflict {
			t.Fatalf("the origin removal must leave a usable local bookmark: %+v, %v", after, err)
		}
	}}
	err := RestoreTaskCopies(ctx, race, request, issue, []string{branch})
	if race.remove != nil {
		t.Fatalf("restore did not read the published bookmark: %v", err)
	}
	if err != nil {
		t.Fatalf("restore after origin removed %s = %v, want to skip it", branch, err)
	}
	task := filepath.Join(virtualStateDir, "workspaces", "acme", "widgets", "widgets-42.d")
	if _, err := os.Lstat(task); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("restore from the local-only bookmark left a checkout at %s: %v", task, err)
	}
}

func checkVirtualTaskCheckout(t *testing.T, dir, file, published string) {
	t.Helper()
	if got := commitOf(t, dir, "@-"); got != published {
		t.Errorf("task checkout parent = %s; want the published commit %s", got, published)
	}
	if body, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(body) != "pushed from another clone\n" {
		t.Errorf("task checkout's %s = %q, %v; want the published file", file, body, err)
	}
	if lock, err := os.Lstat(dir + ".lock"); err != nil || !lock.Mode().IsRegular() {
		t.Errorf("task lock %s.lock = %v, %v; want a regular file", dir, lock, err)
	}
}
