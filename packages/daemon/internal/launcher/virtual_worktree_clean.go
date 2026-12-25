package launcher

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const GitWorktreeCleanSubcommand = "git-worktree-status"

func gitWorktreeCleanInNamespace(ctx context.Context, guard *pidGuard, cfg Config, dir string) (bool, error) {
	self, err := os.Executable()
	if err != nil {
		return false, err
	}
	argv := append([]string{self, "launcher", GitWorktreeCleanSubcommand}, cfg.cover().flags()...)
	argv = append(argv, "--"+MicroVMFlag, "--workspace", dir)
	out, err := runWorkspaceReadProcess(ctx, guard, cfg.MicroVM, argv, nil, worktreeOperationTimeout)
	return len(out) == 0, err
}

func GitWorktreeStatus(ctx context.Context, cover RoleCover, microVM bool, dir string, out io.Writer) error {
	if err := cover.validate(GitWorktreeCleanSubcommand); err != nil {
		return err
	}
	if !filepath.IsAbs(dir) || cover.AdminDir == "" {
		return fmt.Errorf("%s needs an absolute worktree and the vwsd admin cover", GitWorktreeCleanSubcommand)
	}
	if err := requireLaunched(GitWorktreeCleanSubcommand, microVM); err != nil {
		return err
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return err
	}
	defer release()
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := []string{self, "git", "--real", "/usr/bin/git", "--", "-C", dir,
		"-c", "core.fsmonitor=" + shellprefix.Literal(self) + " " + workspace.VirtualGitMonitor,
		"-c", "core.ignoreStat=false", "status", "--porcelain", "--ignore-submodules=none", "--untracked-files=normal"}
	result, err := workspace.RunCommand(ctx, nestedReadStarter, worktreeOperationTimeout, time.Now(), launcherReadEnv(home), dir, nil, args)
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, result)
	return err
}
