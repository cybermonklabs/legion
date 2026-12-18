package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// workingCopyEnv names the issue's own workspace in every role's environment: the directory a
// role starts in, beside which each agent session's working copies lie.
const workingCopyEnv = "LEGION_WORKSPACE"

// newWorkingCopyCommand is `legion working-copy`, which a role runs before it changes a file
// where the first line of its task names it. It works in the session's own working copy of the
// branch: the agent session the role's process is (workspace.AgentEnv) has a copy of its own of
// each branch it works, so no other session's edit or move reaches it, and work passes between
// sessions as commits they push. A process that names no agent session is a role a daemon of the
// release before launched into a pod of this release, after a rollback: it works the copy every
// session of its issue shared (workspace.ProvisionShared), as that release's command made it. The
// delivery of a task runs none of it: the role that runs this command does so in its own turn.
func newWorkingCopyCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var branch, base, mergedHead string
	command := &cobra.Command{
		Use:   "working-copy --branch <branch> [--base <branch> --merged-head <commit>]",
		Short: "Make this session's working copy of a branch, or start it at the issue's branch for a next change (a role runs it, named in its task)",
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
			// No refusal of an empty agent: a daemon of the release before names none to the roles
			// it launches into a pod of this release, and its roles work the shared copies.
			agent := legionclaim.Agent(ws.getenv(workspace.AgentEnv))
			jj, ok := lookpath.On(ws.getenv("PATH"), "jj")
			if !ok {
				return fmt.Errorf("jj is not on PATH (%s), and this command runs jj", ws.getenv("PATH"))
			}
			if base != "" {
				if _, part, ok := legionclaim.BranchTask(branch); !ok || part != "" {
					return fmt.Errorf("--base starts the working copy of the issue's own branch for a next change, and %s is no issue's own branch: run this command with --branch %s alone", branch, branch)
				}
			}
			own, made, err := makeSessionCopy(cmd, ws, jj, dir, branch, agent)
			if err != nil {
				return err
			}
			// A copy made now, or the copy a task on a branch of its own names at every run, has
			// its index built; a next change's start of a copy that was there leaves its index to
			// the build its making started.
			if made || base == "" {
				warmSessionCopy(cmd, ws, own)
			}
			if base != "" {
				return startWorkingCopy(cmd.Context(), stdout, ws, jj, own, branch, base, mergedHead)
			}
			fmt.Fprintln(stdout, own)
			return nil
		},
	}
	command.Flags().StringVar(&branch, "branch", "", "the branch of the working copy: the issue's own, or a task's")
	command.Flags().StringVar(&base, "base", "", "the branch the merge this next change starts from went into")
	command.Flags().StringVar(&mergedHead, "merged-head", "", "the final head of that merge's pull request")
	return command
}

// startWorkingCopy starts the session's own working copy dir of the issue's own branch, branch,
// for a next change (workspace.StartAtBranch), or the issue's own workspace for a role of the
// release before (workspace.ProvisionShared), and prints what the start did. Its commands share
// one slow-command budget, as one step of a role's turn. A refusal goes out in the start's own
// words, which name the jj command out of it.
func startWorkingCopy(ctx context.Context, stdout io.Writer, ws workspaceProcess, jj, dir, branch, base, mergedHead string) error {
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

<<<<<<< A
// makeSessionCopy makes agent's own working copy of branch, the issue's own branch or a task's,
// beside the issue's workspace dir, or brings the one there up to date (workspace.ProvisionTask),
// and answers its directory and whether it was made now. With no agent, the role is one a daemon
// of the release before launched, and the copy is the one every session of the issue shared
// (workspace.ProvisionShared): the shared copy <key>.<part> of a task's branch, and for the issue's
// own branch the issue's workspace, checked out whole where this release provisioned it with no
// file; it was made now where its files were written now. The lock waits and the commands before
// the checkout share one slow-command budget; the checkout gets workspace.CheckoutTimeout, since a
// whole checkout outlives that budget.
func makeSessionCopy(cmd *cobra.Command, ws workspaceProcess, jj, dir, branch string, agent legionclaim.Agent) (string, bool, error) {
	target := ""
	if agent != "" {
		var err error
		if target, err = workspace.CopyDir(dir, branch, agent); err != nil {
			return "", false, fmt.Errorf("the working copy of %s: %w", branch, err)
		}
=======
// makeTaskWorkingCopy makes the working copy of a task's own branch beside the issue's, or brings
// the one there up to date (workspace.ProvisionTask), prints its directory, and starts the build
// of its CodeGraph index, which a role queries in place of reading the tree. The issue's own
// branch is the issue's own working copy, which the role's launch made, so it is printed and
// nothing runs. The lock waits and the commands before the checkout share one slow-command budget;
// the checkout gets workspace.CheckoutTimeout, since a whole checkout outlives that budget.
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
>>>>>>> A-target
	}
	git, ok := lookpath.On(ws.getenv("PATH"), "git")
	if !ok {
		return "", false, fmt.Errorf("git is not on PATH (%s), and the working copy of %s is made with git", ws.getenv("PATH"), branch)
	}
	budget := programbound.Of(&commandBudget)
	bounded, cancel := context.WithTimeout(cmd.Context(), budget)
	defer cancel()
	run := ws.runner(budget, map[string]string{"git": git, "jj": jj})
	log := func(line string) { fmt.Fprintln(cmd.ErrOrStderr(), line) }
	var own workspace.Workspace
	var made bool
	if agent == "" {
		var err error
		if own, made, err = workspace.ProvisionShared(bounded, cmd.Context(), run, dir, branch, log); err != nil {
			return "", false, fmt.Errorf("make the working copy of %s: %w", branch, err)
		}
	} else {
		_, missing := os.Lstat(target)
		var err error
		if own, err = workspace.ProvisionTask(bounded, cmd.Context(), run, dir, branch, agent, log); err != nil {
			return "", false, fmt.Errorf("make the working copy of %s: %w", branch, err)
		}
		made = missing != nil
	}
<<<<<<< A
=======
<<<<<<< A
	return own.Dir, made, nil
}

// warmSessionCopy starts the build of the CodeGraph index of the working copy dir, which a role
// queries in place of reading the tree. The build runs detached (`legion worker-shim host
// warm-codegraph-run`), with its log in the role's TMPDIR, so the role waits on no index: a build
// that cannot start is said on stderr and the working copy stands, since a role with no index
// reads the source instead.
func warmSessionCopy(cmd *cobra.Command, ws workspaceProcess, dir string) {
	if err := startTheCodegraphBuild(dir, ws.tempDir()); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), dir, err)
=======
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
>>>>>>> A-target
	if err := startTheCodegraphBuild(paneuser.WarmCodegraphRequest{Dir: task.Dir, LogDir: ws.tempDir()}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s: the CodeGraph index of %s is not built: %v\n", cmd.CommandPath(), task.Dir, err)
>>>>>>> A-target
	}
}
