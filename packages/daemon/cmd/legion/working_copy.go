package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const workingCopyEnv = "LEGION_WORKSPACE"

func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var branch, base, mergedHead string
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--base <branch> --merged-head <commit>]",
		Short: "Make or bring up a task's working copy, or start the issue's at its branch after a merge, and print its directory (a role runs it, named in its task)",
		Args:  clicmd.NoArguments,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if branch == "" {
				return clicmd.UsageError{Err: fmt.Errorf("--branch names the branch of the working copy to make or start")}
			}
			if (base == "") != (mergedHead == "") {
				return clicmd.UsageError{Err: fmt.Errorf("--base and --merged-head name the merge a next change starts from, and go together")}
			}
			dir := ws.getenv(workingCopyEnv)
			if dir == "" {
				return fmt.Errorf("%s is not set, so there is no working copy to make or start; run this command in the role's own session", workingCopyEnv)
			}
			copyDir, err := workspace.TaskDir(dir, branch)
			if err != nil {
				return fmt.Errorf("the working copy of %s: %w", branch, err)
			}
			jj, ok := lookpath.On(ws.getenv("PATH"), "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", ws.getenv("PATH"))
			}
			switch {
			case copyDir != dir && base != "":
				return fmt.Errorf("for a next change, use the issue's own branch with --base and --merged-head; %s is a task's branch. To open it, use --branch %s without those flags", branch, branch)
			case copyDir != dir:
				if copyDir, err = makeTaskCopy(cmd, ws, jj, dir, branch); err != nil {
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
	command.Flags().StringVar(&base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&mergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

func makeTaskCopy(cmd *cobra.Command, ws workspaceProcess, jj, dir, branch string) (string, error) {
	git, ok := lookpath.On(ws.getenv("PATH"), "git")
	if !ok {
		return "", fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", ws.getenv("PATH"), branch)
	}
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(cmd.Context(), budget)
	defer cancel()
	run := ws.runner(budget, map[string]string{"git": git, "jj": jj})
	log := func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) }
	task, err := workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, log)
	if err != nil {
		return "", fmt.Errorf("make the working copy of %s: %w", branch, err)
	}
	return task.Dir, nil
}

func warmTaskCopy(cmd *cobra.Command, ws workspaceProcess, dir string) {
	if err := detachCodegraphBuild(dir, ws.tempDir(), []string{"worker-shim", "host", shimwire.OpWarmCodegraphPodRun, dir}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), dir, err)
	}
}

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
		fmt.Fprintf(stderr, "Branch %s on origin holds commits that %s does not hold.\n",
			base, branch)
	}
	return nil
}
