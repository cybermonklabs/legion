package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/vwsgit"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workerSystemGit = "/usr/bin/git"

func virtualGitCommand(ctx context.Context, real string, args, env []string, sub int) (string, []string, error) {
	if real != workerSystemGit || sub < 0 {
		return real, args, nil
	}
	if _, err := os.Stat(workspace.VirtualRoot); err != nil {
		return real, args, nil
	}
	bounded, cancel := context.WithTimeout(ctx, workspace.CommandTimeout)
	defer cancel()
	working, virtual, err := detectVirtualGit(bounded, real, args[:sub], env)
	if err != nil || !virtual {
		return real, args, err
	}
	if bin, err := os.Stat(workspace.VirtualGitBinary); err == nil && bin.Mode().IsRegular() && bin.Mode().Perm()&0o111 != 0 {
		real = workspace.VirtualGitBinary
	}
	if !usesVirtualGitIndex(args[sub:]) {
		return real, args, nil
	}
	if alternateIndex(env) {
		// Git hooks and scripts can use a private staging index while another Git process owns
		// the worktree index lock. The virtual caches belong to the worktree index alone.
		args = slices.Concat([]string{"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false"}, args)
		return real, args, nil
	}
	return real, args, vwsgit.Prepare(bounded, working)
}

func usesVirtualGitIndex(args []string) bool {
	switch args[0] {
	case "branch", "cat-file", "check-attr", "config", "describe", "fetch", "for-each-ref", "hash-object", "log", "ls-remote", "ls-tree", "merge-base", "merge-tree", "pack-refs", "push", "remote", "rev-list", "rev-parse", "send-pack", "show", "show-ref", "symbolic-ref", "tag", "update-ref", "var":
		return false
	case "diff":
		return !slices.Contains(args[1:], "--cached") && !slices.Contains(args[1:], "--staged")
	case "worktree":
		return false
	default:
		return true
	}
}

func alternateIndex(env []string) bool {
	for _, entry := range env {
		if name, ok := strings.CutPrefix(entry, "GIT_INDEX_FILE="); ok && name != "" {
			return true
		}
	}
	return false
}

func detectVirtualGit(ctx context.Context, git string, globals, env []string) (vwsgit.Workspace, bool, error) {
	probe := exec.CommandContext(ctx, git, slices.Concat(globals, []string{"rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir"})...)
	probe.Env = env
	out, err := probe.Output()
	if err != nil {
		return vwsgit.Workspace{}, false, nil
	}
	dir, gitDir, ok := strings.Cut(strings.TrimSuffix(string(out), "\n"), "\n")
	if !ok {
		return vwsgit.Workspace{}, false, nil
	}
	working, virtual, err := workspace.OpenVirtualGit(dir, gitDir, nil)
	if err != nil || !virtual {
		return working, virtual, err
	}
	working.Git = func(ctx context.Context, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, git, args...)
		command.Dir = working.Dir
		command.Env = slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			switch name {
			case "GIT_DIR", "GIT_WORK_TREE", "GIT_COMMON_DIR", "GIT_INDEX_FILE", "GIT_PREFIX":
				return true
			default:
				return false
			}
		})
		out, err := command.Output()
		if fail, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("git %s: %w\n%s", args[0], err, fail.Stderr)
		}
		return out, err
	}
	return working, true, nil
}

func runVirtualGitMonitor(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "2" {
		fmt.Fprintln(stderr, "Git's virtual file monitor expects the protocol version 2 and a token")
		return 1
	}
	bounded, cancel := context.WithTimeout(ctx, workspace.CommandTimeout)
	defer cancel()
	working, virtual, err := detectVirtualGit(bounded, workerSystemGit, nil, os.Environ())
	if err == nil && !virtual {
		err = fmt.Errorf("Git's virtual file monitor is outside a provisioned virtual workspace")
	}
	if err == nil {
		err = vwsgit.Query(bounded, working, args[1], stdout)
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
