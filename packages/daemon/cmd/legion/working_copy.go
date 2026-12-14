package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workingCopyEnv names the issue's own working copy in every role's environment.
const workingCopyEnv = "LEGION_WORKSPACE"

// newWorkingCopyCommand is `legion working-copy`, which a role runs before it changes a file
// where the first line of its task names it. The delivery of a task runs none of it: another role
// may be at work in the issue's working copy then, and the role that runs this command does so
// in its own turn.
func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var branch, base, mergedHead string
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--base <branch> --merged-head <commit>]",
		Short: "Make this task's working copy, or start the issue's at its branch for a next change (a role runs it, named in its task)",
		Args:  noArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if branch == "" {
				return usageError{fmt.Errorf("--branch names the branch of the working copy to make or start")}
			}
			if (base == "") != (mergedHead == "") {
				return usageError{fmt.Errorf("--base and --merged-head name the merge a next change starts from, and go together")}
			}
			dir := ws.getenv(workingCopyEnv)
			if dir == "" {
				return fmt.Errorf("%s is not set, so there is no working copy to make or start; run this command in the role's own session", workingCopyEnv)
			}
			jj, ok := lookpath.On(ws.getenv("PATH"), "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", ws.getenv("PATH"))
			}
			if base != "" {
				return startWorkingCopy(cmd.Context(), stdout, ws, jj, dir, branch, base, mergedHead)
			}
			return makeTaskWorkingCopy(cmd, stdout, ws, jj, dir, branch)
		},
	}
	command.Flags().StringVar(&branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&mergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

// startWorkingCopy starts the issue's own working copy at branch, the issue's own branch, for a
// next change (workspace.StartAtBranch), and prints what the start did. Its commands share one
// slow-command budget, as one step of a role's turn. A refusal goes out in the start's own words,
// which name the jj command out of it.
func startWorkingCopy(ctx context.Context, stdout io.Writer, ws workspaceProcess, jj, dir, branch, base, mergedHead string) error {
	own, err := workspace.TaskDir(dir, branch)
	switch {
	case err != nil:
		return fmt.Errorf("the working copy %s cannot be started at %s: %w", dir, branch, err)
	case own != dir:
		return fmt.Errorf("the working copy %s cannot be started at %s, a task's branch, whose working copy is %s: run this command with --branch %s alone", dir, branch, own, branch)
	}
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
		fmt.Fprintf(stdout, "The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", dir, at.From, at.At, branch)
	} else {
		fmt.Fprintf(stdout, "The working copy %s is already on %s, at commit %s.\n", dir, branch, at.At)
	}
	if at.BehindBase {
		fmt.Fprintf(stdout, "Branch %s on origin holds commits that %s does not hold. Merge %s into %s before you start this task.\n",
			base, branch, base, branch)
	}
	return nil
}

// makeTaskWorkingCopy makes the working copy of a task's own branch beside the issue's, or brings
// the one there up to date (workspace.ProvisionTask), prints its directory, and starts the build
// of its CodeGraph index, which a role queries in place of reading the tree. The issue's own
// branch is the issue's own working copy, which the role's launch made, so it is printed and
// nothing runs. The lock waits and the commands before the checkout share one slow-command budget;
// the checkout gets workspace.CheckoutTimeout, since a whole checkout outlives that budget. In a
// launch that asks for the restore of a backlog's saved work (shimwire.RestoreSavedWorkEnv), the
// copy is then put back on the work its saved branch holds (workspace.RestoreSaved): the launch's
// own restore leaves a copy its budget does not reach to this command.
//
// The build runs detached (`legion worker-shim host warm-codegraph-run`), with its log in the
// role's TMPDIR, so the role waits on no index: a build that cannot start is said on stderr and
// the working copy stands, since a role with no index reads the source instead.
func makeTaskWorkingCopy(cmd *cobra.Command, stdout io.Writer, ws workspaceProcess, jj, dir, branch string) error {
	target, err := workspace.TaskDir(dir, branch)
	if err != nil {
		return fmt.Errorf("the working copy of %s: %w", branch, err)
	}
	if target == dir {
		fmt.Fprintln(stdout, dir)
		return nil
	}
	git, ok := lookpath.On(ws.getenv("PATH"), "git")
	if !ok {
		return fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", ws.getenv("PATH"), branch)
	}
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(cmd.Context(), budget)
	defer cancel()
	run := ws.runner(budget, map[string]string{"git": git, "jj": jj})
	task, err := workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, func(line string) {
		fmt.Fprintln(cmd.ErrOrStderr(), line)
	})
	if err != nil {
		return fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	if ws.getenv(shimwire.RestoreSavedWorkEnv) == "1" {
		restoring, cancel := context.WithTimeout(cmd.Context(), budget)
		defer cancel()
		started := time.Now()
		runIn := func(at string, args ...string) (string, error) {
			return workspace.RunCommand(restoring, procgroup.NoReaper, budget, started, ws.environ, at, nil, args)
		}
		if _, err := workspace.RestoreSaved(runIn, jj, git, task.Dir, ws.getenv("LEGION_ISSUE")); err != nil {
			return fmt.Errorf("put the saved work of %s back: %w", task.Dir, err)
		}
	}
	if err := startTheCodegraphBuild(paneuser.WarmCodegraphRequest{Dir: task.Dir, LogDir: ws.tempDir()}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), task.Dir, err)
	}
	fmt.Fprintln(stdout, task.Dir)
	return nil
}
