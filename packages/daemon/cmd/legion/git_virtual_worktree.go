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
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func runVirtualWorktree(ctx context.Context, args, env []string, sub int, stdout, stderr io.Writer) (int, bool) {
	if sub < 0 || len(args) <= sub+1 || args[sub] != "worktree" {
		return 0, false
	}
	operation := args[sub+1]
	operands := args[sub+2:]
	pathAt, checkout := worktreeAddPath(operands)
	if operation == "add" && (pathAt < 0 || !checkout) {
		return 0, false
	}
	if _, err := os.Stat(workspace.VirtualRoot); err != nil {
		return 0, false
	}
	bounded, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	working, virtual, err := detectVirtualGit(bounded, workerSystemGit, args[:sub], env, workspace.OpenVirtualGit)
	fail := func(err error) (int, bool) {
		fmt.Fprintf(stderr, "git worktree %s: %v\n", operation, err)
		return 1, true
	}
	if err != nil {
		return fail(err)
	}
	if !virtual {
		return 0, false
	}
	call := workspace.CallGitWorktrees
	var rows []workspace.GitWorktreeRecord
	if operation == "add" {
		_, err = call(bounded, workspace.GitWorktreeRequest{Operation: "room"})
	} else {
		rows, err = call(bounded, workspace.GitWorktreeRequest{Operation: "list"})
	}
	if errors.Is(err, workspace.ErrGitWorktreeBrokerUnavailable) || errors.Is(err, workspace.ErrGitWorktreeCapacity) {
		if operation == "add" {
			fmt.Fprintf(stderr, "git worktree add: %v, creating an ordinary checkout\n", err)
		}
		return 0, false
	}
	if err != nil {
		return fail(err)
	}
	cwd, err := gitWorktreeCwd(args[:sub])
	if err != nil {
		return fail(err)
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return fail(fmt.Errorf("find Jujutsu for the virtual worktree: %w", err))
	}
	run := workspace.NewRunnerIn(procgroup.NoReaper, env, workspace.CommandTimeout, map[string]string{"git": workerSystemGit, "jj": jj})
	switch operation {
	case "add":
		alias, err := worktreeAlias(cwd, operands[pathAt])
		if err != nil {
			return fail(err)
		}
		if err := addVirtualWorktree(bounded, run, call, args, env, sub, pathAt, alias, working.Base, stdout, stderr); err != nil {
			return fail(err)
		}
		return 0, true
	case "remove", "move", "unlock":
		if operation == "remove" {
			path, ok := worktreeRemovePath(operands)
			if !ok {
				return 0, false
			}
			operands = []string{path}
		}
		for _, arg := range operands {
			if operation != "remove" && strings.HasPrefix(arg, "-") {
				continue
			}
			for _, row := range rows {
				if !matchesVirtualWorktree(cwd, arg, row) {
					continue
				}
				if operation != "remove" {
					return fail(fmt.Errorf("%q is a managed virtual worktree", row.Alias))
				}
				if _, err := call(bounded, workspace.GitWorktreeRequest{Operation: "remove", ID: row.ID}); err != nil {
					return fail(err)
				}
				if target, err := os.Readlink(row.Alias); err == nil && target == row.Mount {
					if err := os.Remove(row.Alias); err != nil && !errors.Is(err, os.ErrNotExist) {
						return fail(err)
					}
				}
				if err := workspace.ForgetVirtualGitWorktree(bounded, run, row.Mount); err != nil {
					return fail(err)
				}
				return 0, true
			}
		}
	case "prune", "list":
		for _, row := range rows {
			if _, err := os.Lstat(filepath.Join(row.Mount, ".git")); errors.Is(err, os.ErrNotExist) {
				fmt.Fprintf(stderr, "git worktree %s: this worktree's pod is gone or its mount could not be restored: %s (%s)\n", operation, row.Alias, row.Mount)
				continue
			}
			if target, err := os.Readlink(row.Alias); err != nil || target != row.Mount {
				fmt.Fprintf(stderr, "git worktree %s: %s is no longer linked, keeping its worktree at %s\n", operation, row.Alias, row.Mount)
			}
		}
	}
	return 0, false
}

func worktreeRemovePath(args []string) (string, bool) {
	options := true
	var path string
	for _, arg := range args {
		if options && strings.HasPrefix(arg, "-") {
			switch arg {
			case "--":
				options = false
			case "-f", "-ff", "--force", "--no-force":
			default:
				return "", false
			}
			continue
		}
		if path != "" {
			return "", false
		}
		path = arg
	}
	return path, path != ""
}

func worktreeAddPath(args []string) (path int, checkout bool) {
	checkout = true
	path = -1
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--no-checkout":
			checkout = false
		case "--checkout":
			checkout = true
		case "--orphan", "-h", "--help":
			return -1, checkout
		case "-b", "-B", "--reason":
			i++
		case "--":
			if path < 0 && i+1 < len(args) {
				path = i + 1
			}
			return path, checkout
		default:
			if path < 0 && !strings.HasPrefix(arg, "-") {
				path = i
			}
		}
	}
	return path, checkout
}

func gitWorktreeCwd(globals []string) (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for i := 0; i < len(globals); i++ {
		arg := globals[i]
		switch arg {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--config-env", "--attr-source", "--shallow-file":
			i++
			if arg == "-C" && i < len(globals) && globals[i] != "" {
				cwd = fromGitCwd(cwd, globals[i])
				cwd, err = filepath.EvalSymlinks(cwd)
				if err != nil {
					return "", err
				}
			}
		}
	}
	return cwd, nil
}

func fromGitCwd(cwd, path string) string {
	if filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	return filepath.Join(cwd, path)
}

func worktreeAlias(cwd, operand string) (string, error) {
	alias := fromGitCwd(cwd, operand)
	info, err := os.Lstat(alias)
	if errors.Is(err, os.ErrNotExist) {
		return alias, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q already exists", operand)
	}
	if entries, err := os.ReadDir(alias); err != nil || len(entries) != 0 {
		return "", fmt.Errorf("%q already exists and is not an empty directory", operand)
	}
	return alias, nil
}

func matchesVirtualWorktree(cwd, operand string, row workspace.GitWorktreeRecord) bool {
	path := fromGitCwd(cwd, operand)
	if path == row.Alias || path == row.Mount {
		return true
	}
	resolved, err := filepath.EvalSymlinks(path)
	return err == nil && resolved == row.Mount
}

func addVirtualWorktree(ctx context.Context, run workspace.Runner, call func(context.Context, workspace.GitWorktreeRequest) ([]workspace.GitWorktreeRecord, error), args, env []string, sub, pathAt int, alias, sourceBase string, stdout, stderr io.Writer) error {
	tmp, err := os.MkdirTemp("", "legion-git-worktree-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	staged := filepath.Join(tmp, filepath.Base(alias))
	at := sub + 2 + pathAt
	add := slices.Clone(args[:at])
	if add[len(add)-1] == "--" {
		add[len(add)-1] = "--no-checkout"
		add = append(add, "--")
	} else {
		add = append(add, "--no-checkout")
	}
	add = append(append(add, staged), args[at+1:]...)
	git := func(argv ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, workerSystemGit, argv...)
		cmd.Env = env
		cmd.Stderr = stderr
		return cmd
	}
	cmd := git(add...)
	cmd.Stdout = stdout
	if err := cmd.Run(); err != nil {
		return err
	}
	commit, err := git("-C", staged, "rev-parse", "--verify", "HEAD^{commit}").Output()
	if err != nil {
		return err
	}
	gitdir, err := git("-C", staged, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		return err
	}
	head := strings.TrimSpace(string(commit))
	mountBase := head
	if head != sourceBase {
		remote, err := git("-C", staged, "--no-lazy-fetch", "for-each-ref", "--count=1", "--contains", head, "refs/remotes/origin").Output()
		if err != nil {
			return err
		}
		if len(remote) == 0 {
			// The sidecar cannot see local-only commits. Jujutsu writes their delta over the known lower.
			mountBase = sourceBase
		}
	}
	rows, err := call(ctx, workspace.GitWorktreeRequest{Operation: "add", Alias: alias, Commit: mountBase})
	if errors.Is(err, workspace.ErrGitWorktreeCapacity) || errors.Is(err, workspace.ErrGitWorktreeBrokerUnavailable) {
		fmt.Fprintf(stderr, "git worktree add: %v, creating an ordinary checkout\n", err)
		move := slices.Concat(args[:sub], []string{"worktree", "move", "-f", "-f", staged, alias})
		if err := git(move...).Run(); err != nil {
			return err
		}
		return git("-C", alias, "reset", "--hard", "HEAD").Run()
	}
	if err != nil {
		remove := slices.Concat(args[:sub], []string{"worktree", "remove", "-f", "-f", staged})
		return errors.Join(err, git(remove...).Run())
	}
	if len(rows) != 1 {
		return errors.New("the broker returned no new worktree")
	}
	row := rows[0]
	if err := workspace.AttachVirtualGitWorktree(ctx, run, row, head, strings.TrimSpace(string(gitdir)), func(message string) { fmt.Fprintln(stderr, message) }); err != nil {
		return fmt.Errorf("prepare %s at %s: %w", alias, row.Mount, err)
	}
	if err := os.MkdirAll(filepath.Dir(alias), 0755); err != nil {
		return err
	}
	if info, err := os.Lstat(alias); err == nil && info.IsDir() {
		if err := os.Remove(alias); err != nil {
			return fmt.Errorf("replace empty worktree directory %s with its link: %w", alias, err)
		}
	}
	if err := os.Symlink(row.Mount, alias); err != nil {
		return fmt.Errorf("link %s to virtual worktree %s: %w", alias, row.Mount, err)
	}
	return nil
}
