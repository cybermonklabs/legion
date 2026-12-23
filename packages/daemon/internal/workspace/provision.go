package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

// Provision updates an existing working copy, obtains the shared clone through a temporary
// sibling, protects unreachable worker commits before every fetch, resolves a bookmark before
// adding, and leaves pane credentials on the clone. The clone and fetch reach the repository
// through request.Source: GitHub for tmux, and the cache-plus-GitHub issue-pod source for
// Kubernetes. An issue with no branch starts at request.DefaultBranch, which the request must name.
// Every command on the shared clone runs under request.StoreLock. The checkout (`jj sparse
// reset`), which writes the issue's own working copy and nothing of the clone, runs with the lock
// let go, holding one of request.CheckoutSlot's places instead. The delete of a workspace
// directory renamed aside (removingPath), which touches nothing of the clone's either, runs
// outside the lock and holds no place. It begins its steps on request.Steps where each starts —
// workspace-delete, update-stale, checkout-check, workspace-reset, workspace-registration,
// configuration, workspace-delete again and checkout — and hands the step clock to the issue pod's
// fill, which begins the fill's.
//
// A workspace that is there and holds no sparse pattern has not finished a checkout. Where it
// carries checkoutMarkerFile, the provision that added it stopped somewhere from its `jj workspace
// add` to its checkout's end, and no role has started in it: a role starts only once its provision
// returns. So it is taken away under the store lock (resetUnfinishedWorkspace, step
// workspace-reset), its directory renamed aside, and provisioning starts over from the branch
// and bookmark state it would read for a new workspace (createWorkspace). Once
// the store lock is let go, and before the checkout writes the new tree, the directory renamed aside
// is deleted (step workspace-delete), as Remove deletes its own, so the provisions and removals of
// the repository's other issues do not wait for a delete whose time follows what a cut-short
// checkout wrote. Where it carries no marker (an agent cleared its patterns, or an earlier release
// registered it), it keeps its files and is checked out where it stands. A whole workspace that
// still carries the marker, which a stop between the checkout's end and the marker's removal
// leaves, has the marker removed and nothing else.
//
// A directory a stopped workspace-reset or Remove left renamed aside is deleted before the store
// lock is taken (step workspace-delete, the first the provision begins), as Remove clears one, so
// what a cut-short checkout or a removed workspace wrote does not stay on the volume until the
// issue's removal, and no other issue's provision waits for its delete. A fresh provision finds
// nothing there and begins no such step.
func Provision(ctx context.Context, run Runner, request Request) (Workspace, error) {
	workspace, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, err
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return Workspace{}, err
	}
	if request.CredentialHelper == "" {
		return Workspace{}, fmt.Errorf("workspace credential helper is required")
	}
	if request.Log == nil {
		return Workspace{}, errors.New("workspace request names no log")
	}
	if request.DefaultBranch == "" {
		return Workspace{}, errors.New("workspace default branch is required")
	}
	workspace.DefaultBranch = request.DefaultBranch
	if request.Source == nil {
		return Workspace{}, errors.New("workspace request names no repository source")
	}
	if err := request.Source.check(request.Repo); err != nil {
		return Workspace{}, err
	}
	steps := StepsOf(request.Steps)

	if err := clearStaleAside(workspace.Dir, steps); err != nil {
		return Workspace{}, err
	}

	store := &storeLock{locker: request.StoreLock}
	store.lock()
	defer store.unlock()
	exists, err := pathExists(workspace.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if exists {
		steps.Begin("update-stale")
		if _, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}
	source, err := request.Source.open(request.Repo, workspace.Bookmark, request.DefaultBranch)
	if err != nil {
		return Workspace{}, err
	}
	source.stepClock = steps
	source.origin = request.Origin
	source.env = request.Origin.trust(source.env)
	defer func() {
		_ = source.remove()
	}()
	if err := ensureRepoClone(ctx, run, clock.Real(), workspace.Clone, request.Origin.URL(request.Repo), source); err != nil {
		return Workspace{}, err
	}
	if err := configureOrigin(ctx, run, workspace.Clone, request.Repo, request.Origin); err != nil {
		return Workspace{}, err
	}
	if err := ensureFetchConfiguration(ctx, run, workspace.Clone, source); err != nil {
		return Workspace{}, err
	}
	if err := source.remove(); err != nil {
		return Workspace{}, err
	}

	checkout, marked, err := prepareCheckoutMarker(ctx, run, workspace, exists, steps)
	if err != nil {
		return Workspace{}, err
	}
	if marked {
		exists = false
	}
	steps.Begin("workspace-registration")
	if exists {
		if err := restoreGitWorktree(ctx, run, workspace, request.Log); err != nil {
			return Workspace{}, err
		}
	} else {
		if err := createWorkspace(ctx, run, workspace, request.Log); err != nil {
			return Workspace{}, err
		}
	}
	steps.Begin("configuration")
	if err := lockGitWorktree(workspace.Clone, workspace.Dir); err != nil {
		return Workspace{}, err
	}
	if err := configureRepositoryCredential(ctx, run, workspace.Clone, request.CredentialHelper); err != nil {
		return Workspace{}, err
	}
	if err := configureCloneReads(ctx, run, workspace.Clone); err != nil {
		return Workspace{}, err
	}
	if source.issue != nil {
		if err := configureIssueCloneMaintenance(ctx, run, workspace.Clone); err != nil {
			return Workspace{}, err
		}
	}
	if err := configurePackWindows(ctx, run, workspace.Clone); err != nil {
		return Workspace{}, err
	}
	if err := configureCloneDefaultRepository(ctx, run, workspace.Clone); err != nil {
		return Workspace{}, err
	}
	if err := removeRepositoryIdentity(ctx, run, workspace.Clone); err != nil {
		return Workspace{}, err
	}
	if err := excludeCodegraphDirectory(workspace.Clone); err != nil {
		return Workspace{}, err
	}
	store.unlock()
	if marked {
		if err := deleteResetAside(workspace.Dir, steps); err != nil {
			return Workspace{}, err
		}
	}
	if checkout {
		steps.Begin("checkout")
		if err := finishCheckout(ctx, run, workspace, request.checkoutBound(), request.checkoutPlace); err != nil {
			return Workspace{}, err
		}
	}
	return workspace, nil
}

// CheckedOut is whether workspace's checkout finished: it holds at least one sparse pattern — the
// whole tree (`.`) after Provision's checkout, or whatever narrower set an agent chose since,
// which a launch must not undo. Provision registers a workspace with no pattern and no file (`jj
// workspace add --sparse-patterns empty`) and checks it out after (`jj sparse reset`), so a
// workspace whose checkout failed or was cut short holds no pattern until a provision checks it
// out. A clone itself intentionally has no sparse pattern, so CheckedOut refuses it and directories
// under its clone root rather than treating it as an unfinished workspace.
func CheckedOut(ctx context.Context, run Runner, workspace Workspace) (bool, error) {
	if workspace.Clone != "" {
		cloneRoot := filepath.Dir(filepath.Dir(workspace.Clone))
		switch {
		case workspace.Dir == workspace.Clone:
			return false, fmt.Errorf("CheckedOut cannot answer for %s: that directory is the shared clone itself, not a workspace of one."+whyACloneHasNoAnswer, workspace.Dir)
		case underDirectory(cloneRoot, workspace.Dir):
			return false, fmt.Errorf("CheckedOut cannot answer for %s: that directory is under the clone root %s, which holds a shared clone of each repository."+whyACloneHasNoAnswer, workspace.Dir, cloneRoot)
		}
	}
	listed, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "sparse", "list", "--ignore-working-copy", "--color=never"})
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(listed.Stdout) != "", nil
}

// Unprovisioned is why workspace needs a provision before a role works in it, or "" when it is
// whole and carries no checkout marker: its directory is not there ("missing"), its checkout
// never finished ("not checked out", CheckedOut), or its checkout finished and the marker the
// provision removes after it is still there ("checkout marker left", HasCheckoutMarker), which
// the provision then removes before the pane starts, as an issue pod's provision at each pod
// start removes it.
//
// The three reads are one answer because they are one question — whether a launch may start in
// this workspace — and because every one of them belongs to whoever owns the workspace: under a
// pane user the daemon may enter neither the workspace's `.jj` directory nor its jj repository,
// so the whole read runs in that user's helper (`legion worker-shim host workspace`) and answers
// this one word (the daemon's outbox.unprovisioned).
func Unprovisioned(ctx context.Context, run Runner, workspace Workspace) (string, error) {
	if exists, err := pathExists(workspace.Dir); err != nil {
		return "", fmt.Errorf("read the workspace %s: %w", workspace.Dir, err)
	} else if !exists {
		return "missing", nil
	}
	whole, err := CheckedOut(ctx, run, workspace)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace %s finished its checkout: %w", workspace.Dir, err)
	}
	if !whole {
		return "not checked out", nil
	}
	marked, err := HasCheckoutMarker(workspace.Dir)
	if err != nil {
		return "", fmt.Errorf("read whether the workspace %s kept a checkout marker: %w", workspace.Dir, err)
	}
	if marked {
		return "checkout marker left", nil
	}
	return "", nil
}

const whyACloneHasNoAnswer = " A clone holds no sparse pattern by design, because it carries no working tree. An answer of false here reads as an unfinished checkout, and the caller then writes the whole tree into the clone"

func underDirectory(root, dir string) bool {
	relative, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	return filepath.IsLocal(relative)
}

const excludeLimit = 1 << 20

func excludeCodegraphDirectory(cloneDir string) error {
	excludePath := filepath.Join(cloneDir, ".git", "info", "exclude")
	dir, err := rolefile.OpenDirectory(unix.AT_FDCWD, cloneDir, cloneDir)
	if err != nil {
		return fmt.Errorf("read %s: %w", excludePath, err)
	}
	path := cloneDir
	for _, name := range []string{".git", "info"} {
		path = filepath.Join(path, name)
		next, err := rolefile.OpenDirectory(dir, name, path)
		if errors.Is(err, fs.ErrNotExist) {
			if err := unix.Mkdirat(dir, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(dir)
				return fmt.Errorf("create %s: %w", path, err)
			}
			next, err = rolefile.OpenDirectory(dir, name, path)
		}
		_ = unix.Close(dir)
		if err != nil {
			return fmt.Errorf("read %s: %w", excludePath, err)
		}
		dir = next
	}
	defer unix.Close(dir)
	file, err := rolefile.OpenRegular(dir, "exclude", excludePath, unix.O_RDWR|unix.O_CREAT|unix.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("read %s: %w", excludePath, err)
	}
	defer file.Close()
	existing, err := rolefile.ReadBounded(file, excludePath, excludeLimit)
	if err != nil {
		return fmt.Errorf("read %s: %w", excludePath, err)
	}
	for _, line := range strings.Split(string(existing), "\n") {
		if line == ".codegraph/" {
			return nil
		}
	}
	content := ".codegraph/\n"
	if len(existing) > 0 && !strings.HasSuffix(string(existing), "\n") {
		content = "\n" + content
	}
	if _, err := file.WriteString(content); err != nil {
		return fmt.Errorf("write %s: %w", excludePath, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("write %s: %w", excludePath, err)
	}
	return nil
}

// Bookmark is the jj bookmark an issue's workspace is on: its branch (claim.IssueBranch).
func Bookmark(issue string) string { return claim.IssueBranch(issue) }

const layoutDepth = 4

// CloneRoot is the directory under stateDir that holds every repository's shared clone, each at
// <owner>/<name> below it (Location).
func CloneRoot(stateDir string) string {
	return filepath.Join(stateDir, "repos", "github.com")
}

// WorkspaceRoot is the directory under stateDir that holds every issue's workspace, each at
// <owner>/<name>/<issue> below it (Location).
func WorkspaceRoot(stateDir string) string { return filepath.Join(stateDir, "workspaces") }

// VirtualRoot is where a virtual-mode issue pod's vwsd mounts each workspace, at
// <owner>/<name>/<issue> below it (LocationIn): vwsd's admin socket refuses a mount anywhere else.
// VirtualStateDir is the issue volume that pod's clone sits on (sandbox.TreeRoot), so a workspace
// under VirtualRoot belongs to the clone under VirtualStateDir (locationOf).
const (
	VirtualRoot     = "/vws/workspaces"
	VirtualStateDir = "/legion"
)

// Location is the deterministic workspace location Provision creates for one issue, and the shared
// clone it is a jj workspace of. The repository arrives parsed (ghrepo.Parse); a `.` or `..`
// issue is refused: joined under the repository's workspaces directory it names that directory,
// or its owner's, and Remove deletes a workspace directory whole.
func Location(stateDir string, repository ghrepo.Repository, issue string) (Workspace, error) {
	return LocationIn(WorkspaceRoot(stateDir), stateDir, repository, issue)
}

// LocationIn is Location with the workspace under root in place of stateDir's workspaces
// directory, the clone still under stateDir: VirtualRoot for a virtual-mode pod's workspace
// (ProvisionVirtual).
func LocationIn(root, stateDir string, repository ghrepo.Repository, issue string) (Workspace, error) {
	if repository.IsZero() {
		return Workspace{}, errors.New("workspace repository is required")
	}
	if stateDir == "" {
		return Workspace{}, fmt.Errorf("workspace state directory is required")
	}
	if root == "" {
		return Workspace{}, errors.New("workspace root is required")
	}
	if issue == "." || issue == ".." {
		return Workspace{}, fmt.Errorf("workspace issue %q is a %q segment; want an issue key", issue, issue)
	}
	if issue == "" || issue != filepath.Base(issue) {
		return Workspace{}, fmt.Errorf("workspace issue must be a single path component")
	}
	return Workspace{
		Dir:      filepath.Join(root, repository.Owner(), repository.Name(), strings.ToLower(issue)),
		Bookmark: Bookmark(issue),
		Clone:    filepath.Join(CloneRoot(stateDir), repository.Owner(), repository.Name()),
		Repo:     repository,
	}, nil
}

// ReviewRoot locates retired review clones for cleanup. Pod roles cannot see this directory.
func ReviewRoot(stateDir string) string { return filepath.Join(stateDir, "reviews") }

// ReviewLocation locates a retired review clone for cleanup. New reviews use
// the existing issue workspace.
func ReviewLocation(stateDir string, repository ghrepo.Repository, issue string) (string, error) {
	located, err := Location(stateDir, repository, issue)
	if err != nil {
		return "", err
	}
	return filepath.Join(ReviewRoot(stateDir), repository.Owner(), repository.Name(), filepath.Base(located.Dir)), nil
}

func stateDirOf(dir string) string {
	for range layoutDepth {
		dir = filepath.Dir(dir)
	}
	return dir
}

func locationOf(dir string) (Workspace, error) {
	root, stateDir := filepath.Dir(filepath.Dir(filepath.Dir(dir))), VirtualStateDir
	if root != VirtualRoot {
		stateDir = stateDirOf(dir)
		root = WorkspaceRoot(stateDir)
	}
	owner, name := filepath.Base(filepath.Dir(filepath.Dir(dir))), filepath.Base(filepath.Dir(dir))
	repository, err := ghrepo.Parse("workspace repository", owner+"/"+name)
	if err != nil {
		return Workspace{}, err
	}
	want, err := LocationIn(root, stateDir, repository, filepath.Base(dir))
	if err != nil {
		return Workspace{}, err
	}
	if want.Dir != dir {
		return Workspace{}, fmt.Errorf("the workspace of %s under %s lies at %s", repository, stateDir, want.Dir)
	}
	return want, nil
}

func layoutWorkspace(dir string) (Workspace, error) {
	dir = filepath.Clean(dir)
	if !filepath.IsAbs(dir) {
		return Workspace{}, fmt.Errorf("the workspace %s is no absolute path, so the clone it belongs to cannot be derived", dir)
	}
	workspace, err := locationOf(dir)
	if err != nil {
		return Workspace{}, fmt.Errorf("the workspace %s is in no state directory's workspace layout: %w", dir, err)
	}
	return workspace, nil
}

func located(workspace Workspace) bool {
	want, err := locationOf(workspace.Dir)
	return err == nil && want.Clone == workspace.Clone
}

func workspaceName(branch string) (string, error) {
	_, name, ok := claim.BranchName(branch)
	if !ok {
		return "", fmt.Errorf("%q is no branch of an issue or of a task of one", branch)
	}
	return name, nil
}

// TaskDir returns the issue workspace for its own branch, and the task's checkout on the issue
// disk for a task branch. A branch of another issue is refused.
func TaskDir(issueWorkspace, branch string) (string, error) {
	issue, err := locationOf(issueWorkspace)
	if err != nil {
		return "", err
	}
	if branch == "" {
		return issue.Dir, nil
	}
	task, err := taskLocation(issue, branch)
	if err != nil {
		return "", err
	}
	return task.Dir, nil
}

func taskLocation(issue Workspace, branch string) (Workspace, error) {
	name, err := workspaceName(branch)
	if err != nil {
		return Workspace{}, err
	}
	key, _, _ := strings.Cut(name, ".")
	if strings.ToLower(key) != filepath.Base(issue.Dir) {
		return Workspace{}, fmt.Errorf("branch %s is of issue %s, not of the issue whose working copy is %s", branch, key, issue.Dir)
	}
	if strings.EqualFold(name, filepath.Base(issue.Dir)) {
		return issue, nil
	}
	located, err := Location(stateDirOf(issue.Clone), issue.Repo, name)
	if err != nil {
		return Workspace{}, err
	}
	located.TaskCopy = true
	return located, nil
}

// TaskLocation returns a task branch's checkout on the issue disk. It refuses the issue branch and
// branches of another issue.
func TaskLocation(issue Workspace, branch string) (Workspace, error) {
	if !located(issue) {
		return Workspace{}, fmt.Errorf("the workspace %#v is not a workspace Location names", issue)
	}
	task, err := taskLocation(issue, branch)
	if err != nil {
		return Workspace{}, err
	}
	if !task.TaskCopy {
		return Workspace{}, fmt.Errorf("branch %s is the issue's own, whose working copy %s is no task's", branch, issue.Dir)
	}
	return task, nil
}

// TaskCopies is the working copy of each task of issue's plan that the directory of workspaces
// holds beside issue's own working copy (taskLocation), in name order: each directory whose name is
// the issue's, a dot and a task's part of a branch (claim.BranchTask, as workspaceName reads it),
// and each such name with removingSuffix, the aside a Remove cut short left, which the next Remove
// of that working copy clears first. A task's working copy and its aside are one working copy. Only
// that one directory is read: no entry is followed, so a link or a file that bears a task's name is
// no working copy, and neither jj nor the record is asked, so a working copy is found whichever
// generation of the issue made it and whatever the plan holds now. A directory of workspaces that
// is not there holds none. issue must be the working copy Location names for its issue's key, on
// that issue's own branch; any other is refused, since a name read off anything else would answer
// no working copy for a reason that is not that there is none.
func TaskCopies(issue Workspace) ([]Workspace, error) {
	return issueCopies(issue, false)
}

func issueCopies(issue Workspace, includeSessions bool) ([]Workspace, error) {
	if !located(issue) {
		return nil, fmt.Errorf("the workspace %#v is not a workspace Location names", issue)
	}
	if key, part, ok := claim.BranchTask(issue.Bookmark); !ok || part != "" || strings.ToLower(key) != filepath.Base(issue.Dir) {
		return nil, fmt.Errorf("the workspace %s is on %q, which is not the own branch of its issue", issue.Dir, issue.Bookmark)
	}
	beside := filepath.Dir(issue.Dir)
	entries, err := os.ReadDir(beside)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the working copies beside %s: %w", issue.Dir, err)
	}
	prefix := filepath.Base(issue.Dir) + "."
	var copies []Workspace
	for _, entry := range entries {
		name := strings.TrimSuffix(entry.Name(), removingSuffix)
		part, ok := strings.CutPrefix(name, prefix)
		if !ok || !entry.IsDir() {
			continue
		}
		var task Workspace
		var err error
		if includeSessions && isSessionCopyPart(part) {
			task = issue
			task.Dir = filepath.Join(beside, name)
		} else {
			task, err = taskLocation(issue, issue.Bookmark+"."+part)
		}
		if err != nil || task.Dir != filepath.Join(beside, name) || slices.ContainsFunc(copies, func(w Workspace) bool { return w.Dir == task.Dir }) {
			continue
		}
		copies = append(copies, task)
	}
	return copies, nil
}

// ProvisionTask makes the working copy of the task whose branch is branch, beside its issue's own
// working copy issueWorkspace (TaskDir), and returns it: a jj workspace of the clone the issue's is
// a workspace of, on the task's branch as origin has it. The branch is on GitHub from the task's
// start, made by the daemon before any step of the task starts, so ProvisionTask needs no default
// branch, and a branch that neither the clone nor origin has is refused by name (createWorkspace)
// rather than started anywhere else. A role calls it in its own turn, by `legion working-copy`
// (cmd/legion's newWorkingCopyCommand), holding no credential of provisioning's: the fetch goes
// through the clone's own origin and its credential helper, which the issue's provisioning wrote,
// and brings that one branch.
//
// It runs the steps of Provision that make a workspace of a clone that is there, and none that
// make or configure the clone. A working copy that is there already is brought up to date as
// Provision brings an issue's (update-stale, its git worktree entry, and a checkout that never
// finished, which CheckedOut reads), so a caller calls it for every use of the working copy, and a
// checkout that a stop or a bound cut short is finished by the next. The issue's own branch is
// refused: its working copy is Provision's.
//
// Two provisions of one working copy take turns on its own lock (lockTaskCopy), which a provision
// takes first, before any jj or git command on the working copy and before the clone's lock, and
// holds to its return, through the checkout. A checkout holds jj's lock of the working copy for as
// long as CheckoutTimeout, and every jj command that may snapshot a working copy takes jj's git
// import and export lock, one lock of the whole clone, before it waits for that working copy's lock
// (workspace_helper_with_stats and recover_stale_working_copy in cli/src/cli_util.rs of the jj the
// worker image pins). A second provision whose update-stale ran during another's checkout would
// hold that lock of the clone for as long as the checkout ran, and every jj command of the clone
// that writes a working copy would wait behind it: another provision's workspace add, which holds
// the clone's lock while it waits, and each role's commands in the issue's working copy. So a second
// provision waits on the working copy's own lock, holding no other lock and running no command.
//
// Under that lock, any stale removal-in-progress directory left by an earlier interrupted reset is
// cleared (clearStaleAside), and a working copy that is there is brought up to date (update-stale)
// before the clone's lock is taken: update-stale still waits for jj's lock of the working copy
// while a jj command of the task's own role holds it, and a provision that waited so with the
// clone's lock held would keep every other provision and removal of the clone waiting as long.
// Then, under the clone's lock across processes (CloneLock), which the daemon's store lock takes
// too, it runs what belongs to the shared clone: prepareCheckoutMarker first checks an existing
// working copy with CheckedOut (--ignore-working-copy), removing any leftover checkout marker on a
// whole copy and resetting a marked unfinished copy (resetUnfinishedWorkspace, renaming it aside)
// so it is provisioned again from nothing; then for an existing copy that was not reset,
// restoreGitWorktree restores its git worktree entry where a prune deleted it, and for a new or
// reset copy, the fetch and createWorkspace register it with no files and write the checkout
// marker; and for both, lockGitWorktree locks its git worktree entry. As in Provision, the restore
// runs after update-stale and restores git's HEAD where jj left it, so the next jj command does not
// interpret it as a checkout made in git. Once the clone's lock is let go, any directory renamed
// aside by a reset is deleted (deleteResetAside), and when a checkout is needed finishCheckout runs
// `jj sparse reset` and removes the checkout marker.
//
// ctx bounds the wait for the working copy's lock and the wait for the clone's lock
// (CloneLocker.LockContext), each of which ends with ctx and is then refused with ctx's reason, and
// every command up to the checkout, update-stale among them. The checkout runs under checkout
// instead, for CheckoutTimeout: a whole checkout of a large repository outlives the bound of the
// steps before it (CheckoutTimeout says how long one took), so the caller names a context that ends
// with its own life, not with that bound.
func ProvisionTask(ctx, checkout context.Context, run Runner, issueWorkspace, branch string, log func(string)) (Workspace, error) {
	issue, err := locationOf(issueWorkspace)
	if err != nil {
		return Workspace{}, err
	}
	task, err := taskLocation(issue, branch)
	if err != nil {
		return Workspace{}, err
	}
	if task.Dir == issue.Dir {
		return Workspace{}, fmt.Errorf("branch %s is the issue's own, whose working copy %s is provisioned with the issue", branch, issue.Dir)
	}
	if log == nil {
		return Workspace{}, errors.New("the provision of a task's working copy names no log")
	}
	if _, err := guardWorkspace(task.Dir, task.Clone, false); err != nil {
		return Workspace{}, err
	}
	if cloned, err := pathExists(filepath.Join(task.Clone, ".jj")); err != nil {
		return Workspace{}, err
	} else if !cloned {
		return Workspace{}, fmt.Errorf("the shared clone %s is not there; the working copy of branch %s is a workspace of it, which the issue's provisioning makes", task.Clone, branch)
	}

	unlockCopy, err := lockTaskCopy(ctx, task.Dir, log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlockCopy()
	if err := clearStaleAside(task.Dir, nil); err != nil {
		return Workspace{}, err
	}
	exists, err := pathExists(task.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if exists {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}

	lock := CloneLock(task.Clone)
	if !lock.TryLock() {
		log(fmt.Sprintf("The shared clone %s is locked by another holder adding or removing a working copy; the working copy of %s waits for its lock", task.Clone, branch))
		if err := lock.LockContext(ctx); err != nil {
			return Workspace{}, err
		}
	}
	store := &storeLock{locker: lock, held: true}
	defer store.unlock()
	unfinished, marked, err := prepareCheckoutMarker(ctx, run, task, exists, nil)
	if err != nil {
		return Workspace{}, err
	}
	if marked {
		exists = false
	}
	if exists {
		if err := restoreGitWorktree(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	} else {
		if _, err := runCheckedOnClone(ctx, run, task.Clone, "git", "fetch", "--branch", exactName(task.Bookmark)); err != nil {
			return Workspace{}, err
		}
		if err := createWorkspace(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	}
	if err := lockGitWorktree(task.Clone, task.Dir); err != nil {
		return Workspace{}, err
	}
	store.unlock()
	if marked {
		if err := deleteResetAside(task.Dir, nil); err != nil {
			return Workspace{}, err
		}
	}
	if unfinished {
		if err := finishCheckout(checkout, run, task, CheckoutTimeout, nil); err != nil {
			return Workspace{}, err
		}
	}
	return task, nil
}
