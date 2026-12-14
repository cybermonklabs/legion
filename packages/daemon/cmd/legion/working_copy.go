package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workingCopyEnv names the issue's own working copy, which every role of the issue is launched in
// and which this command derives a task's working copy from (workspace.TaskDir).
const workingCopyEnv = "LEGION_WORKSPACE"

// workingCopyBudget is how long each jj or git command of `legion working-copy` gets, apart from a
// task copy's checkout, which gets workspace.CheckoutTimeout as every provisioning's does: the
// role runs this command in its own turn, so the bound is the role's patience with a fetch, not a
// daemon's with an agent round trip.
const workingCopyBudget = 10 * time.Minute

// newWorkingCopyCommand is `legion working-copy`, which a role runs for its task before it changes
// a file, named in the first line of the task's text where it is needed: the daemon's delivery
// changes no working copy (amendment R39), so the two changes a delivery used to make are the
// role's own.
//
// With --base and --merged-head it starts the issue's own working copy at the issue's branch, for
// a next change whose merge moved that branch (workspace.StartAtBranch): the same steps the shim
// ran for the daemon's `start-at-branch` frame, now under the role's own jj, credential and turn.
// It prints what moved, and whether origin's base holds commits the branch does not, as the
// sentences the daemon used to put in front of the task; a refusal is the command's error, with
// jj's own words and its ways out, and the working copy stays where it was.
//
// Without them it makes the working copy of a task's own branch beside the issue's and brings one
// that is there up to date (workspace.ProvisionTask), prints its directory, and builds its
// CodeGraph index, as the issue's own copy is built at a role's launch. The issue's own branch
// needs neither, and is answered with the workspace itself.
func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var branch, base, mergedHead string
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--base <branch> --merged-head <commit>]",
		Short: "Make this task's working copy, or start the issue's at its branch for a next change (a role runs it, named in its task)",
		Args:  cobra.NoArgs,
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
				return startWorkingCopy(cmd, stdout, ws, jj, dir, branch, base, mergedHead)
			}
			return makeTaskWorkingCopy(cmd, stdout, ws, jj, dir, branch)
		},
	}
	command.Flags().StringVar(&branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&mergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

// startWorkingCopy starts the issue's own working copy at branch (workspace.StartAtBranch) and
// prints what the start did. A branch that is not the issue's own is refused before any command
// runs, as the shim refused one: a task's branch has a working copy of its own beside this one.
func startWorkingCopy(cmd *cobra.Command, stdout io.Writer, ws workspaceProcess, jj, dir, branch, base, mergedHead string) error {
	if err := startsAtIssueBranch(dir, branch); err != nil {
		return err
	}
	run := workingCopyRunner(cmd.Context(), ws, dir)
	started, err := workspace.StartAtBranch(run, jj, dir, branch, base, mergedHead)
	if err != nil {
		return err
	}
	if !started.Moved {
		fmt.Fprintf(stdout, "The working copy %s is already on %s, at commit %s.\n", dir, branch, started.At)
	} else {
		fmt.Fprintf(stdout, "The working copy %s moved from commit %s to %s, the head of %s after the merge.\n", dir, started.From, started.At, branch)
	}
	if started.BehindBase {
		fmt.Fprintf(stdout, "Branch %s on origin holds commits that %s does not hold. Merge %s into %s before you start this task.\n",
			base, branch, base, branch)
	}
	return nil
}

// startsAtIssueBranch refuses a branch the issue's own working copy may not be put on: only the
// issue's own branch, legion/<KEY>, whose key the working copy's directory names
// (workspace.Location lower-cases it). A task's branch has its own working copy beside this one,
// and a branch of another issue is no branch of this role's.
func startsAtIssueBranch(dir, branch string) error {
	if own, err := workspace.TaskDir(dir, branch); err != nil || own != dir {
		return fmt.Errorf("the working copy %s cannot be started at %s: this command starts the issue's own branch in the issue's own working copy, and a task's branch has a working copy of its own", dir, branch)
	}
	return nil
}

// makeTaskWorkingCopy makes the working copy of a task's own branch beside the issue's and brings
// one that is there up to date (workspace.ProvisionTask), and prints its directory. The issue's own
// branch has the issue's own working copy, which the role's launch provisioned, so it is printed
// and nothing is run. The CodeGraph index of a copy this command made is built before it returns,
// as a role's launch builds the issue's own (internal/shim's warm-up): a role queries that index.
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
	run := ws.runner(workingCopyBudget, map[string]string{"git": git, "jj": jj})
	task, err := workspace.ProvisionTask(cmd.Context(), cmd.Context(), run, dir, branch, func(line string) {
		fmt.Fprintln(cmd.ErrOrStderr(), line)
	})
	if err != nil {
		return fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	workspace.WarmCodegraphIndexNow(cmd.Context(), procgroup.NoReaper, task.Dir, "")
	fmt.Fprintln(stdout, task.Dir)
	return nil
}

// workingCopyRunner runs one jj command of the start in the working copy itself, under this
// process's environment, which is the role's: its jj reads the repository of the directory it runs
// in before it applies -R (workspace.RunCommand), and its fetch uses the role's own git credential.
func workingCopyRunner(ctx context.Context, ws workspaceProcess, dir string) func(args ...string) (string, error) {
	started := time.Now()
	return func(args ...string) (string, error) {
		return workspace.RunCommand(ctx, procgroup.NoReaper, workingCopyBudget, started, ws.environ, dir, nil, args)
	}
}
