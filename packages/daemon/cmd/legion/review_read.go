package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func newReviewReadCommand(stdout io.Writer, ws workspaceProcess) *cobra.Command {
	read := func(cmd *cobra.Command, args []string) error {
		git := ws.getenv("LEGION_REVIEW_GIT")
		if !filepath.IsAbs(git) || isScript(git) {
			return fmt.Errorf("review launch did not supply a compiled Git executable")
		}
		dir, err := os.Getwd()
		if err != nil {
			return err
		}
		head := ws.getenv("LEGION_REVIEW_HEAD")
		var data []byte
		if cmd.Name() == "file" {
			data, err = workspace.ReadReviewFile(cmd.Context(), git, dir, head, args[0])
		} else {
			var previous string
			if len(args) != 0 {
				previous = args[0]
			}
			data, err = workspace.ReadReviewPullDiff(cmd.Context(), git, dir, ws.getenv("LEGION_REVIEW_BASE"), head, previous)
		}
		if err != nil {
			return err
		}
		_, err = stdout.Write(data)
		return err
	}
	return group(&cobra.Command{Use: "review-read", Short: "Read evidence from the recorded pull request commit"},
		&cobra.Command{Use: "file <path>", Short: "Read the verified file at the review launch head", Args: cobra.ExactArgs(1), RunE: read},
		&cobra.Command{Use: "diff [previous-head]", Short: "Read the verified diff at the review launch head", Args: cobra.MaximumNArgs(1), RunE: read},
	)
}
