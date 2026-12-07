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

// readReviewLaunch reads the launch variables a read needs, base for a diff alone, and refuses one
// that is unset or malformed, naming it and what the launch sets it to.
func readReviewLaunch(ws workspaceProcess, diff bool) (reviewLaunch, error) {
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
	case diff && !reviewround.IsHead(launch.base):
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
	return fmt.Errorf("%s %s; a Legion reviewer launch sets it to %s. Run review-read in the reviewer's launch environment; if it fails there, report the failed read to the architect and end the round without a verdict", name, state, want)
}

func newReviewReadCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	read := func(cmd *cobra.Command, args []string) error {
		diff := cmd.Name() == "diff"
		launch, err := readReviewLaunch(ws, diff)
		if err != nil {
			return err
		}
		if !diff {
			data, err := workspace.ReadReviewFile(cmd.Context(), procgroup.NoReaper, launch.git, launch.workspace, launch.head, args[0])
			if err != nil {
				return fmt.Errorf("read %s at the recorded head %s in %s=%s: %w", args[0], launch.head, reviewWorkspaceEnv, launch.workspace, err)
			}
			_, err = stdout.Write(data)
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
	}
	return group(&cobra.Command{Use: "review-read", Short: "Read evidence from the recorded pull request commit"},
		&cobra.Command{Use: "file <path>", Short: "Read the verified file at the review launch head", Args: cobra.ExactArgs(1), RunE: read},
		&cobra.Command{Use: "diff [previous-head]", Short: "Read the verified diff at the review launch head; stderr says whether it is incremental", Args: cobra.MaximumNArgs(1), RunE: read},
	)
}
