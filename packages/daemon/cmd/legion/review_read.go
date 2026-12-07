package main

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// reviewWorkspaceEnv names the issue workspace a review reads, in tmux and in a pod alike: the
// reviewer's tools run from a directory of their own, not from the workspace.
const reviewWorkspaceEnv = "LEGION_WORKSPACE"

// reviewLaunch is what a review read takes from the reviewer's launch environment.
type reviewLaunch struct {
	workspace, head, base, git string
}

// readReviewLaunch reads the launch variables a read needs, the base tip only where base says the
// read takes it (a diff, or a read of the base), and refuses one that is unset or malformed, naming
// it and what the launch sets it to.
func readReviewLaunch(ws workspaceProcess, base bool) (reviewLaunch, error) {
	launch := reviewLaunch{
		workspace: ws.getenv(reviewWorkspaceEnv),
		head:      ws.getenv(workspace.ReviewHeadEnv),
		base:      ws.getenv(workspace.ReviewBaseEnv),
		git:       ws.getenv(workspace.ReviewGitExecEnv),
	}
	switch {
	case !filepath.IsAbs(launch.workspace):
		return reviewLaunch{}, reviewLaunchVariable(reviewWorkspaceEnv, launch.workspace, "the absolute path of the issue workspace")
	case !reviewround.IsHead(launch.head):
		return reviewLaunch{}, reviewLaunchVariable(workspace.ReviewHeadEnv, launch.head, "the full ID of the recorded pull request head")
	case base && !reviewround.IsHead(launch.base):
		return reviewLaunch{}, reviewLaunchVariable(workspace.ReviewBaseEnv, launch.base, "the full ID of the pull request's base tip")
	case !filepath.IsAbs(launch.git) || isScript(launch.git):
		return reviewLaunch{}, reviewLaunchVariable(workspace.ReviewGitExecEnv, launch.git, "the absolute path of a compiled Git executable")
	}
	return launch, nil
}

func reviewLaunchVariable(name, value, want string) error {
	state := "is not set"
	if value != "" {
		state = fmt.Sprintf("is %q", value)
	}
	return fmt.Errorf("%s %s; a Legion reviewer launch sets it to %s. Run review-read in the reviewer's launch environment; if it fails there, report the failed read to the architect and end the turn without a verdict", name, state, want)
}

// commit is the commit a file read or a listing reads, the base tip with atBase and else the
// recorded head, and how its refusal names that commit.
func (launch reviewLaunch) commit(atBase bool) (id, named string) {
	if atBase {
		return launch.base, "the base tip " + launch.base
	}
	return launch.head, "the recorded head " + launch.head
}

func newReviewReadCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	var fileAtBase, listAtBase bool
	file := &cobra.Command{Use: "file <path>", Short: "Read the verified file at the review launch head, or at its base tip with --base", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			launch, err := readReviewLaunch(ws, fileAtBase)
			if err != nil {
				return err
			}
			commit, named := launch.commit(fileAtBase)
			data, err := workspace.ReadReviewFile(cmd.Context(), procgroup.NoReaper, launch.git, launch.workspace, commit, args[0])
			if err != nil {
				return fmt.Errorf("read %s at %s in %s=%s: %w", args[0], named, reviewWorkspaceEnv, launch.workspace, err)
			}
			_, err = stdout.Write(data)
			return err
		}}
	file.Flags().BoolVar(&fileAtBase, "base", false, "read the file at the pull request's base tip ("+workspace.ReviewBaseEnv+"), not at the recorded head")
	list := &cobra.Command{Use: "ls", Short: "List the paths of the verified tree at the review launch head, or at its base tip with --base, one a line", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			launch, err := readReviewLaunch(ws, listAtBase)
			if err != nil {
				return err
			}
			commit, named := launch.commit(listAtBase)
			paths, err := workspace.ReadReviewPaths(cmd.Context(), procgroup.NoReaper, launch.git, launch.workspace, commit)
			if err != nil {
				return fmt.Errorf("list the paths at %s in %s=%s: %w", named, reviewWorkspaceEnv, launch.workspace, err)
			}
			_, err = stdout.Write(paths)
			return err
		}}
	list.Flags().BoolVar(&listAtBase, "base", false, "list the paths at the pull request's base tip ("+workspace.ReviewBaseEnv+"), not at the recorded head")
	diff := &cobra.Command{Use: "diff [previous-head]", Short: "Read the verified diff at the review launch head; stderr says whether it is incremental", Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			launch, err := readReviewLaunch(ws, true)
			if err != nil {
				return err
			}
			var previous string
			if len(args) != 0 {
				previous = args[0]
			}
			review, err := workspace.ReadReviewPullDiff(cmd.Context(), procgroup.NoReaper, launch.git, launch.workspace, launch.base, launch.head, previous)
			if err != nil {
				return fmt.Errorf("diff the recorded head %s in %s=%s: %w", launch.head, reviewWorkspaceEnv, launch.workspace, err)
			}
			// The choice goes to stderr, so stdout is the patch alone.
			fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", cmd.CommandPath(), review.Decision())
			_, err = stdout.Write(review.Patch)
			return err
		}}
	return group(&cobra.Command{Use: "review-read", Short: "Read evidence from the recorded pull request commit"}, file, diff, list)
}
