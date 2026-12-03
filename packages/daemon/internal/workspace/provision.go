package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
// workspace-reset), its directory renamed aside, and provisioned again from nothing, as a workspace
// that was never there: its bookmark, creation record, marker and checkout (createWorkspace). Once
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

	// Lstat, so a link left at the aside path is found, and removed rather than followed.
	aside := removingPath(workspace.Dir)
	if _, err := os.Lstat(aside); err == nil {
		request.Steps.Begin("workspace-delete")
		if err := rolefile.RemoveTree(aside); err != nil {
			return Workspace{}, fmt.Errorf("provision workspace %s: clear a stale removal-in-progress directory: %w", workspace.Dir, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Workspace{}, fmt.Errorf("provision workspace %s: read whether a removal-in-progress directory is there: %w", workspace.Dir, err)
	}

	store := &storeLock{locker: request.StoreLock}
	store.lock()
	defer store.unlock()
	exists, err := pathExists(workspace.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if exists {
		request.Steps.Begin("update-stale")
		if _, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}
	source, err := request.Source.open(request.Repo, workspace.Bookmark, request.DefaultBranch)
	if err != nil {
		return Workspace{}, err
	}
	source.steps = request.Steps
	defer func() {
		_ = source.remove()
	}()
	if err := ensureRepoClone(ctx, run, clock.Real(), workspace.Clone, GitHubURL(request.Repo), source); err != nil {
		return Workspace{}, err
	}
	if err := ensureFetchConfiguration(ctx, run, workspace.Clone, source); err != nil {
		return Workspace{}, err
	}
	if err := source.remove(); err != nil {
		return Workspace{}, err
	}

	checkout, marked := !exists, false
	if exists {
		request.Steps.Begin("checkout-check")
		// A workspace whose checkout never finished — registered with no files, then the checkout
		// failed or the daemon stopped — is checked out now, or its pane would start in an empty
		// working copy.
		whole, err := CheckedOut(ctx, run, workspace)
		if err != nil {
			return Workspace{}, err
		}
		checkout = !whole
		if whole {
			// A crash between the checkout's end and the marker's removal can leave the marker
			// behind on a finished workspace; remove it so it never marks a later sparse clear. A
			// tmux launch sends such a workspace here before its pane starts (the daemon's
			// outbox.unprovisioned), as an issue pod's start does every workspace.
			err = removeCheckoutMarker(workspace.Dir)
		} else {
			marked, err = HasCheckoutMarker(workspace.Dir)
		}
		if err != nil {
			return Workspace{}, err
		}
	}
	if marked {
		request.Steps.Begin("workspace-reset")
		if err := resetUnfinishedWorkspace(ctx, run, workspace); err != nil {
			return Workspace{}, err
		}
		exists = false
	}

	request.Steps.Begin("workspace-registration")
	if exists {
		if err := restoreGitWorktree(ctx, run, workspace, request.Log); err != nil {
			return Workspace{}, err
		}
	} else {
		// createWorkspace marks the workspace (checkoutMarkerFile) as soon as its `jj workspace
		// add` has registered it with no file, so a provision stopped anywhere from there to the
		// checkout's end leaves it marked.
		if err := createWorkspace(ctx, run, workspace, request.Log); err != nil {
			return Workspace{}, err
		}
	}
	request.Steps.Begin("configuration")
	// Every workspace provisioning touches has its git worktree entry locked, one added before
	// provisioning locked any included, so a bare `git worktree prune` that cannot see it skips it.
	if err := lockGitWorktree(workspace.Clone, workspace.Dir); err != nil {
		return Workspace{}, err
	}
	if err := configureRepositoryCredential(ctx, run, workspace.Clone, request.CredentialHelper); err != nil {
		return Workspace{}, err
	}
	// Every provision runs these, so a clone made before a setting existed takes it at its next
	// provision.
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
	// Keeps every future `codegraph init`/`index` in this workspace — the host warm-up's, and a
	// worker's own `codegraph` tool call inside a pod, which this function also provisions
	// (cmd/legion workspace-init) — from ever getting its `.codegraph/` tracked. CodeGraph's own
	// generated `.codegraph/.gitignore` is `*` then `!.gitignore`, so that one file stays visible
	// to git; without this, jj's default auto-track snapshots it into the workspace's own change
	// (confirmed empirically: `jj status` under an empty HOME showed `.codegraph/.gitignore`
	// newly added after a bare `codegraph init`). `.git/info/exclude` is local to this shared
	// clone, read by every workspace of it (git worktrees share one `info/exclude` through their
	// common git directory) and by jj (confirmed the same way: with the line added first, the
	// same `codegraph init` left `jj status` clean), so this needs no global git configuration
	// anywhere a workspace of this clone is used.
	if err := excludeCodegraphDirectory(workspace.Clone); err != nil {
		return Workspace{}, err
	}
	// The checkout writes the issue's working copy, every file of the tree, into the workspace the
	// registration made with no files: past the shared clone's own clone, whose size-following
	// steps share one CloneTimeout of their own (ensureRepoClone, above), it is the one step whose
	// time follows the repository's size, and it writes nothing of the shared clone's, so it runs
	// with the store lock let go, beside other issues' checkouts, holding one of the places the
	// daemon bounds checkouts by.
	//
	// It is also the one command past those steps that no change of this repository's makes fit
	// CommandTimeout's five minutes: one write of the largest repository a project then worked
	// in took nine minutes in an issue pod (CheckoutTimeout), and the runner killing it there
	// failed the whole provision and spent one of the claim's three launches. So this command
	// alone takes CheckoutTimeout (request.checkoutBound), and every provisioning command but it
	// and those steps keeps the runner's slow-command budget.
	store.unlock()
	// A workspace-reset renamed the old workspace aside; delete it before the checkout, so the
	// space it held is free before the new tree is written.
	if marked {
		request.Steps.Begin("workspace-delete")
		if err := rolefile.RemoveTree(aside); err != nil {
			return Workspace{}, fmt.Errorf("reset workspace %s: remove its directory: %w", workspace.Dir, err)
		}
	}
	if checkout {
		request.Steps.Begin("checkout")
		release, err := request.checkoutPlace(ctx)
		if err != nil {
			return Workspace{}, fmt.Errorf("check out workspace %s: wait for a checkout's place: %w", workspace.Dir, err)
		}
		_, err = runCheckedInWithin(ctx, run, workspace, request.checkoutBound(), []string{"jj", "sparse", "reset"})
		release()
		if err != nil {
			return Workspace{}, fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
		}
		// A workspace that carried no marker (an agent cleared its patterns) has none to remove,
		// which removeCheckoutMarker takes as done.
		if err := removeCheckoutMarker(workspace.Dir); err != nil {
			return Workspace{}, fmt.Errorf("check out workspace %s: %w", workspace.Dir, err)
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
	// A clone sits at <clone root>/<owner>/<name> (Location), so the root it sits in is its
	// grandparent, and the clone itself is under that root. The clone's own case is therefore
	// first, for the refusal that names what the directory is. Both come before jj runs at all.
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

// whyACloneHasNoAnswer is the tail of both CheckedOut refusals.
const whyACloneHasNoAnswer = " A clone holds no sparse pattern by design, because it carries no working tree. An answer of false here reads as an unfinished checkout, and the caller then writes the whole tree into the clone"

// underDirectory is whether dir is root or lies below it, compared one path segment at a time
// (filepath.Rel, then filepath.IsLocal, as cmd/legion's sessions.go and runtime/sandbox's
// manifest.go compare a path with its root). A string prefix would call /a/bc a child of /a/b.
func underDirectory(root, dir string) bool {
	relative, err := filepath.Rel(root, dir)
	if err != nil {
		return false
	}
	return filepath.IsLocal(relative)
}

// excludeLimit bounds how much of the shared clone's .git/info/exclude excludeCodegraphDirectory
// reads: an exclude file a person or a tool wrote can pass gitdirLimit's 4 KiB, and one past a
// MiB is no list of patterns anyone keeps, so it is refused rather than read whole into memory.
const excludeLimit = 1 << 20

// excludeCodegraphDirectory appends ".codegraph/" to cloneDir's ".git/info/exclude" unless a
// line already matches it exactly, so repeated provisioning of the same clone writes it once. A
// missing .git or info directory is made at 0700, and a missing exclude file at 0600.
//
// The file is on the issue's volume, which every role of the pod writes, and the call runs under
// whatever Provision's caller holds: the tmux daemon's outbox, with the repository's store lock
// held, which every later provision and removal of the repository waits on. So it is opened once,
// read and appended to through that one descriptor, and opened as rolefile.OpenRegular opens a file
// a role can write: a symlink there is refused rather than followed, which would grow whatever file
// the link names, and a fifo or a device is refused rather than waited on, in its open or its read.
// A directory, or a file larger than excludeLimit, is refused too, each naming the file. The clone
// and the two directories between it and the file are opened the same way, without following a
// link (rolefile.OpenDirectory), each under the descriptor of the one above it, so a link a role
// leaves at .git or at info is refused as one at the file is, and nothing below the clone is
// reached by a path a role could swap between two opens.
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

// layoutDepth is how many directories below the state directory a shared clone and a workspace
// each sit (Location): repos/<host>/<owner>/<name>, and workspaces/<owner>/<name>/<issue>.
const layoutDepth = 4

// CloneRoot is the directory under stateDir that holds every repository's shared clone, each at
// <owner>/<name> below it (Location).
func CloneRoot(stateDir string) string {
	return filepath.Join(stateDir, "repos", "github.com")
}

// Location is the deterministic workspace location Provision creates for one issue, and the shared
// clone it is a jj workspace of. The repository arrives parsed (ghrepo.Parse); a `.` or `..`
// issue is refused: joined under the repository's workspaces directory it names that directory,
// or its owner's, and Remove deletes a workspace directory whole.
func Location(stateDir string, repository ghrepo.Repository, issue string) (Workspace, error) {
	if repository.IsZero() {
		return Workspace{}, errors.New("workspace repository is required")
	}
	if stateDir == "" {
		return Workspace{}, fmt.Errorf("workspace state directory is required")
	}
	if issue == "." || issue == ".." {
		return Workspace{}, fmt.Errorf("workspace issue %q is a %q segment; want an issue key", issue, issue)
	}
	if issue == "" || issue != filepath.Base(issue) {
		return Workspace{}, fmt.Errorf("workspace issue must be a single path component")
	}
	return Workspace{
		Dir:      filepath.Join(stateDir, "workspaces", repository.Owner(), repository.Name(), strings.ToLower(issue)),
		Bookmark: Bookmark(issue),
		Clone:    filepath.Join(CloneRoot(stateDir), repository.Owner(), repository.Name()),
		Repo:     repository,
	}, nil
}

// ReviewRoot is the directory under stateDir that holds every reviewer's clone, each at
// <owner>/<name>/<issue> below it (ReviewLocation): under tmux the daemon's state directory, and
// in a pod the issue's volume, where every role but the reviewer has it covered
// (internal/launcher's role-init).
func ReviewRoot(stateDir string) string { return filepath.Join(stateDir, "reviews") }

// ReviewLocation is the reviewer's own clone of issue's repository (ProvisionReviewClone),
// <state>/reviews/<owner>/<name>/<issue>: beside the shared clone and the issue's workspace, and
// under neither, so no other role's work reaches it. It refuses what Location refuses.
func ReviewLocation(stateDir string, repository ghrepo.Repository, issue string) (string, error) {
	located, err := Location(stateDir, repository, issue)
	if err != nil {
		return "", err
	}
	return filepath.Join(ReviewRoot(stateDir), repository.Owner(), repository.Name(), filepath.Base(located.Dir)), nil
}

// IssueWorkspace is the issue's own workspace (Location) when dir is a reviewer's clone
// (ReviewLocation) of that issue, read out of dir's path alone as locationOf reads a workspace's,
// and dir itself otherwise: the reviewer's LEGION_WORKSPACE is its clone, and what works the
// issue's workspace whichever role's variable it reads — a pod launcher's git lock sweep, and its
// read of whether the workspace was made again since a session was written — works the workspace
// this answers.
func IssueWorkspace(dir string) string {
	stateDir := stateDirOf(dir)
	owner, name := filepath.Base(filepath.Dir(filepath.Dir(dir))), filepath.Base(filepath.Dir(dir))
	repository, err := ghrepo.Parse("workspace repository", owner+"/"+name)
	if err != nil {
		return dir
	}
	if review, err := ReviewLocation(stateDir, repository, filepath.Base(dir)); err != nil || review != dir {
		return dir
	}
	located, err := Location(stateDir, repository, filepath.Base(dir))
	if err != nil {
		return dir
	}
	return located.Dir
}

// stateDirOf is the state directory of a path layoutDepth below it: a workspace, a shared clone
// or a reviewer's clone.
func stateDirOf(dir string) string {
	for range layoutDepth {
		dir = filepath.Dir(dir)
	}
	return dir
}

// locationOf is the workspace Location puts at dir, read out of dir's path alone: the owner and
// the name are the two directories above dir's own, the issue is dir's own base name, and the
// state directory is layoutDepth above it. A dir Location does not put exactly there — one too
// shallow for the layout, one whose owner and name are no repository, one whose issue Location
// would case differently — is in no layout this inverts, and is refused rather than guessed at.
//
// It reads no file and is the one inverse of Location the daemon keeps: located asks it whether
// the pair it was handed is a workspace Location names, and layoutWorkspace asks it for the clone
// of a directory a process stands in. A caller's own refusals — the derivation's absolute path
// among them — stay with that caller.
func locationOf(dir string) (Workspace, error) {
	stateDir := stateDirOf(dir)
	owner, name := filepath.Base(filepath.Dir(filepath.Dir(dir))), filepath.Base(filepath.Dir(dir))
	repository, err := ghrepo.Parse("workspace repository", owner+"/"+name)
	if err != nil {
		return Workspace{}, err
	}
	want, err := Location(stateDir, repository, filepath.Base(dir))
	if err != nil {
		return Workspace{}, err
	}
	if want.Dir != dir {
		return Workspace{}, fmt.Errorf("the workspace of %s under %s lies at %s", repository, stateDir, want.Dir)
	}
	return want, nil
}

// layoutWorkspace is the workspace at dir, cleaned, with the clone its place in the layout derives
// (locationOf), from dir's path and from nothing inside dir: the derivation that WorkspaceOf
// (gitworktree.go) and GuardJJ (config.go) both make for a directory a process other than the
// daemon's own runner stands in. A dir that is no absolute path, or that the layout does not
// account for, is refused, naming it.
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

// located is whether workspace's directory and clone are the pair Location derives for the issue
// its directory names: <state>/workspaces/<owner>/<repo>/<issue> beside
// <state>/repos/github.com/<owner>/<repo>. The directory is a string like any other input, so
// locationOf is asked what Location makes of it, and it answers only for a directory that is
// already the one Location would name; the clone it answers is what is left to compare.
func located(workspace Workspace) bool {
	want, err := locationOf(workspace.Dir)
	return err == nil && want.Clone == workspace.Clone
}

// Name is the name of the working copy of the task whose branch is branch: the branch without
// legion/, so <KEY> for the issue's own branch and <KEY>.<part> for a task's, the part being what
// claim.BranchTask reads after the key, a slug or a slug and the number of a later give of it.
// Location takes the name in place of an issue key, which gives the working copy's directory, the
// name lower-cased, beside the issue's, and its bookmark, the branch itself. A branch that
// claim.BranchTask refuses is refused: one of no issue, of no task of one, or whose part is a word
// no slug may be, such as `removing`, which would put the working copy where Remove renames a
// working copy aside (removingSuffix) before it deletes it.
func Name(branch string) (string, error) {
	_, name, ok := claim.BranchName(branch)
	if !ok {
		return "", fmt.Errorf("%q is no branch of an issue or of a task of one", branch)
	}
	return name, nil
}

// TaskDir is the directory of the working copy of the task whose branch is branch, derived from
// the directory of its issue's own working copy, issueWorkspace (a role's LEGION_WORKSPACE), and
// the branch, never from a path anyone sends: issueWorkspace itself for "" and for the issue's own
// branch, and the directory beside it that Location names for the task (Name) otherwise.
// issueWorkspace must be a working copy Location names, and branch one of its issue's: a branch of
// another issue is refused.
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

// taskLocation is the working copy Location names for the task whose branch is branch, of the
// issue whose own working copy is issue: of the same clone, in the same directory of workspaces.
// locationOf reads the issue's key from its directory, which Location lower-cases, so the key is
// compared in lower case.
func taskLocation(issue Workspace, branch string) (Workspace, error) {
	name, err := Name(branch)
	if err != nil {
		return Workspace{}, err
	}
	key, _, _ := strings.Cut(name, ".")
	if strings.ToLower(key) != filepath.Base(issue.Dir) {
		return Workspace{}, fmt.Errorf("branch %s is of issue %s, not of the issue whose working copy is %s", branch, key, issue.Dir)
	}
	return Location(stateDirOf(issue.Dir), issue.Repo, name)
}

// ProvisionTask makes the working copy of the task whose branch is branch, beside its issue's own
// working copy issueWorkspace (TaskDir), and returns it: a jj workspace of the clone the issue's is
// a workspace of, on the task's branch as origin has it. The branch is on GitHub from the task's
// start, made by the daemon before any step of the task starts, so ProvisionTask needs no default
// branch, and a branch that neither the clone nor origin has is refused by name (createWorkspace)
// rather than started anywhere else. A pane's or a pod's shim calls it, holding no credential of
// provisioning's: the fetch goes through the clone's own origin and its credential helper, which
// the issue's provisioning wrote, and brings that one branch.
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
// Under that lock, a working copy that is there is brought up to date (update-stale) before the
// clone's lock is taken: update-stale still waits for jj's lock of the working copy while a jj
// command of the task's own role holds it, and a provision that waited so with the clone's lock
// held would keep every other provision and removal of the clone waiting as long. Then, under the
// clone's lock across processes (CloneLock), which the daemon's store lock takes too, it runs what
// belongs to the shared clone: for a new working copy the fetch and the workspace's registration
// with no files (createWorkspace); for one that is there the restore of its git worktree entry where
// a prune deleted it (restoreGitWorktree) and CheckedOut, which reads with --ignore-working-copy;
// and for both the lock of its git worktree entry. As in Provision, the restore runs after
// update-stale and restores git's HEAD where jj left it, so the next jj command does not interpret
// it as a checkout made in git. The clone's lock is let go before the checkout, which writes the
// working copy alone.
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
	// Lstat, so a link left at the aside path is found, and removed rather than followed.
	aside := removingPath(task.Dir)
	if _, err := os.Lstat(aside); err == nil {
		if err := rolefile.RemoveTree(aside); err != nil {
			return Workspace{}, fmt.Errorf("provision workspace %s: clear a stale removal-in-progress directory: %w", task.Dir, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return Workspace{}, fmt.Errorf("provision workspace %s: read whether a removal-in-progress directory is there: %w", task.Dir, err)
	}
	exists, err := pathExists(task.Dir)
	if err != nil {
		return Workspace{}, err
	}
	// update-stale can wait for jj's lock of the working copy, held by a jj command of the task's
	// role, so it runs before the clone's lock is taken, and before the restore of the git worktree
	// entry, as Provision runs it.
	if exists {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}

	// A wait for the lock is told before it begins, so the log says why a provision stands still.
	lock := CloneLock(task.Clone)
	if !lock.TryLock() {
		log(fmt.Sprintf("The shared clone %s is locked by another holder adding or removing a working copy; the working copy of %s waits for its lock", task.Clone, branch))
		if err := lock.LockContext(ctx); err != nil {
			return Workspace{}, err
		}
	}
	store := &storeLock{locker: lock, held: true}
	defer store.unlock()
	unfinished, marked := !exists, false
	if exists {
		whole, err := CheckedOut(ctx, run, task)
		if err != nil {
			return Workspace{}, err
		}
		unfinished = !whole
		if whole {
			// A crash between the checkout's end and the marker's removal can leave the marker
			// behind on a finished workspace; remove it so it never marks a later sparse clear.
			err = removeCheckoutMarker(task.Dir)
		} else {
			marked, err = HasCheckoutMarker(task.Dir)
		}
		if err != nil {
			return Workspace{}, err
		}
	}
	if marked {
		if err := resetUnfinishedWorkspace(ctx, run, task); err != nil {
			return Workspace{}, err
		}
		exists = false
	}
	if exists {
		if err := restoreGitWorktree(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	} else {
		// The fetch takes no snapshot of the clone's working copy (onClone), as provisioning's own
		// fetch takes none.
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
	// The checkout writes the working copy alone, and holds jj's lock of it for as long as
	// CheckoutTimeout, so it runs with the clone's lock let go and the working copy's own held.
	store.unlock()
	// A workspace-reset renamed the old workspace aside; delete it before the checkout, so the
	// space it held is free before the new tree is written.
	if marked {
		if err := rolefile.RemoveTree(aside); err != nil {
			return Workspace{}, fmt.Errorf("reset workspace %s: remove its directory: %w", task.Dir, err)
		}
	}
	if unfinished {
		if _, err := runCheckedInWithin(checkout, run, task, CheckoutTimeout, []string{"jj", "sparse", "reset"}); err != nil {
			return Workspace{}, fmt.Errorf("check out workspace %s: %w", task.Dir, err)
		}
		// A workspace that carried no marker (an agent cleared its patterns) has none to remove,
		// which removeCheckoutMarker takes as done.
		if err := removeCheckoutMarker(task.Dir); err != nil {
			return Workspace{}, fmt.Errorf("check out workspace %s: %w", task.Dir, err)
		}
	}
	return task, nil
}
