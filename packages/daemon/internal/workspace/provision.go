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
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

func Provision(ctx context.Context, run Runner, request Request) (Workspace, error) {
	return provision(ctx, run, request, false)
}

func provision(ctx context.Context, run Runner, request Request, onlyNew bool) (Workspace, error) {
	workspace, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, err
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return Workspace{}, err
	}
	if err := checkProvisionRequest(request); err != nil {
		return Workspace{}, err
	}
	workspace.DefaultBranch = request.DefaultBranch
	steps := StepsOf(request.Steps)

	if onlyNew {
		if err := os.MkdirAll(filepath.Dir(workspace.Dir), 0o700); err != nil {
			return Workspace{}, err
		}
		unlock, err := lockTaskCopy(ctx, workspace.Dir, request.Log)
		if err != nil {
			return Workspace{}, err
		}
		defer unlock()
		if request.StoreLock == nil {
			request.StoreLock = CloneLock(workspace.Clone)
		}
	} else if err := clearStaleAside(workspace.Dir, steps); err != nil {
		return Workspace{}, err
	}

	store := &storeLock{locker: request.StoreLock}
	store.lock()
	defer store.unlock()
	exists, err := pathExists(workspace.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if onlyNew {
		if exists {
			return workspace, nil
		}
		if err := clearStaleAside(workspace.Dir, steps); err != nil {
			return Workspace{}, err
		}
	}
	if exists {
		steps.Begin("update-stale")
		if _, err := RunCheckedIn(ctx, run, workspace, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}
	issuePod, err := prepareProvisionClone(ctx, run, workspace, request, steps)
	if err != nil {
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
	if err := configureProvisionClone(ctx, run, workspace, request, issuePod); err != nil {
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

func checkProvisionRequest(request Request) error {
	if request.CredentialHelper == "" {
		return errors.New("workspace credential helper is required")
	}
	if request.Log == nil {
		return errors.New("workspace request names no log")
	}
	if request.DefaultBranch == "" {
		return errors.New("workspace default branch is required")
	}
	if request.Source == nil {
		return errors.New("workspace request names no repository source")
	}
	return request.Source.check(request.Repo)
}

func prepareProvisionClone(ctx context.Context, run Runner, workspace Workspace, request Request, steps Steps) (bool, error) {
	source, err := request.Source.open(request.Repo, workspace.Bookmark, request.DefaultBranch)
	if err != nil {
		return false, err
	}
	source.stepClock = steps
	source.origin = request.Origin
	source.env = request.Origin.trust(source.env)
	defer func() { _ = source.remove() }()
	if err := ensureRepoClone(ctx, run, clock.Real(), workspace.Clone, request.Origin.URL(request.Repo), source); err != nil {
		return false, err
	}
	if err := configureOrigin(ctx, run, workspace.Clone, request.Repo, request.Origin); err != nil {
		return false, err
	}
	if err := ensureFetchConfiguration(ctx, run, workspace.Clone, source); err != nil {
		return false, err
	}
	return source.issue != nil, source.remove()
}

func configureProvisionClone(ctx context.Context, run Runner, workspace Workspace, request Request, issuePod bool) error {
	if err := configureRepositoryCredential(ctx, run, workspace.Clone, request.CredentialHelper); err != nil {
		return err
	}
	if err := configureCloneReads(ctx, run, workspace.Clone); err != nil {
		return err
	}
	if issuePod {
		if err := configureIssueCloneMaintenance(ctx, run, workspace.Clone); err != nil {
			return err
		}
	}
	if err := configurePackWindows(ctx, run, workspace.Clone); err != nil {
		return err
	}
	if err := configureCloneDefaultRepository(ctx, run, workspace.Clone); err != nil {
		return err
	}
	if err := removeRepositoryIdentity(ctx, run, workspace.Clone); err != nil {
		return err
	}
	return excludeCodegraphDirectory(workspace.Clone)
}

func provisionCloneOnly(ctx context.Context, run Runner, workspace Workspace, request Request) error {
	if _, err := guardWorkspace(workspace.Clone, workspace.Clone, false); err != nil {
		return err
	}
	if err := checkProvisionRequest(request); err != nil {
		return err
	}
	if request.StoreLock == nil {
		request.StoreLock = CloneLock(workspace.Clone)
	}
	store := &storeLock{locker: request.StoreLock}
	store.lock()
	defer store.unlock()
	steps := StepsOf(request.Steps)
	issuePod, err := prepareProvisionClone(ctx, run, workspace, request, steps)
	if err != nil {
		return err
	}
	steps.Begin("configuration")
	return configureProvisionClone(ctx, run, workspace, request, issuePod)
}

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

func Bookmark(issue string) string { return claim.IssueBranch(issue) }

const layoutDepth = 4

func CloneRoot(stateDir string) string {
	return filepath.Join(stateDir, "repos", "github.com")
}

func WorkspaceRoot(stateDir string) string { return filepath.Join(stateDir, "workspaces") }

const (
	VirtualRoot     = "/vws/workspaces"
	VirtualStateDir = "/legion"
)

var virtualRoot, virtualStateDir = VirtualRoot, VirtualStateDir

func Location(stateDir string, repository ghrepo.Repository, issue string) (Workspace, error) {
	return LocationIn(WorkspaceRoot(stateDir), stateDir, repository, issue)
}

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

func ReviewRoot(stateDir string) string { return filepath.Join(stateDir, "reviews") }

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
	root, stateDir := filepath.Dir(filepath.Dir(filepath.Dir(dir))), virtualStateDir
	if root != virtualRoot {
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

func TaskCopies(issue Workspace) ([]Workspace, error) {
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
		task, err := taskLocation(issue, issue.Bookmark+"."+part)
		if err != nil || task.Dir != filepath.Join(beside, name) || slices.ContainsFunc(copies, func(w Workspace) bool { return w.Dir == task.Dir }) {
			continue
		}
		copies = append(copies, task)
	}
	return copies, nil
}

func ProvisionTask(ctx, checkout context.Context, run Runner, issueWorkspace, branch string, log func(string)) (Workspace, error) {
	return provisionTaskCopy(ctx, checkout, run, issueWorkspace, branch, log, nil)
}

type taskCopySeed struct {
	lock         sync.Locker
	prepareClone func() error
	pin          func() (string, error)
}

func provisionTaskCopy(ctx, checkout context.Context, run Runner, issueWorkspace, branch string, log func(string), seed *taskCopySeed) (Workspace, error) {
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
	canPrepare := seed != nil && seed.prepareClone != nil
	if canPrepare {
		if err := os.MkdirAll(filepath.Dir(task.Dir), 0o700); err != nil {
			return Workspace{}, err
		}
	} else if err := requireTaskClone(task); err != nil {
		return Workspace{}, err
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
	if !exists && seed != nil && seed.pin == nil {
		return Workspace{}, fmt.Errorf("the task copy %s does not exist and no revision was requested", task.Dir)
	}
	if canPrepare {
		if !exists {
			if err := seed.prepareClone(); err != nil {
				return Workspace{}, err
			}
		}
		if err := requireTaskClone(task); err != nil {
			return Workspace{}, err
		}
	}
	if exists && seed != nil {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "--ignore-working-copy", "root"}); err != nil {
			return Workspace{}, err
		}
	} else if exists {
		if _, err := RunCheckedIn(ctx, run, task, []string{"jj", "workspace", "update-stale"}); err != nil {
			return Workspace{}, err
		}
	}

	var sharedLock sync.Locker
	if seed != nil {
		sharedLock = seed.lock
	}
	if sharedLock == nil {
		sharedLock = CloneLock(task.Clone)
	}
	store := &storeLock{locker: sharedLock}
	if lock, ok := sharedLock.(*CloneLocker); ok {
		if !lock.TryLock() {
			log(fmt.Sprintf("The shared clone %s is locked by another holder adding or removing a working copy; the working copy of %s waits for its lock", task.Clone, branch))
			if err := lock.LockContext(ctx); err != nil {
				return Workspace{}, err
			}
		}
		store.held = true
	} else {
		store.lock()
	}
	defer store.unlock()
	var unfinished, marked bool
	if exists && seed != nil {
		if err := restoreGitWorktree(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
		if _, err := exactCheckoutGitDir(ctx, run, task); err != nil {
			return Workspace{}, err
		}
		unfinished, err = resumeExactCheckout(ctx, run, task)
	} else {
		unfinished, marked, err = prepareCheckoutMarker(ctx, run, task, exists, nil)
	}
	if err != nil {
		return Workspace{}, err
	}
	if marked {
		exists = false
	}
	if exists {
		if seed == nil {
			if err := restoreGitWorktree(ctx, run, task, log); err != nil {
				return Workspace{}, err
			}
		}
	} else if seed != nil {
		revision, err := seed.pin()
		if err != nil {
			return Workspace{}, err
		}
		if err := setExactCreationPending(task.Dir, true); err != nil {
			return Workspace{}, err
		}
		if err := registerWorkspace(ctx, run, task, revision, nil); err != nil {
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
		finish := finishCheckout
		if seed != nil {
			finish = finishExactCheckout
		}
		if err := finish(checkout, run, task, CheckoutTimeout, nil); err != nil {
			return Workspace{}, err
		}
	}
	return task, nil
}

func requireTaskClone(task Workspace) error {
	cloned, err := pathExists(filepath.Join(task.Clone, ".jj"))
	if err == nil && !cloned {
		return fmt.Errorf("the shared clone %s is not there; the working copy of branch %s is a workspace of it, which the issue's provisioning makes", task.Clone, task.Bookmark)
	}
	return err
}
