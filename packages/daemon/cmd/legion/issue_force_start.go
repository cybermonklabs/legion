package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"

	legionclaim "github.com/sjawhar/legion/daemon/internal/claim" // main_test.go's `claim` helper holds the bare name
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/spf13/cobra"
)

func newIssueForceStartCommand(stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "force-start <KEY>",
		Short: "request an eligible new run outside capacity with your Dispatch force-start scope",
		Args:  exactWords(1, "one Dispatch issue key"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !legionclaim.IsIssueKey(args[0]) {
				return usageError{fmt.Errorf("%q is not a Dispatch issue key", args[0])}
			}
			child := exec.CommandContext(cmd.Context(), "dispatch", "force-start", "--issue", args[0])
			child.Stdin, child.Stdout, child.Stderr = os.Stdin, stdout, stderr
			procgroup.Configure(child)
			err := procgroup.Run(child, procgroup.NoReaper)
			if child.ProcessState != nil {
				if code := procgroup.ExitStatus(child.ProcessState); code != 0 {
					return exitCode(code)
				}
				return nil
			}
			return err
		},
	}
}
