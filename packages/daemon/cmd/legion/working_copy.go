package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workingCopyEnv names the issue's own workspace in every role's environment: the directory a
// role starts in, beside which each task's working copy lies.
const workingCopyEnv = "LEGION_WORKSPACE"

// newWorkingCopyCommand is `legion working-copy`, which a role runs in its own turn where its task
// names it: the daemon changes no working copy. --branch names the branch the role works: for a
// task's own branch, the command makes that task's working copy beside the issue's workspace where
// it is not there yet, or brings the one there up to date (makeTaskCopy), and every role of the
// task works in that one copy; for the issue's own branch, the copy is the issue's workspace
// itself. With --base and --merged-head, which a next change's task names, it starts the issue's
// workspace at the issue's branch after the merge (startWorkingCopy). It prints the working copy's
// directory on stdout, and what it did on stderr.
func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var branch, ref, base, mergedHead string
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--ref <head-branch> | --base <branch> --merged-head <commit>]",
		Short: "Make or bring up a task's working copy, or start the issue's at its branch after a merge, and print its directory (a role runs it, named in its task)",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if branch == "" {
				return usageError{fmt.Errorf("--branch names the branch of the working copy to make or start")}
			}
			if (base == "") != (mergedHead == "") {
				return usageError{fmt.Errorf("--base and --merged-head name the merge a next change starts from, and go together")}
			}
			if cmd.Flags().Changed("ref") {
				if !legionclaim.LiteralImportedRef(ref) {
					return usageError{fmt.Errorf("--ref %q is not a literal Git branch name", ref)}
				}
				if base != "" {
					return usageError{fmt.Errorf("--ref cannot be combined with --base or --merged-head")}
				}
			}
			dir := ws.getenv(workingCopyEnv)
			if dir == "" {
				return fmt.Errorf("%s is not set, so there is no working copy to make or start; run this command in the role's own session", workingCopyEnv)
			}
			copyDir, err := workspace.TaskDir(dir, branch)
			if err != nil {
				return fmt.Errorf("the working copy of %s: %w", branch, err)
			}
			if ref != "" && copyDir == dir {
				return usageError{fmt.Errorf("--ref requires a task's own working copy, not the issue's")}
			}
			jj, ok := lookpath.On(ws.getenv("PATH"), "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", ws.getenv("PATH"))
			}
			switch {
			case copyDir != dir && base != "":
				return fmt.Errorf("--base starts the working copy of the issue's own branch for a next change, and %s is a task's branch: run this command with --branch %s alone", branch, branch)
			case copyDir != dir:
				if copyDir, err = makeTaskCopy(cmd, ws, jj, dir, branch, ref); err != nil {
					if errors.Is(err, workspace.ErrInvalidImportedRef) {
						return usageError{fmt.Errorf("--ref %q is not a literal Git branch name", ref)}
					}
					return err
				}
				if ws.getenv(shimwire.WarmCodegraphEnv) == "1" {
					warmTaskCopy(cmd, ws, copyDir)
				}
			case base != "":
				if err := startWorkingCopy(cmd.Context(), cmd.ErrOrStderr(), ws, jj, dir, branch, base, mergedHead); err != nil {
					return err
				}
			}
			fmt.Fprintln(stdout, copyDir)
			return nil
		},
	}
	command.Flags().StringVar(&branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&ref, "ref", "", "check out this existing branch from origin without tracking it; --branch names only the task's directory")
	command.Flags().StringVar(&base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&mergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

// makeTaskCopy makes the working copy of branch, a task's own branch, beside the issue's workspace
// dir, or brings the one there up to date (workspace.ProvisionTask), and answers its directory. The
// lock waits and the commands before the checkout share one slow-command budget; the checkout gets
// workspace.CheckoutTimeout, since a whole checkout outlives that budget. Its commands run with the
// role's own environment, git configuration included, which in an issue pod routes the clone's
// origin as the operator set it.
func makeTaskCopy(cmd *cobra.Command, ws workspaceProcess, jj, dir, branch, ref string) (string, error) {
	git, ok := lookpath.On(ws.getenv("PATH"), "git")
	if !ok {
		return "", fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", ws.getenv("PATH"), branch)
	}
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(cmd.Context(), budget)
	defer cancel()
	run := ws.runner(budget, map[string]string{"git": git, "jj": jj})
	log := func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) }
	task, err := workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, ref, log)
	if err != nil {
		return "", fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	return task.Dir, nil
}

// warmTaskCopy starts the build of the CodeGraph index of the task's working copy dir, as the
// role's shim builds the issue workspace's, under the issue pod's guard: it runs detached (`legion
// worker-shim host warm-codegraph-pod-run`, shimwire.OpWarmCodegraphPodRun, warmCodegraphPodRun),
// with its log in the role's TMPDIR, so the role waits on no index; the issue pod's memory guard
// knows it by those words as a CodeGraph warm-up (internal/launcher's codegraphBuild). The command
// starts it where the role's shim says it builds its workspace's index (shimwire.WarmCodegraphEnv),
// in an issue pod and never on a tmux pane. A build that cannot start is said on stderr and the
// working copy stands, since a role with no index reads the source instead.
func warmTaskCopy(cmd *cobra.Command, ws workspaceProcess, dir string) {
	if err := detachCodegraphBuild(dir, ws.tempDir(), []string{"worker-shim", "host", shimwire.OpWarmCodegraphPodRun, dir}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), dir, err)
	}
}

// startWorkingCopy starts the issue's workspace dir at the issue's own branch, branch, for a next
// change (workspace.StartAtBranch), and tells stderr what the start did. Its commands share one
// slow-command budget, as one step of a role's turn, and run with the role's own environment, so
// its fetch uses the role's git credential. A refusal goes out in the start's own words, which
// name the jj command out of it.
func startWorkingCopy(ctx context.Context, stderr io.Writer, ws workspaceProcess, jj, dir, branch, base, mergedHead string) error {
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	started := time.Now()
	run := func(args ...string) (string, error) {
		return workspace.RunCommand(bounded, procgroup.NoReaper, budget, started, ws.environ, dir, nil, args)
	}
	at, err := workspace.StartAtBranch(run, jj, dir, branch, base, mergedHead)
	if err != nil {
		return err
	}
	if at.Moved {
		fmt.Fprintf(stderr, "The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", dir, at.From, at.At, branch)
	} else {
		fmt.Fprintf(stderr, "The working copy %s is already on %s, at commit %s.\n", dir, branch, at.At)
	}
	if at.BehindBase {
		fmt.Fprintf(stderr, "Branch %s on origin holds commits that %s does not hold. Merge %s into %s before you start this task.\n",
			base, branch, base, branch)
	}
	return nil
}
