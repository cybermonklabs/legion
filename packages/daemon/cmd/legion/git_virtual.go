package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/vwsgit"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workerSystemGit = "/usr/bin/git"

type virtualGitOpen func(dir, gitDir string, git vwsgit.Run) (vwsgit.Workspace, bool, error)

func virtualGitCommand(ctx context.Context, real string, args, env []string, sub int) (string, []string, error) {
	if real != workerSystemGit || sub < 0 {
		return real, args, nil
	}
	if _, err := os.Stat(workspace.VirtualRoot); err != nil {
		return real, args, nil
	}
	bounded, cancel := context.WithTimeout(ctx, workspace.CommandTimeout)
	defer cancel()
	return routeVirtualGit(bounded, real, args, env, sub, workspace.OpenVirtualGit)
}

func routeVirtualGit(ctx context.Context, real string, args, env []string, sub int, open virtualGitOpen) (string, []string, error) {
	working, virtual, err := detectVirtualGit(ctx, real, args[:sub], env, open)
	if err != nil || !virtual {
		return real, args, err
	}
	if usesVirtualGitIndex(args[sub:]) {
		switch {
		case alternateIndex(env):
			args = withoutVirtualGitCaches(args, sub)
		case noOptionalGitLocks(args[:sub], env):
			err = vwsgit.CheckIndex(working.GitDir)
			if err == nil || nativeGitIndex(err) {
				return real, withoutVirtualGitCaches(args, sub), nil
			}
		default:
			if args[sub] == "status" {
				working.Untracked = statusUntrackedMode(args[sub+1:])
			}
			err = vwsgit.Prepare(ctx, working)
			if nativeGitIndex(err) {
				return real, withoutVirtualGitCaches(args, sub), nil
			}
		}
		if err != nil {
			return real, args, err
		}
	}
	if bin, err := os.Stat(workspace.VirtualGitBinary); err == nil && bin.Mode().IsRegular() && bin.Mode().Perm()&0o111 != 0 {
		real = workspace.VirtualGitBinary
	}
	return real, args, nil
}

func statusUntrackedMode(args []string) vwsgit.UntrackedMode {
	var mode vwsgit.UntrackedMode
	for _, arg := range args {
		if arg == "--" {
			break
		}
		name, value, _ := strings.Cut(arg, "=")
		switch {
		case name == "--no-untracked-files":
			mode = ""
		case name == "--untracked-files":
			mode = explicitUntrackedMode(value)
		case strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--"):
			short := arg[1:]
			if i := strings.IndexByte(short, 'u'); i >= 0 && strings.Trim(short[:i], "sbvz") == "" {
				mode = explicitUntrackedMode(short[i+1:])
			}
		}
	}
	return mode
}

func explicitUntrackedMode(value string) vwsgit.UntrackedMode {
	switch mode := vwsgit.UntrackedMode(value); mode {
	case "":
		return vwsgit.UntrackedAll
	case vwsgit.UntrackedAll, vwsgit.UntrackedNormal, vwsgit.UntrackedNone:
		return mode
	default:
		return "" // Git diagnoses an invalid value.
	}
}

func virtualGitConfigArgs(globals []string) []string {
	var config []string
	for i := 0; i < len(globals); i++ {
		switch opt := globals[i]; opt {
		case "-c", "--config-env":
			if i+1 < len(globals) {
				config = append(config, opt, globals[i+1])
				i++
			}
		case "-C", "--git-dir", "--work-tree", "--namespace", "--attr-source", "--shallow-file":
			i++
		default:
			if strings.HasPrefix(opt, "--config-env=") {
				config = append(config, opt)
			}
		}
	}
	return config
}

func nativeGitIndex(err error) bool {
	return errors.Is(err, vwsgit.ErrMissingIndex) || errors.Is(err, vwsgit.ErrUnsupportedIndex)
}

func withoutVirtualGitCaches(args []string, sub int) []string {
	return slices.Concat(args[:sub], []string{
		"-c", "core.fsmonitor=false", "-c", "core.untrackedCache=false",
		"-c", "core.checkStat=default", "-c", "core.trustctime=true",
	}, args[sub:])
}

func noOptionalGitLocks(globals, env []string) bool {
	for i := 0; i < len(globals); i++ {
		switch globals[i] {
		case "--no-optional-locks":
			return true
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file":
			i++
		}
	}
	for _, entry := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(entry, "GIT_OPTIONAL_LOCKS="); ok {
			switch strings.ToLower(value) {
			case "", "0", "false", "no", "off":
				return true
			}
			break
		}
	}
	return false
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

func detectVirtualGit(ctx context.Context, git string, globals, env []string, open virtualGitOpen) (vwsgit.Workspace, bool, error) {
	probe := exec.CommandContext(ctx, git, slices.Concat(globals, []string{"rev-parse", "--path-format=absolute", "--show-toplevel", "--absolute-git-dir", "--git-common-dir"})...)
	probe.Env = env
	out, err := probe.Output()
	if err != nil {
		return vwsgit.Workspace{}, false, nil
	}
	dirs := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
	if len(dirs) != 3 {
		return vwsgit.Workspace{}, false, nil
	}
	working, virtual, err := open(dirs[0], dirs[1], nil)
	if err != nil || !virtual {
		return working, virtual, err
	}
	clone := filepath.Dir(filepath.Dir(working.GitDir))
	if commonDir := dirs[2]; commonDir != clone {
		resolved, err := filepath.EvalSymlinks(commonDir)
		if err != nil {
			return vwsgit.Workspace{}, false, fmt.Errorf("resolve Git common directory %q: %w", commonDir, err)
		}
		if resolved != clone {
			return vwsgit.Workspace{}, false, fmt.Errorf("Git chose common directory %q for virtual workspace %q, whose clone uses %q", resolved, working.Dir, clone)
		}
	}
	configArgs := virtualGitConfigArgs(globals)
	working.Git = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, git, slices.Concat([]string{"--git-dir=" + working.GitDir}, configArgs, args)...)
		command.Dir = working.GitDir
		command.Stdin = strings.NewReader(stdin)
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
	working, virtual, err := detectVirtualGit(bounded, workerSystemGit, nil, os.Environ(), workspace.OpenVirtualGit)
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
