package workspace

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

// ProvisionVirtual makes the issue's workspace a virtual one in a virtual-mode Kubernetes issue
// pod: vwsd mounts a commit of the default branch, F, at <request.WorkspaceRoot>/<owner>/<name>/<issue>
// (LocationIn, VirtualRoot by default), and jj's vws working copy writes into that mount only what
// the issue's commit changes from F, so a new issue writes no file and no checkout walks the tree.
// The clone beside it is blob-less, filled from GitHub with git (`git fetch` cannot be expressed
// through jj's command line, which takes no filter): it holds every commit of the default branches
// and the issue's family of branches, but the trees of only the commits the workspace reads. It
// takes its refs as an issue pod's checkout does: the default branches GitHub's HEAD and the
// recorded default name (advertise), and the issue's branch and its tasks', each ref of the family
// GitHub deleted taken away. It begins each step on request.Steps where it starts:
//
//   - vws-status: the sidecar's state (vwsclient.Client.Status);
//   - shallow-history: the default branches' heads and the issue branch's own commits
//     (shallowHistory);
//   - fork-point: F (forkPoint), fetched at depth one;
//   - issue-refs: the issue's family of branches, with no tree and pruned (fetchIssueRefs), and
//     the default branches' local heads and origin/HEAD, before jj imports a ref;
//   - jj-init: the clone's Jujutsu repository (initIssueJJ), or, for a clone a kept volume or an
//     interrupted attempt left, jj-import and jj-track;
//   - vws-mount: F's tree at the workspace (vwsclient.Client.Mount), with request.Listing;
//   - workspace-registration: `jj workspace add --working-copy vws` (addWorkspace), with no
//     sparse patterns, no git worktree entry and no worktree lock;
//   - commit-history: the commits behind the depth-one fetches, with no tree (completeHistory);
//   - configuration: Provision's, but for the worktree lock and a file monitor, which a virtual
//     workspace runs none of.
//
// An issue volume that holds the issue's checkout, a sidecar that is not READY, a branch with no
// one fork point, and a mount vwsd refuses each give the pod a checkout instead: it logs `virtual
// workspace unavailable (<reason>); checking out`, runs Provision at the issue volume's workspace
// (Location), makes the virtual workspace's path a symlink to that checkout, and logs
// `virtual-miss reason=<reason>`, so the pod counts as a miss. A directory an earlier attempt of
// the same pod left at the virtual path is taken away first where it is the issue's own and no
// mount (clearVirtualPath). A clone this provision made is taken away first, so the checkout's own
// fill makes the clone a checkout needs. request.Source must be the issue pod's on the git cache
// (ForIssuePodFromGitCache): vwsd reads the repository's objects from it, the provision answers
// independence queries from its default branch's commits (virtualFetch.heads), and a checkout made
// instead is filled from it.
func ProvisionVirtual(ctx context.Context, run Runner, request Request, vws *vwsclient.Client) (Workspace, error) {
	workspace, err := LocationIn(cmp.Or(request.WorkspaceRoot, VirtualRoot), request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, err
	}
	if target, err := os.Readlink(workspace.Dir); err == nil {
		checkout, err := Location(request.StateDir, request.Repo, request.Issue)
		if err != nil {
			return Workspace{}, err
		}
		if target != checkout.Dir {
			return Workspace{}, fmt.Errorf("virtual workspace %s links to %s, not its checkout %s", workspace.Dir, target, checkout.Dir)
		}
		return Provision(ctx, run, request)
	} else if !errors.Is(err, fs.ErrNotExist) {
		info, statErr := os.Lstat(workspace.Dir)
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return Workspace{}, statErr
		}
		if statErr == nil && info.Mode()&os.ModeSymlink != 0 {
			return Workspace{}, err
		}
	}
	if checkout, err := Location(request.StateDir, request.Repo, request.Issue); err != nil {
		return Workspace{}, err
	} else if held, err := pathExists(filepath.Join(checkout.Dir, ".jj")); err != nil {
		return Workspace{}, err
	} else if held {
		return checkOutInstead(ctx, run, request, workspace.Dir, workspace.Clone, "the issue volume holds the issue's checkout "+checkout.Dir)
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return Workspace{}, err
	}
	switch {
	case vws == nil:
		return Workspace{}, errors.New("a virtual workspace needs vwsd's client")
	case request.CredentialHelper == "":
		return Workspace{}, errors.New("workspace credential helper is required")
	case request.Log == nil:
		return Workspace{}, errors.New("workspace request names no log")
	case request.DefaultBranch == "":
		return Workspace{}, errors.New("workspace default branch is required")
	case request.Source == nil:
		return Workspace{}, errors.New("workspace request names no repository source")
	}
	source, ok := request.Source.(issuePodSource)
	if !ok || source.gitCache.URL == "" {
		return Workspace{}, errors.New("a virtual workspace needs the issue pod's source with its git cache")
	}
	if err := source.check(request.Repo); err != nil {
		return Workspace{}, err
	}
	workspace.DefaultBranch = request.DefaultBranch
	steps := StepsOf(request.Steps)

	steps.Begin("vws-status")
	status, err := vws.Status(ctx)
	switch {
	case err != nil:
		return checkOutInstead(ctx, run, request, workspace.Dir, workspace.Clone, err.Error())
	case status.GetState() != vwsv1.StatusResult_READY:
		return checkOutInstead(ctx, run, request, workspace.Dir, workspace.Clone, cmp.Or(status.GetReason(), "vwsd is "+status.GetState().String()))
	}
	miss, err := provisionVirtual(ctx, run, request, vws, workspace, steps)
	if err != nil {
		return Workspace{}, err
	}
	if miss != "" {
		return checkOutInstead(ctx, run, request, workspace.Dir, workspace.Clone, miss)
	}
	return workspace, nil
}

func provisionVirtual(ctx context.Context, run Runner, request Request, vws *vwsclient.Client, workspace Workspace, steps Steps) (string, error) {
	opened, err := request.Source.open(request.Repo, workspace.Bookmark, request.DefaultBranch)
	if err != nil {
		return "", err
	}
	defer func() { _ = opened.remove() }()
	opened.stepClock, opened.origin, opened.env = steps, request.Origin, request.Origin.trust(opened.env)
	issue := opened.issue
	fetch := &virtualFetch{
		request:       FetchRequest{Repo: request.Repo, Origin: request.Origin, Log: issue.log, Clock: issue.clock, Bound: issue.bound},
		held:          newFetchCredential(opened, issue.token),
		url:           request.Origin.URL(request.Repo),
		defaultBranch: request.DefaultBranch,
		bookmark:      workspace.Bookmark,
		gitCache:      issue.gitCache,
		token:         issue.token,
		history:       filepath.Join(opened.dir, "default-history.git"),
	}
	fetch.deadline = issue.clock.Now().Add(fetch.request.bound())

	steps.Begin("shallow-history")
	dir, fresh, err := virtualClone(ctx, run, workspace.Clone, issue.log)
	if err != nil {
		return "", err
	}
	if fresh {
		defer func() { _ = rolefile.RemoveTree(dir) }()
	}
	deepen := fresh
	if !fresh {
		if deepen, err = pathExists(filepath.Join(dir, ".git", "shallow")); err != nil {
			return "", err
		}
	}
	branches, err := fetch.advertise(ctx, run, filepath.Join(dir, ".git"))
	if err != nil {
		return "", err
	}
	if err := configureIssueOrigin(ctx, run, dir, fetch.url, issuePodRefspecs(fetch.defaults[0], workspace.Bookmark)); err != nil {
		return "", err
	}
	if err := replaceCloneConfig(ctx, run, dir, [][2]string{{"remote.origin.promisor", "true"}, {"remote.origin.partialclonefilter", "blob:none"}}); err != nil {
		return "", err
	}
	scratch := filepath.Join(opened.dir, "fork-point.git")
	history, err := shallowHistory(ctx, run, fetch, dir, scratch, deepen, branches)
	if err != nil {
		return "", err
	}

	steps.Begin("fork-point")
	fork, miss, err := forkPoint(ctx, run, fetch, history, scratch)
	if err != nil || miss != "" {
		return miss, err
	}
	if err := fetchCommit(ctx, run, fetch, dir, fork, deepen); err != nil {
		return "", err
	}

	steps.Begin("issue-refs")
	if err := fetchIssueRefs(ctx, run, fetch, dir); err != nil {
		return "", err
	}
	gitDir := filepath.Join(dir, ".git")
	if err := setIssueHeads(ctx, run, gitDir, fetch.defaults); err != nil {
		return "", err
	}
	if _, err := CacheGit(ctx, run, gitDir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/"+fetch.defaults[0]); err != nil {
		return "", err
	}

	if fresh {
		bound := programbound.Of(&CloneBound)
		jj := cloneSteps{clock: issue.clock, deadline: issue.clock.Now().Add(bound), bound: bound, dir: filepath.Dir(dir), credential: opened}
		if err := initIssueJJ(ctx, run, jj, steps, dir, fetch.defaults); err != nil {
			return "", err
		}
		if err := os.Rename(dir, workspace.Clone); err != nil {
			return "", fmt.Errorf("rename the virtual workspace's clone into place: %w", err)
		}
	} else {
		steps.Begin("jj-import")
		if _, err := runCheckedOnClone(ctx, run, workspace.Clone, "git", "import"); err != nil {
			return "", err
		}
		steps.Begin("jj-track")
		for _, branch := range fetch.defaults {
			if _, err := runCheckedOnClone(ctx, run, workspace.Clone, "bookmark", "track", originRow(branch)); err != nil {
				return "", err
			}
		}
	}
	issue.fetched = true
	if err := ensureFetchConfiguration(ctx, run, workspace.Clone, opened); err != nil {
		return "", err
	}

	steps.Begin("vws-mount")
	commit, err := hex.DecodeString(fork)
	if err != nil || len(commit) != 20 {
		return "", fmt.Errorf("the fork point %q is no 40-hex commit id", fork)
	}
	_, err = vws.Mount(ctx, &vwsv1.MountRequest{
		WorkspacePath: workspace.Dir, Repo: request.Repo.String(), CommitId: commit, Listing: cmp.Or(request.Listing, vwsv1.Listing_WHOLE),
		Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), Workspace: filepath.Base(workspace.Dir),
	})
	if err != nil {
		var reply *vwsclient.Error
		if errors.As(err, &reply) && reply.Code == vwsv1.Error_BUSY {
			status, statusErr := vws.Status(ctx)
			if statusErr != nil {
				return "", statusErr
			}
			for _, mounted := range status.GetMounts() {
				if mounted.GetWorkspacePath() == workspace.Dir && len(mounted.GetCommitId()) == 20 {
					fork = hex.EncodeToString(mounted.GetCommitId())
					err = nil
					break
				}
			}
		}
		if err != nil {
			if fresh {
				if removed := rolefile.RemoveTree(workspace.Clone); removed != nil {
					return "", fmt.Errorf("%w; remove the virtual workspace's clone before the checkout: %v", err, removed)
				}
			}
			return err.Error(), nil
		}
	}

	steps.Begin("workspace-registration")
	present := true
	if _, err := os.Lstat(filepath.Join(workspace.Dir, ".jj")); errors.Is(err, fs.ErrNotExist) {
		present = false
	} else if err != nil {
		return "", err
	}
	registered, err := workspaceRegistered(ctx, run, workspace.Clone, filepath.Base(workspace.Dir))
	if err != nil {
		return "", err
	}
	if present && registered {
		if _, err := guardWorkspace(workspace.Dir, workspace.Clone, true); err != nil {
			return "", err
		}
		_, recorded, err := Created(workspace.Dir)
		if err != nil {
			return "", err
		}
		if !recorded {
			if err := RecordCreated(workspace.Dir, time.Now()); err != nil {
				return "", err
			}
		}
	} else {
		if present {
			if err := rolefile.RemoveTree(filepath.Join(workspace.Dir, ".jj")); err != nil {
				return "", fmt.Errorf("remove the interrupted workspace registration in %s: %w", workspace.Dir, err)
			}
		}
		if err := addWorkspace(ctx, run, workspace, request.Log, &virtualCopy{base: fork, record: vws.RecordSocket(), env: opened.env}); err != nil {
			return "", err
		}
	}

	steps.Begin("commit-history")
	if err := completeHistory(ctx, run, fetch, workspace.Clone); err != nil {
		return "", err
	}

	steps.Begin("configuration")
	for _, configure := range []func(context.Context, Runner, string) error{
		func(ctx context.Context, run Runner, clone string) error {
			return configureRepositoryCredential(ctx, run, clone, request.CredentialHelper)
		},
		configureCloneReads, configureIssueCloneMaintenance, configurePackWindows, configureCloneDefaultRepository, removeRepositoryIdentity,
	} {
		if err := configure(ctx, run, workspace.Clone); err != nil {
			return "", err
		}
	}
	return "", excludeCodegraphDirectory(workspace.Clone)
}

func virtualClone(ctx context.Context, run Runner, clone string, log func(string)) (dir string, fresh bool, err error) {
	if complete, err := pathExists(filepath.Join(clone, ".jj")); err != nil || complete {
		return clone, false, err
	}
	if err := rolefile.RemoveTree(clone); err != nil {
		return "", false, fmt.Errorf("remove incomplete clone %s: %w", clone, err)
	}
	if err := os.MkdirAll(filepath.Dir(clone), 0o700); err != nil {
		return "", false, fmt.Errorf("create clone parent: %w", err)
	}
	staging, err := stageBeside(clone, log)
	if err != nil {
		return "", false, err
	}
	if _, err := RunChecked(ctx, run, []string{"git", "init", "--quiet", staging}, nil, filepath.Dir(clone)); err != nil {
		_ = rolefile.RemoveTree(staging)
		return "", false, err
	}
	return staging, true, nil
}

func checkOutInstead(ctx context.Context, run Runner, request Request, virtual, clone, reason string) (Workspace, error) {
	reason = strings.Join(strings.Fields(reason), " ")
	checkout, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		return Workspace{}, err
	}
	if err := clearVirtualPath(virtual, clone, checkout.Dir); err != nil {
		return Workspace{}, err
	}
	request.Log("virtual workspace unavailable (" + reason + "); checking out")
	working, err := Provision(ctx, run, request)
	if err != nil {
		return Workspace{}, err
	}
	if err := os.MkdirAll(filepath.Dir(virtual), 0o755); err != nil {
		return Workspace{}, fmt.Errorf("create the virtual workspace's parent: %w", err)
	}
	if err := os.Symlink(working.Dir, virtual); err != nil {
		if target, read := os.Readlink(virtual); !errors.Is(err, fs.ErrExist) || read != nil || target != working.Dir {
			return Workspace{}, fmt.Errorf("link the virtual workspace %s to the checkout %s: %w", virtual, working.Dir, err)
		}
	}
	request.Log("virtual-miss reason=" + reason)
	return working, nil
}

func clearVirtualPath(virtual, clone, checkout string) error {
	info, err := os.Lstat(virtual)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("read the virtual workspace %s before checking out instead: %w", virtual, err)
	case info.Mode()&os.ModeSymlink != 0:
		if target, err := os.Readlink(virtual); err != nil || target != checkout {
			return fmt.Errorf("virtual workspace %s links to %s, not its checkout %s", virtual, target, checkout)
		}
		return nil
	case !info.IsDir():
		return fmt.Errorf("virtual workspace %s is a %s, not the directory an earlier virtual provision leaves", virtual, info.Mode().Type())
	}
	parent, err := os.Lstat(filepath.Dir(virtual))
	if err != nil {
		return err
	}
	if deviceOf(info) != deviceOf(parent) {
		return fmt.Errorf("virtual workspace %s is still a mount of vwsd's, which only vwsd takes away: checking out waits for vwsd", virtual)
	}
	entries, err := os.ReadDir(virtual)
	if err != nil {
		return err
	}
	if len(entries) > 0 {
		if _, err := guardWorkspace(virtual, clone, true); err != nil {
			return fmt.Errorf("virtual workspace %s is no workspace of the issue's clone %s, so it is not taken away: %w", virtual, clone, err)
		}
	}
	if err := rolefile.RemoveTree(virtual); err != nil {
		return fmt.Errorf("take away the earlier attempt's virtual workspace %s: %w", virtual, err)
	}
	return nil
}

func deviceOf(info fs.FileInfo) int64 {
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return int64(stat.Dev)
	}
	return -1
}
