package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyEnv = "LEGION_WORKSPACE"

const (
	codexCopyRepository = "LEGION_CODEX_WORKING_COPY_REPOSITORY"
	codexCopyView       = "LEGION_CODEX_WORKING_COPY_VIEW"
	codexJjExecutable   = "LEGION_CODEX_WORKSPACE_JJ"
)

func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var start workspace.WorkingCopyStart
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--from <revision> | --base <branch> --merged-head <commit>]",
		Short: "Prepare a branch on origin and print the directory of its working copy",
		Args:  clicmd.NoArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if start.Branch == "" {
				return clicmd.UsageError{Err: fmt.Errorf("--branch names the branch of the working copy to make or start")}
			}
			if (start.Base == "") != (start.MergedHead == "") {
				return clicmd.UsageError{Err: fmt.Errorf("--base and --merged-head name the merge a next change starts from, and go together")}
			}
			if cmd.Flags().Changed("from") && start.Base != "" {
				return clicmd.UsageError{Err: fmt.Errorf("--from names the start of a new branch and cannot be used with --base and --merged-head")}
			}
			dir := ws.getenv(workingCopyEnv)
			if dir == "" {
				return fmt.Errorf("%s is not set, so there is no working copy to make or start; run this command in the role's own session", workingCopyEnv)
			}
			copyDir, err := workspace.TaskDir(dir, start.Branch)
			if err != nil {
				return fmt.Errorf("the working copy of %s: %w", start.Branch, err)
			}
			if copyDir != dir && start.Base != "" {
				return fmt.Errorf("--base starts the working copy of the issue's own branch for a next change, and %s is a task's branch: run this command with --branch %s alone", start.Branch, start.Branch)
			}
			path := ws.getenv("PATH")
			jj, ok := lookpath.On(path, "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", path)
			}
			git, ok := lookpath.On(path, "git")
			if !ok {
				return fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", path, start.Branch)
			}
			if repository := ws.getenv(codexCopyRepository); repository != "" {
				start.AuthorizedRepository, err = ghrepo.Parse("authorized Codex repository", repository)
				if err != nil {
					return err
				}
				origin, err := workspace.GitOriginFrom(ws.lookup)
				if err != nil {
					return err
				}
				start.AuthorizedOrigin = origin.URL(start.AuthorizedRepository)
				view := ws.getenv(codexCopyView)
				if view == "" {
					return runCodexWorkingCopy(cmd, stdout, ws, start, origin, dir, git)
				}
				git = filepath.Join(view, "git")
			}
			tools := map[string]string{"git": git, "jj": jj}
			budget := programbound.Of(&commandBudget)
			bounded, cancel := context.WithTimeout(cmd.Context(), budget)
			defer cancel()
			started := time.Now()
			start.Clock, start.Deadline = ws.clock, ws.clock.Now().Add(budget)
			start.Log = func(line string) { _, _ = fmt.Fprintln(cmd.ErrOrStderr(), line) }
			runIn := func(env []string) func(args ...string) (string, error) {
				return func(args ...string) (string, error) {
					if !start.AuthorizedRepository.IsZero() && args[0] == jj {
						args = slices.Concat(args[:1], []string{"--config=git.executable-path=" + workspace.TOMLString(git)}, args[1:])
					}
					return workspace.RunCommand(bounded, procgroup.NoReaper, budget, started, env, dir, nil, args)
				}
			}
			run := workspace.RunPastUnreachedRoutes(start.Log, git, ws.environ, runIn)
			create := func(repo, ref, commit string) (bool, error) {
				gh, ok := lookpath.On(ws.getenv("PATH"), "gh")
				if !ok {
					return false, fmt.Errorf("the role's gh is not on PATH")
				}
				_, err := run(gh, "api", "-X", "POST", "repos/"+repo+"/git/refs", "-f", "ref="+ref, "-f", "sha="+commit)
				if err != nil {
					for line := range strings.SplitSeq(err.Error(), "\n") {
						if line == "gh: Reference already exists (HTTP 422)" {
							return true, err
						}
					}
				}
				return false, err
			}
			at, err := start.Prepare(bounded, run, create, tools["git"], tools["jj"], dir)
			if err != nil {
				return err
			}
			if copyDir != dir {
				if copyDir, err = makeTaskCopy(bounded, cmd, ws, budget, tools, dir, start.Branch); err != nil {
					return err
				}
				if ws.getenv(shimwire.WarmCodegraphEnv) == "1" {
					warmTaskCopy(cmd, ws, copyDir)
				}
			} else if start.Base != "" {
				reportWorkingCopyStart(cmd.ErrOrStderr(), dir, start.Branch, at)
			}
			fmt.Fprintln(stdout, copyDir)
			return nil
		},
	}
	command.Flags().StringVar(&start.Branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&start.From, "from", "", "the revision for a branch missing on origin (default: origin's default branch head)")
	command.Flags().StringVar(&start.Base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&start.MergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

func newCodexWorkspaceJjCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	return &cobra.Command{
		Use:                "codex-workspace-jj <workspace> -- <jj arguments>",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) < 3 || args[1] != "--" {
				return clicmd.UsageError{Err: fmt.Errorf("pass a retained Codex workspace followed by -- and the Jujutsu arguments")}
			}
			copy, err := workspace.CheckedWorkingCopy(ws.getenv(workingCopyEnv), args[0])
			if err != nil {
				return err
			}
			if view := ws.getenv(codexCopyView); view != "" {
				jj := ws.getenv(codexJjExecutable)
				if !filepath.IsAbs(jj) {
					return fmt.Errorf("the managed Jujutsu executable must be an absolute path")
				}
				tools := map[string]string{"git": filepath.Join(view, "git"), "jj": jj}
				run := ws.runner(programbound.Of(&commandBudget), tools)
				result, err := workspace.RunCheckedIn(cmd.Context(), run, copy, append([]string{"jj"}, args[2:]...))
				if err != nil {
					return err
				}
				_, err = fmt.Fprintln(stdout, result.Stdout)
				return err
			}
			jj, ok := lookpath.On(ws.getenv("PATH"), "jj")
			if !ok {
				return fmt.Errorf("the managed Codex workspace needs an absolute Jujutsu executable on PATH")
			}
			git, ok := lookpath.On(ws.getenv("PATH"), "git")
			if !ok {
				return fmt.Errorf("the managed Codex workspace needs an absolute Git executable on PATH")
			}
			repo, err := ghrepo.Parse("authorized Codex repository", ws.getenv(runtime.CodexRepositoryVariable))
			if err != nil {
				return err
			}
			origin, err := workspace.GitOriginFrom(ws.lookup)
			if err != nil {
				return err
			}
			ws.environ = append(shimwire.WithoutEnv(ws.environ, codexJjExecutable), codexJjExecutable+"="+jj)
			return runCodexWorkspace(cmd, stdout, ws, copy, git, origin, origin.URL(repo), append([]string{"codex-workspace-jj"}, args...))
		},
	}
}

func runCodexWorkingCopy(cmd *cobra.Command, stdout io.Writer, ws workspaceProcess, start workspace.WorkingCopyStart, origin workspace.GitOrigin, dir, git string) error {
	copy, err := workspace.CheckedWorkingCopy(dir, dir)
	if err != nil {
		return err
	}
	args := []string{"working-copy", "--branch", start.Branch}
	if start.From != "" {
		args = append(args, "--from", start.From)
	}
	if start.Base != "" {
		args = append(args, "--base", start.Base, "--merged-head", start.MergedHead)
	}
	return runCodexWorkspace(cmd, stdout, ws, copy, git, origin, start.AuthorizedOrigin, args)
}

func runCodexWorkspace(cmd *cobra.Command, stdout io.Writer, ws workspaceProcess, copy workspace.Workspace, git string, origin workspace.GitOrigin, url string, command []string) error {
	codex := ws.getenv(runtime.CodexBinaryVariable)
	legion := ws.getenv("LEGION_CODEX_LEGION_BINARY")
	home := ws.getenv(runtime.CodexHomeVariable)
	if !filepath.IsAbs(codex) || !filepath.IsAbs(legion) || !filepath.IsAbs(home) {
		return fmt.Errorf("the managed Codex workspace requires absolute Codex, Legion and Codex home paths")
	}
	gitDir := filepath.Join(copy.Clone, ".git")
	state := filepath.Join(home, runtime.CodexWorkingCopyDirectory)
	view, err := os.MkdirTemp(state, "git-")
	if err != nil {
		return fmt.Errorf("prepare the managed working-copy Git view: %w", err)
	}
	defer os.RemoveAll(view)
	cwd, err := os.MkdirTemp(state, "cwd-")
	if err != nil {
		return fmt.Errorf("prepare the managed working-copy sandbox directory: %w", err)
	}
	defer os.RemoveAll(cwd)
	if err := writeCodexWorkingCopyGit(view, gitDir, git, legion, url, origin); err != nil {
		return err
	}
	env := slices.DeleteFunc(slices.Clone(ws.environ), func(pair string) bool {
		return strings.HasPrefix(pair, "GIT_") || strings.HasPrefix(pair, "JJ_CONFIG=")
	})
	env = append(env, codexCopyView+"="+view, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "JJ_CONFIG=/dev/null")
	roots := []string{filepath.Dir(copy.Dir), gitDir, filepath.Join(copy.Clone, ".jj")}
	var entries []string
	for _, root := range roots {
		entries = append(entries, workspace.TOMLString(root)+" = true")
	}
	args := append([]string{
		"--config", "permissions.legion_working_copy.workspace_roots={" + strings.Join(entries, ",") + "}",
		"sandbox", "--permission-profile", "legion_working_copy", "--", legion,
	}, command...)
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(cmd.Context(), budget)
	defer cancel()
	child := exec.CommandContext(bounded, codex, args...)
	child.Dir, child.Env = cwd, env
	child.Stdout, child.Stderr = stdout, cmd.ErrOrStderr()
	procgroup.Configure(child)
	if err := procgroup.Run(child, procgroup.NoReaper); err != nil {
		return fmt.Errorf("run the managed workspace command in the Codex sandbox: %w", err)
	}
	return nil
}

func writeCodexWorkingCopyGit(view, gitDir, git, legion, url string, origin workspace.GitOrigin) error {
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, gitDir, gitDir)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := writeCodexWorkingCopyHead(view, gitDir, fd); err != nil {
		return err
	}
	file, err := rolefile.OpenRegular(fd, "config", filepath.Join(gitDir, "config"), unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	raw, err := rolefile.ReadBounded(file, file.Name(), 1<<20)
	_ = file.Close()
	if err != nil {
		return err
	}
	header := "[core]\n\trepositoryFormatVersion = 0\n\tbare = true\n"
	inExtensions := false
	for line := range strings.Lines(string(raw)) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			inExtensions = strings.EqualFold(line, "[extensions]")
		}
		key, value, ok := strings.Cut(line, "=")
		if inExtensions && ok && strings.EqualFold(strings.TrimSpace(key), "objectFormat") {
			switch strings.ToLower(strings.Trim(strings.TrimSpace(value), `"`)) {
			case "sha1":
			case "sha256":
				header = "[core]\n\trepositoryFormatVersion = 1\n\tbare = true\n[extensions]\n\tobjectFormat = sha256\n"
			default:
				return fmt.Errorf("the shared clone has an unsupported object format")
			}
		}
	}
	var config strings.Builder
	config.WriteString(header)
	fmt.Fprintf(&config, "[remote \"origin\"]\n\turl = %s\n\tfetch = +refs/heads/*:refs/remotes/origin/*\n\ttagOpt = --no-tags\n",
		workspace.TOMLString(url))
	fmt.Fprintf(&config, "[credential \"https://github.com\"]\n\thelper = %s\n\tuseHttpPath = true\n\tinteractive = false\n",
		workspace.TOMLString("!"+shellprefix.Word(legion)+" git-credential"))
	if _, ok := origin.CAPair(); ok {
		fmt.Fprintf(&config, "[http %s]\n\tsslCAInfo = %s\n", workspace.TOMLString(origin.Base+"/"), workspace.TOMLString(origin.CAFile))
	}
	if err := os.WriteFile(filepath.Join(view, "config"), []byte(config.String()), 0o600); err != nil {
		return err
	}
	for _, name := range []string{"refs", "packed-refs", "objects", "shallow"} {
		if err := os.Symlink(filepath.Join(gitDir, name), filepath.Join(view, name)); err != nil {
			return err
		}
	}
	script := "#!/bin/sh\nreal=" + shellprefix.Word(git) + "\nview=" + shellprefix.Word(view) + "\n" + codexCopyGitScript
	return os.WriteFile(filepath.Join(view, "git"), []byte(script), 0o700)
}

func writeCodexWorkingCopyHead(view, gitDir string, fd int) error {
	path := filepath.Join(gitDir, "HEAD")
	file, err := rolefile.OpenRegular(fd, "HEAD", path, unix.O_RDONLY, 0)
	if err != nil {
		return fmt.Errorf("open the managed working copy's HEAD: %w", err)
	}
	defer file.Close()
	raw, err := rolefile.ReadBounded(file, path, 4096)
	if err != nil {
		return fmt.Errorf("read the managed working copy's HEAD: %w", err)
	}
	head := strings.TrimSuffix(string(raw), "\n")
	ref, symbolic := strings.CutPrefix(head, "ref: ")
	if !(symbolic && validCodexWorkingCopyHeadRef(ref)) && !commitid.Valid(head) {
		return fmt.Errorf("the shared clone's HEAD must name a Git reference or a detached commit ID")
	}
	// Git treats a symlink at HEAD as a ref name, so the private view needs a regular file.
	return os.WriteFile(filepath.Join(view, "HEAD"), []byte(head+"\n"), 0o600)
}

func validCodexWorkingCopyHeadRef(ref string) bool {
	if !strings.HasPrefix(ref, "refs/") || strings.HasSuffix(ref, ".") ||
		strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.ContainsAny(ref, "~^:?*[\\") ||
		strings.ContainsFunc(ref, func(r rune) bool { return r <= ' ' || r == '\x7f' }) {
		return false
	}
	for part := range strings.SplitSeq(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// Jujutsu creates temporary fetch refs in the shared clone. Physical worktree
// commands use its original Git directory so their pointers survive the view.
const codexCopyGitScript = `set -eu
unset GIT_CONFIG_COUNT GIT_CONFIG_PARAMETERS GIT_DIR GIT_COMMON_DIR GIT_WORK_TREE
gitdir=
worktree=
while [ "$#" -gt 0 ]; do
    case "$1" in
      --git-dir=*) gitdir=${1#--git-dir=}; shift ;;
      --git-dir) gitdir=$2; shift 2 ;;
      --work-tree=*) worktree=$1; shift ;;
      -c) case "$2" in core.fsmonitor=false|submodule.recurse=false) shift 2 ;; *) exit 2 ;; esac ;;
      --no-replace-objects) shift ;;
      --literal-pathspecs) [ "${2-}" = "diff" ] || exit 2; shift ;;
      *) break ;;
    esac
done
full_commit() {
    case "$1" in *[!0-9a-f]*|"") return 1 ;; esac
    [ "${#1}" -eq 40 ] || [ "${#1}" -eq 64 ]
}
replay_diff() {
    [ "$#" -ge 8 ] && [ "$2" = "--no-ext-diff" ] &&
      [ "$3" = "--no-textconv" ] && [ "$4" = "--no-renames" ] || return 1
    shift 4
    case "$1" in
      --binary) shift ;;
      --name-only) [ "$#" -ge 5 ] && [ "$2" = "-z" ] || return 1; shift 2 ;;
      *) return 1 ;;
    esac
    full_commit "$1" && full_commit "$2" && [ "$3" = "--" ] || return 1
    shift 3
    for path do
        case "$path" in
          ""|/*|.|./*|*/.|*/./*|..|../*|*/..|*/../*|*//*|*/|.git|.git/*|.jj|.jj/*) return 1 ;;
        esac
    done
}
case "${1-}" in
    worktree|read-tree)
      [ -n "$gitdir" ] || exit 2
      GIT_ALLOW_PROTOCOL= exec "$real" --git-dir="$gitdir" ${worktree:+"$worktree"} -c core.hooksPath=/dev/null \
        -c core.fsmonitor=false -c gc.auto=0 -c maintenance.auto=false "$@"
      ;;
    diff)
      [ -n "$gitdir" ] && [ -n "$worktree" ] && replay_diff "$@" || exit 2
      GIT_ALLOW_PROTOCOL= exec "$real" --git-dir="$gitdir" "$worktree" -c core.hooksPath=/dev/null \
        -c core.fsmonitor=false -c gc.auto=0 -c maintenance.auto=false --literal-pathspecs "$@"
      ;;
    apply)
      [ -n "$gitdir" ] && [ -n "$worktree" ] || exit 2
      case "$#" in
        3) [ "$2" = "--whitespace=nowarn" ] && [ "$3" = "-" ] || exit 2 ;;
        4) [ "$2" = "--check" ] && [ "$3" = "--whitespace=nowarn" ] && [ "$4" = "-" ] || exit 2 ;;
        5) [ "$2" = "--reverse" ] && [ "$3" = "--check" ] &&
             [ "$4" = "--whitespace=nowarn" ] && [ "$5" = "-" ] || exit 2 ;;
        *) exit 2 ;;
      esac
      GIT_ALLOW_PROTOCOL= exec "$real" --git-dir="$gitdir" "$worktree" -c core.hooksPath=/dev/null \
        -c apply.ignoreWhitespace=no -c core.fsmonitor=false -c gc.auto=0 -c maintenance.auto=false "$@"
      ;;
    update-ref)
      [ -n "$gitdir" ] && [ -n "$worktree" ] && [ "$#" -eq 3 ] &&
        [ "$2" = "refs/legion/workspace-recovery/$3" ] && full_commit "$3" || exit 2
      GIT_ALLOW_PROTOCOL= exec "$real" --git-dir="$gitdir" "$worktree" -c core.hooksPath=/dev/null \
        -c core.fsmonitor=false -c gc.auto=0 -c maintenance.auto=false "$@"
      ;;
    ls-remote|remote|rev-parse|for-each-ref|rev-list|cat-file|fetch|push)
      GIT_ALLOW_PROTOCOL=https exec "$real" --git-dir="$view" -c core.hooksPath=/dev/null \
        -c core.fsmonitor=false -c gc.auto=0 -c maintenance.auto=false "$@"
      ;;
    *) printf 'Unsupported Git command for the managed working copy: %s\n' "${1-}" >&2; exit 2 ;;
esac
`

func makeTaskCopy(bounded context.Context, cmd *cobra.Command, ws workspaceProcess, budget time.Duration, tools map[string]string, dir, branch string) (string, error) {
	run := ws.runner(budget, tools)
	printed := make(map[string]bool)
	log := func(line string) {
		printed[line] = true
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), line)
	}
	task, err := workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, log)
	if err != nil {
		return "", fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	issue, _, _ := strings.Cut(strings.TrimPrefix(branch, "legion/"), ".")
	notices, noticeErr := workspace.RecoveryNotices(task.Dir, issue)
	if noticeErr != nil {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), noticeErr)
	}
	for _, notice := range notices {
		if !printed[notice] {
			_, _ = fmt.Fprintln(cmd.ErrOrStderr(), notice)
		}
	}
	return task.Dir, nil
}

func warmTaskCopy(cmd *cobra.Command, ws workspaceProcess, dir string) {
	if err := detachCodegraphBuild(dir, ws.tempDir(), []string{"worker-shim", "host", shimwire.OpWarmCodegraphPodRun, dir}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), dir, err)
	}
}

func reportWorkingCopyStart(stderr io.Writer, dir, branch string, at workspace.StartedAt) {
	if at.Moved {
		fmt.Fprintf(stderr, "The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", dir, at.From, at.At, branch)
	} else {
		fmt.Fprintf(stderr, "The working copy %s is already on %s, at commit %s.\n", dir, branch, at.At)
	}
	if at.BehindBase {
		fmt.Fprintf(stderr, "Branch %s on origin holds commits that %s does not hold.\n",
			at.Base, branch)
	}
}
