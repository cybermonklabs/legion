package launcher

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const GitWorktreeCleanSubcommand = "git-worktree-status"

func gitWorktreeCleanInNamespace(ctx context.Context, guard *pidGuard, cfg Config, row workspace.GitWorktreeRecord) (bool, error) {
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	argv := append([]string{self, "launcher", GitWorktreeCleanSubcommand}, cfg.cover().flags()...)
	argv = append(argv, "--"+MicroVMFlag, "--workspace", row.Mount, "--base", row.Commit)
	out, err := runWorkspaceReadProcess(ctx, guard, cfg.MicroVM, argv, nil, worktreeOperationTimeout)
	return len(out) == 0, err
}

func GitWorktreeStatus(ctx context.Context, cover RoleCover, microVM bool, dir, base string, out io.Writer) error {
	if err := cover.validate(GitWorktreeCleanSubcommand); err != nil {
		return err
	}
	if !filepath.IsAbs(dir) || cover.AdminDir == "" || !hexOf(base, 40) {
		return fmt.Errorf("%s needs an absolute worktree, base commit and the vwsd admin cover", GitWorktreeCleanSubcommand)
	}
	if err := requireLaunched(GitWorktreeCleanSubcommand, microVM); err != nil {
		return err
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return err
	}
	defer release()
	started := time.Now()
	env := launcherReadEnv(home)
	git := func(args ...string) (string, error) {
		return workspace.RunCommand(ctx, nestedReadStarter, worktreeOperationTimeout, started, env, dir, nil,
			slices.Concat([]string{"/usr/bin/git", "--literal-pathspecs", "-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false", "-c", "core.ignoreStat=false", "-c", "core.filemode=true"}, args))
	}
	entry, err := git("rev-parse", "--absolute-git-dir")
	if err != nil {
		return err
	}
	if _, virtual, err := workspace.OpenVirtualGit(dir, strings.TrimSpace(entry), nil); err != nil || !virtual {
		return fmt.Errorf("cannot verify the linked Git worktree at %s: %v", dir, err)
	}
	staged, err := git("diff", "--cached", "--name-only", "-z", "--ignore-submodules=none", "HEAD")
	if err != nil {
		return err
	}
	if len(staged) != 0 {
		_, err := io.WriteString(out, "staged changes\n")
		return err
	}
	unpushed, err := git("rev-list", "-1", "HEAD", "--not", "--remotes", "--")
	if err != nil {
		return err
	}
	if unpushed != "" {
		return fmt.Errorf("the worktree contains unpushed commit %s", strings.TrimSpace(unpushed))
	}
	changes, err := vwsclient.New(vwsclient.RunDir).Changes(ctx, dir, "")
	if err != nil {
		return err
	}
	paths := make([]string, 0, len(changes.GetEntries()))
	for _, entry := range changes.GetEntries() {
		path := string(entry.GetPath())
		top, _, _ := strings.Cut(path, "/")
		if top == ".git" || top == ".jj" || entry.GetKind() == vwsv1.ChangeEntry_DIR {
			continue
		}
		if !filepath.IsLocal(path) || filepath.Clean(path) != path {
			return fmt.Errorf("invalid path %q in the worktree record", path)
		}
		paths = append(paths, path)
		if entry.GetKind() == vwsv1.ChangeEntry_REDIRECT_DIR && len(entry.GetRedirectOrigin()) > 0 {
			origin := string(entry.GetRedirectOrigin())
			if !filepath.IsLocal(origin) || filepath.Clean(origin) != origin {
				return fmt.Errorf("invalid redirect origin %q in the worktree record", origin)
			}
			paths = append(paths, origin)
		}
	}
	treeDelta, err := git("diff-tree", "--no-commit-id", "-r", "--name-only", "--no-renames", "-z", base, "HEAD", "--")
	if err != nil {
		return err
	}
	for path := range strings.SplitSeq(treeDelta, "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	if len(paths) == 0 {
		return nil
	}
	// Build from HEAD so skip-worktree and assume-unchanged cannot hide an overlay edit.
	env = append(env, "GIT_INDEX_FILE="+filepath.Join(home, "virtual-worktree-check.index"))
	if _, err := git("read-tree", "HEAD"); err != nil {
		return err
	}
	for batch := range slices.Chunk(paths, 128) {
		status, err := git(slices.Concat([]string{"status", "--porcelain", "-z", "--ignore-submodules=none", "--ignored=matching", "--"}, batch)...)
		if err != nil {
			return err
		}
		if status != "" {
			_, err := io.WriteString(out, status)
			return err
		}
	}
	return nil
}
