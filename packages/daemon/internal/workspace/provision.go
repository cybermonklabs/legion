package workspace

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"golang.org/x/sys/unix"
)

const TaskBranchesEnv = "LEGION_WORKSPACE_TASK_BRANCHES"

var ErrTaskRestoreRefused = errors.New("task working copy restore refused")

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
	if err := updateCopyAndClone(ctx, run, request, workspace, exists, steps); err != nil {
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

func updateCopyAndClone(ctx context.Context, run Runner, request Request, workspace Workspace, exists bool, steps Steps) error {
	if !exists {
		return updateClone(ctx, run, request, workspace, steps, false)
	}
	beforeJoin := func() error {
		if _, ok := request.Source.(issuePodSource); ok {
			return migrateIssueAgentMaintenance(ctx, run, workspace)
		}
		return nil
	}
	problem := updateRetainedWorkspace(ctx, run, workspace, steps, request.Log, beforeJoin)
	repairFailed := problem != nil
	if !repairFailed {
		problem = updateClone(ctx, run, request, workspace, steps, false)
	}
	if problem == nil {
		return nil
	}
	refetched, err := refetchCloneAfterMissingObject(ctx, run, request, workspace, steps, problem)
	if refetched {
		if err != nil {
			return err
		}
		err := updateRetainedWorkspace(ctx, run, workspace, steps, request.Log, beforeJoin)
		if err == nil {
			return nil
		}
		problem = fmt.Errorf("%w\nthe second try, with the clone up to date, failed: %w", problem, err)
		repairFailed = true
	}
	if !repairFailed || ctx.Err() != nil || errors.Is(problem, ErrAgentMaintenanceMigration) {
		return problem
	}
	if err := reopenIssueCopyAfterRepair(ctx, run, request, workspace, problem); err != nil || refetched {
		return err
	}
	problem = updateClone(ctx, run, request, workspace, steps, false)
	_, err = refetchCloneAfterMissingObject(ctx, run, request, workspace, steps, problem)
	return err
}

func refetchCloneAfterMissingObject(ctx context.Context, run Runner, request Request, workspace Workspace, steps Steps, problem error) (bool, error) {
	if problem == nil || errors.Is(problem, ErrAgentMaintenanceMigration) || !lacksObject(problem.Error()) {
		return false, problem
	}
	if cloned, err := pathExists(filepath.Join(workspace.Clone, ".jj")); err != nil || !cloned {
		return false, problem
	}
	request.Log("the shared clone lacks an object; fetching its history and trying once more: " + flatLine(problem))
	if err := updateClone(ctx, run, request, workspace, steps, true); err != nil {
		return true, fmt.Errorf("%w\nbringing the clone up to date for a second try failed: %w", problem, err)
	}
	return true, nil
}

func reopenIssueCopyAfterRepair(ctx context.Context, run Runner, request Request, workspace Workspace, problem error) error {
	mismatch := func(err error) error {
		return fmt.Errorf("checkout mismatch for issue %s in %s: %w", request.Issue, workspace.Dir, err)
	}
	if taskCheckoutLayoutMismatch(problem) {
		return mismatch(problem)
	}
	if _, err := CheckedOut(ctx, run, workspace); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return mismatch(errors.Join(err, problem))
	}
	copy := staleWorkspace{ctx, run, workspace}
	revision := ""
	if recorded, err := copy.checkoutOperation(); err == nil {
		revision, _ = copy.commitAt(recorded)
	}
	if !commitid.Valid(revision) {
		revision, _ = copy.read("log", "--no-graph", "-r", "present(@)", "-T", "commit_id")
	}
	if !commitid.Valid(revision) {
		revision, _ = copy.worktreeGit("rev-parse", "--verify", "HEAD")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	at := " at commit " + revision
	if !commitid.Valid(revision) {
		at = " with its recorded revision unavailable"
	}
	request.Log(fmt.Sprintf("%s: reopening working copy %s%s after a Jujutsu repair failed: %s", request.Issue, workspace.Dir, at, flatLine(problem)))
	return nil
}

var objectLacked = regexp.MustCompile(`(?m)Object ([0-9a-f]+) of type \w+ not found|^error: could not parse commit ([0-9a-f]+)$`)

func lacksObject(said string) bool {
	return slices.ContainsFunc(objectLacked.FindAllStringSubmatch(said, -1), func(match []string) bool {
		return commitid.Valid(match[1]) || commitid.Valid(match[2])
	})
}

func updateClone(ctx context.Context, run Runner, request Request, workspace Workspace, steps Steps, refetch bool) error {
	source, err := request.Source.open(request.Repo, workspace.Bookmark, request.DefaultBranch)
	if err != nil {
		return err
	}
	source.stepClock = steps
	source.origin = request.Origin
	source.env = request.Origin.trust(source.env)
	defer func() {
		_ = source.remove()
	}()
	if err := ensureRepoClone(ctx, run, clock.Real(), workspace.Clone, request.Origin.URL(request.Repo), source); err != nil {
		return err
	}
	if source.issue != nil {
		source.issue.refetch = refetch
		if err := migrateIssueAgentMaintenance(ctx, run, workspace); err != nil {
			return err
		}
	}
	if err := configureOrigin(ctx, run, workspace.Clone, request.Repo, request.Origin); err != nil {
		return err
	}
	if err := ensureFetchConfiguration(ctx, run, workspace.Clone, source); err != nil {
		return err
	}
	return source.remove()
}

const (
	TaskRepositoryVariable    = "LEGION_TASK_REPOSITORY"
	TaskDefaultBranchVariable = "LEGION_TASK_REPOSITORY_DEFAULT_BRANCH"
	TaskWorktreeNameVariable  = "LEGION_TASK_WORKTREE_NAME"
	TaskWorktreeHeadVariable  = "LEGION_TASK_WORKTREE_REVISION"
)

// A pod can start several roles for the same outside repository. Hold the existing working
// copy lock even before its repository has a git directory of its own to lock.
func ProvisionOutsideRepository(ctx context.Context, run Runner, request Request) (Workspace, error) {
	place, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, err
	}
	if err := os.MkdirAll(filepath.Dir(place.Dir), 0o755); err != nil {
		return Workspace{}, err
	}
	unlock, err := lockTaskCopy(ctx, place.Dir, request.Log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlock()
	unprovisioned, err := Unprovisioned(ctx, run, place)
	if err != nil || unprovisioned == "" {
		return place, err
	}
	request.StoreLock = CloneLock(place.Clone)
	return Provision(ctx, run, request)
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

const nativeTaskSuffix = ".native"

// NativeTaskWorktree names the copy for a native placement key in a namespace
// that no legacy task branch can occupy.
func NativeTaskWorktree(issue, placeKey string) string {
	key := sha256.Sum256([]byte(placeKey))
	return claim.TaskBranch(issue, fmt.Sprintf("task-%x", key[:16])) + nativeTaskSuffix
}

func workspaceName(branch string) (string, error) {
	if _, name, ok := claim.BranchName(branch); ok {
		return name, nil
	}
	if base, native := strings.CutSuffix(branch, nativeTaskSuffix); native {
		if _, name, ok := claim.BranchName(base); ok {
			_, part, _ := strings.Cut(name, ".")
			if digest, ok := strings.CutPrefix(part, "task-"); ok && len(digest) == 32 {
				if _, err := hex.DecodeString(digest); err == nil {
					return name + nativeTaskSuffix, nil
				}
			}
		}
	}
	return "", fmt.Errorf("%q is no branch of an issue or of a task of one", branch)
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
	located.DefaultBranch = issue.DefaultBranch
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

func RestoreTaskCopies(ctx context.Context, run Runner, request Request, issue Workspace, branches []string) (err error) {
	onDisk, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return OutsideVolume(err)
	}
	if issue.Dir != onDisk.Dir {
		credential, openErr := request.Source.open(issue.Repo, issue.Bookmark, issue.DefaultBranch)
		if openErr != nil {
			return OutsideVolume(openErr)
		}
		defer func() { err = errors.Join(err, OutsideVolume(credential.remove())) }()
		env := merge(request.Origin.trust(credential.env), isolatedGitConfig)
		run = taskRestoreRunner{Runner: run, credential: credential, env: env}
	}
	for _, branch := range branches {
		if _, err := provisionTask(ctx, ctx, run, onDisk, branch, request.Log, true); err != nil {
			if !errors.Is(err, ErrOutsideVolume) {
				err = fmt.Errorf("%w: %w", ErrTaskRestoreRefused, err)
			}
			return fmt.Errorf("restore the working copy of %s: %w", branch, err)
		}
	}
	return nil
}

type taskRestoreRunner struct {
	Runner
	credential remote
	env        []string
}

func (r taskRestoreRunner) Run(ctx context.Context, command Command) (Result, error) {
	command.Env = merge(command.Env, r.env)
	result, err := r.Runner.Run(ctx, command)
	result.Stdout = r.credential.scrub(result.Stdout)
	result.Stderr = r.credential.scrub(result.Stderr)
	if err == nil && result.ExitCode != 0 && gitOriginFailure(result) {
		err = OutsideVolume(errors.New(strings.TrimSpace(result.Stderr)))
	}
	return result, err
}

func ProvisionTask(ctx, checkout context.Context, run Runner, issueWorkspace, branch string, log func(string)) (Workspace, error) {
	issue, err := locationOf(issueWorkspace)
	if err != nil {
		return Workspace{}, err
	}
	return provisionTask(ctx, checkout, run, issue, branch, log, false)
}

// ProvisionTaskAt opens an existing task workspace or creates it at revision. A missing
// revision permits reopening only. The name selects the directory and Jujutsu workspace.
func ProvisionTaskAt(ctx context.Context, run Runner, issue Workspace, name, revision string, log func(string), locker sync.Locker, origin ReviewOrigin) (Workspace, error) {
	if revision != "" && !commitid.Valid(revision) {
		return Workspace{}, fmt.Errorf("task workspace %s needs a full commit ID, got %q", name, revision)
	}
	if !located(issue) {
		return Workspace{}, fmt.Errorf("task workspace %s has an invalid issue checkout %s", name, issue.Dir)
	}
	return provisionTaskCopy(ctx, ctx, run, issue, name, log, taskCheckout{
		revision: revision, locker: locker, origin: origin, existingOnly: revision == "",
	})
}

// ProvisionPodTaskAt opens an assigned task copy with the issue pod's Git credential helper.
func ProvisionPodTaskAt(ctx context.Context, run Runner, dir, defaultBranch, name, revision string, gitOrigin GitOrigin, log func(string)) (Workspace, error) {
	issue, err := layoutWorkspace(dir)
	if err != nil {
		return Workspace{}, &TaskCheckoutUnavailable{Revision: revision, Err: err}
	}
	issue.DefaultBranch = defaultBranch
	if gitOrigin.Base != "" && gitOrigin.CAFile == "" {
		gitOrigin.CAFile, _ = keptOriginCA(issue.Clone)
	}
	origin := originWithHelper(gitOrigin.URL(issue.Repo), GitHubCredentialHelper).Trusting(gitOrigin)
	return ProvisionTaskAt(ctx, run, issue, name, revision, log, nil, origin)
}

type taskCheckout struct {
	revision     string
	locker       sync.Locker
	origin       ReviewOrigin
	restore      bool
	existingOnly bool
}

// TaskCheckoutUnavailable names the requested revision when its assigned workspace cannot open.
type TaskCheckoutUnavailable struct {
	Revision string
	Err      error
}

func (e *TaskCheckoutUnavailable) Error() string                    { return e.Err.Error() }
func (e *TaskCheckoutUnavailable) Unwrap() error                    { return e.Err }
func (e *TaskCheckoutUnavailable) CheckoutMismatchRevision() string { return e.Revision }

func (start taskCheckout) openError(ctx context.Context, err error) error {
	if start.revision == "" && !start.existingOnly || ctx.Err() != nil {
		return err
	}
	var exit workspaceCommandExit
	if taskCheckoutLayoutMismatch(err) || start.revision != "" && errors.As(err, &exit) {
		return &TaskCheckoutUnavailable{Revision: start.revision, Err: err}
	}
	return err
}

func taskCheckoutLayoutMismatch(err error) bool {
	var layout workspaceLayoutError
	if !errors.As(err, &layout) {
		return false
	}
	var pathErr *fs.PathError
	return !errors.As(layout, &pathErr) || errors.Is(pathErr, fs.ErrNotExist) ||
		errors.Is(pathErr, unix.ENOTDIR) || errors.Is(pathErr, unix.ELOOP) ||
		errors.Is(pathErr, unix.ENAMETOOLONG) || errors.Is(pathErr, unix.EINVAL)
}

func provisionTask(ctx, checkout context.Context, run Runner, issue Workspace, branch string, log func(string), restore bool) (Workspace, error) {
	return provisionTaskCopy(ctx, checkout, run, issue, branch, log, taskCheckout{restore: restore})
}

func provisionTaskCopy(ctx, checkout context.Context, run Runner, issue Workspace, branch string, log func(string), start taskCheckout) (Workspace, error) {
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
		return Workspace{}, start.openError(ctx, err)
	}
	if cloned, err := pathExists(filepath.Join(task.Clone, ".jj")); err != nil {
		return Workspace{}, err
	} else if !cloned {
		return Workspace{}, fmt.Errorf("the shared clone %s is not there; the working copy of branch %s is a workspace of it, which the issue's provisioning makes", task.Clone, branch)
	}
	if start.restore {
		if exists, err := pathExists(task.Dir); err != nil {
			return Workspace{}, err
		} else if !exists {
			rows, err := readBookmark(ctx, run, task, task.Bookmark)
			if err != nil {
				return Workspace{}, err
			}
			if !rows.origin.present {
				return Workspace{}, nil
			}
			if err := workspaceBookmarkRefusal(task, rows); err != nil {
				return Workspace{}, err
			}
		}
	}
	if err := os.MkdirAll(filepath.Dir(task.Dir), 0o700); err != nil {
		return Workspace{}, fmt.Errorf("create workspace parent: %w", err)
	}

	unlockCopy, err := lockTaskCopy(ctx, task.Dir, log)
	if err != nil {
		return Workspace{}, err
	}
	defer unlockCopy()
	exists, err := pathExists(task.Dir)
	if err != nil {
		return Workspace{}, err
	}
	if !exists && start.existingOnly {
		return Workspace{}, start.openError(ctx, workspaceLayoutError{fmt.Errorf("task workspace %s does not exist and has no recorded revision", task.Dir)})
	}
	checkedOut := false
	if exists {
		if _, _, _, err := taskGitWorktreeTarget(task); err != nil {
			return Workspace{}, start.openError(ctx, err)
		}
		checkedOut, err = CheckedOut(ctx, run, task)
		if err != nil {
			return Workspace{}, start.openError(ctx, err)
		}
		if err := updateRetainedWorkspace(ctx, run, task, StepsOf(nil), log, nil); err != nil {
			if ctx.Err() != nil || taskCheckoutLayoutMismatch(err) {
				return Workspace{}, start.openError(ctx, err)
			}
			log(fmt.Sprintf("Reopening %s with its existing work; could not refresh its Jujutsu metadata: %v", task.Dir, err))
		}
		if start.restore && checkedOut {
			return task, removeCheckoutMarker(task.Dir)
		}
	}

	store := &storeLock{locker: start.locker}
	if start.locker == nil {
		lock := CloneLock(task.Clone)
		if !lock.TryLock() {
			log(fmt.Sprintf("The shared clone %s is locked by another holder adding or removing a working copy; the working copy of %s waits for its lock", task.Clone, branch))
			if err := lock.LockContext(ctx); err != nil {
				return Workspace{}, err
			}
		}
		store.locker, store.held = lock, true
	}
	store.lock()
	defer store.unlock()
	if start.restore && !exists {
		rows, err := readBookmark(ctx, run, task, task.Bookmark)
		if err != nil {
			return Workspace{}, err
		}
		if !rows.origin.present {
			return Workspace{}, nil
		}
	}
	if exists {
		if err := restoreGitWorktree(ctx, run, task, log); err != nil {
			return Workspace{}, start.openError(ctx, err)
		}
		if start.revision != "" && !start.origin.IsZero() {
			if err := prepareTaskRevision(ctx, run, task, start.revision, start.origin); err != nil {
				if ctx.Err() != nil {
					return Workspace{}, err
				}
				log(fmt.Sprintf("Reopening %s with its existing work; the requested revision %s could not be read: %v", task.Dir, start.revision, err))
			}
		}
		if !checkedOut {
			if present, err := creationRecorded(task.Dir); err != nil {
				return Workspace{}, err
			} else if !present {
				if err := RecordCreated(task.Dir, time.Now()); err != nil {
					return Workspace{}, err
				}
			}
		}
	} else if start.revision != "" {
		if err := registerTaskAt(ctx, run, task, start.revision, start.origin); err != nil {
			return Workspace{}, err
		}
	} else {
		if !start.restore {
			if _, err := runCheckedOnClone(ctx, run, task.Clone, "git", "fetch", "--branch", exactName(task.Bookmark)); err != nil {
				return Workspace{}, err
			}
		}
		if err := createWorkspace(ctx, run, task, log); err != nil {
			return Workspace{}, err
		}
	}
	if err := lockGitWorktree(task.Clone, task.Dir); err != nil {
		return Workspace{}, err
	}
	store.unlock()
	if checkedOut {
		err = removeCheckoutMarker(task.Dir)
	} else {
		err = finishCheckout(checkout, run, task, CheckoutTimeout, nil)
	}
	if err != nil {
		return Workspace{}, err
	}
	return task, nil
}

func registerTaskAt(ctx context.Context, run Runner, task Workspace, revision string, origin ReviewOrigin) (err error) {
	if err := importTaskCommits(ctx, run, task.Clone); err != nil {
		return err
	}
	found, err := runCheckedOnClone(ctx, run, task.Clone, "log", "-r", "present("+byCommitID(revision)+")", "--no-graph", "-T", "commit_id")
	if err != nil {
		return err
	}
	if strings.TrimSpace(found.Stdout) != revision {
		if err := prepareTaskRevision(ctx, run, task, revision, origin); err != nil {
			return err
		}
		gitDir := filepath.Join(task.Clone, ".git")
		ref := "refs/remotes/legion-workspace/" + rand.Text()
		if _, err := CacheGit(ctx, run, gitDir, "update-ref", ref, revision, strings.Repeat("0", len(revision))); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), CommandTimeout)
			defer cancel()
			_, removeErr := CacheGit(cleanup, run, gitDir, "update-ref", "-d", ref, revision)
			if removeErr == nil {
				removeErr = importTaskCommits(cleanup, run, task.Clone)
			}
			err = errors.Join(err, removeErr)
		}()
		if err := importTaskCommits(ctx, run, task.Clone); err != nil {
			return err
		}
	}
	return registerWorkspace(ctx, run, task, revision, nil)
}

func importTaskCommits(ctx context.Context, run Runner, clone string) error {
	_, err := runCheckedOnClone(ctx, run, clone, "git", "import", "--config=git.auto-local-bookmark=false")
	return err
}
