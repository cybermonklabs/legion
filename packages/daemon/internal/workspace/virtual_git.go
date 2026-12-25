package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsgit"
)

const VirtualGitBinary = "/opt/legion/virtual-git/bin/git"
const VirtualGitMonitor = "vws-git-monitor"

func provisionVirtualGit(ctx context.Context, run Runner, ws Workspace, vws *vwsclient.Client, base string, mounted bool, log func(string)) error {
	pointer := filepath.Join(ws.Dir, ".git")
	body, err := readGitdir(pointer)
	fresh := errors.Is(err, os.ErrNotExist)
	if fresh {
		entry, err := chooseVirtualGitDir(ws)
		if err != nil {
			return err
		}
		body = "gitdir: " + entry + "\n"
		if err := createFile(pointer, body); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	entry, err := ownVirtualGitDir(ws, body)
	if err != nil {
		return err
	}
	restoreLog := log
	if fresh {
		restoreLog = func(string) {}
	}
	if err := restoreGitWorktree(ctx, run, ws, restoreLog); err != nil {
		return err
	}
	entry, err = virtualGitBacklink(ws, entry)
	if err != nil {
		return err
	}
	if err := lockGitWorktree(ws.Clone, ws.Dir); err != nil {
		return err
	}
	held, markerErr := vwsgit.LoadBase(entry)
	switch {
	case markerErr == nil && !mounted && held == base:
		return nil
	case errors.Is(markerErr, os.ErrNotExist):
		lock, err := leftAtTop(entry, "index.lock")
		if err != nil {
			return err
		}
		if lock != "" {
			if err := removeStaleLock(lock, time.Now(), log, "workspace-init is retrying before this virtual worktree has been published"); err != nil {
				return err
			}
		}
	case markerErr != nil:
		return markerErr
	}
	if err := replaceCloneConfig(ctx, run, ws.Clone, [][2]string{{"extensions.worktreeConfig", "true"}}); err != nil {
		return err
	}
	git := func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		argv := append([]string{"git", "--git-dir=" + entry}, args...)
		result, err := run.Run(ctx, Command{Argv: argv, Dir: entry, Stdin: stdin, Timeout: run.Timeout()})
		result, err = checkedResult(argv, result, err)
		return []byte(result.Stdout), err
	}
	legion, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate the virtual Git file monitor: %w", err)
	}
	for _, setting := range [][2]string{
		{"core.fsmonitor", shellprefix.Literal(legion) + " " + VirtualGitMonitor},
		{"core.fsmonitorHookVersion", "2"}, {"core.untrackedCache", "true"},
		{"core.checkStat", "default"}, {"core.trustctime", "true"},
		{"index.version", "2"},
	} {
		if _, err := git(ctx, "", "config", "--worktree", "--replace-all", setting[0], setting[1]); err != nil {
			return err
		}
	}
	working, err := virtualGitWorkspace(ws.Dir, entry, base, vws, git)
	if err != nil {
		return err
	}
	return vwsgit.Seed(ctx, working)
}

func chooseVirtualGitDir(ws Workspace) (string, error) {
	own, _, err := gitWorktreeEntries(ws.Clone, ws.Dir)
	if err != nil {
		return "", err
	}
	switch len(own) {
	case 1:
		return own[0], nil
	case 0:
	default:
		return "", fmt.Errorf("multiple Git worktree entries point to %s", ws.Dir)
	}
	base := filepath.Join(ws.Clone, ".git", "worktrees", "vws-"+filepath.Base(ws.Dir))
	for suffix := 0; ; suffix++ {
		entry := base
		if suffix > 0 {
			entry += "." + strconv.Itoa(suffix)
		}
		_, err := os.Lstat(entry)
		if errors.Is(err, os.ErrNotExist) {
			return entry, nil
		}
		if err != nil {
			return "", err
		}
	}
}

func ownVirtualGitDir(ws Workspace, pointer string) (string, error) {
	entry, _, err := gitPointerTarget(ws.Dir, []byte(pointer))
	if err != nil {
		return "", err
	}
	clone, err := filepath.EvalSymlinks(filepath.Join(ws.Clone, ".git"))
	if err != nil {
		return "", err
	}
	if filepath.Dir(entry) != filepath.Join(clone, "worktrees") {
		return "", fmt.Errorf("virtual Git worktree %s is outside the issue clone %s", entry, clone)
	}
	return entry, nil
}

func virtualGitBacklink(ws Workspace, entry string) (string, error) {
	own, unread, err := gitWorktreeEntries(ws.Clone, ws.Dir)
	if err != nil {
		return "", err
	}
	if len(own) != 1 || own[0] != entry {
		if unread != nil {
			return "", fmt.Errorf("virtual Git worktree %s does not point back to %s: %w", entry, ws.Dir, unread)
		}
		return "", fmt.Errorf("virtual Git worktree %s does not point back to %s", entry, ws.Dir)
	}
	return entry, nil
}

// OpenVirtualGit recognizes a linked Git worktree on the virtual overlay. A checkout reached
// through the fallback symlink belongs to ordinary Git even when its launch had --virtual.
func OpenVirtualGit(dir, gitDir string, git vwsgit.Run) (vwsgit.Workspace, bool, error) {
	if !underDirectory(VirtualRoot, dir) {
		return vwsgit.Workspace{}, false, nil
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	parent, err := os.Stat(filepath.Dir(dir))
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	if !info.IsDir() || deviceOf(info) == deviceOf(parent) {
		return vwsgit.Workspace{}, false, nil
	}
	base, err := vwsgit.LoadBase(gitDir)
	if errors.Is(err, os.ErrNotExist) {
		return vwsgit.Workspace{}, false, nil
	}
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	ws, err := layoutWorkspace(dir)
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	pointer, err := readGitdir(filepath.Join(dir, ".git"))
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	entry, err := ownVirtualGitDir(ws, pointer)
	if err != nil {
		return vwsgit.Workspace{}, false, err
	}
	if entry != gitDir {
		return vwsgit.Workspace{}, false, fmt.Errorf("Git chose worktree %s for virtual workspace %s, whose .git names %s", gitDir, dir, entry)
	}
	if _, err := virtualGitBacklink(ws, entry); err != nil {
		return vwsgit.Workspace{}, false, err
	}
	working, err := virtualGitWorkspace(dir, gitDir, base, vwsclient.New(vwsclient.RunDir), git)
	return working, true, err
}

func virtualGitWorkspace(dir, gitDir, base string, vws *vwsclient.Client, git vwsgit.Run) (vwsgit.Workspace, error) {
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return vwsgit.Workspace{}, fmt.Errorf("read virtual Git guest identity: %w", err)
	}
	return vwsgit.Workspace{
		Dir: dir, GitDir: gitDir, Base: base, BootID: strings.TrimSpace(string(boot)), Git: git,
		Record: func(ctx context.Context) ([]vwsgit.Change, error) {
			result, err := vws.Changes(ctx, dir, os.Getenv("LEGION_SESSION_ID"))
			if err != nil {
				return nil, err
			}
			changes := make([]vwsgit.Change, 0, len(result.GetEntries()))
			for _, entry := range result.GetEntries() {
				changes = append(changes, vwsgit.Change{Path: string(entry.GetPath()), Kind: int32(entry.GetKind()), Redirect: string(entry.GetRedirectOrigin())})
			}
			return changes, nil
		},
	}, nil
}
