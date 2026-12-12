package clicmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// Group is a command that requires one of its children.
func Group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	WordFirst(cmd)
	cmd.SuggestionsMinimumDistance = 2
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		_, _ = fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
		return ExitCode(2)
	}
	cmd.AddCommand(children...)
	return cmd
}

// WordFirst refuses an unknown command before reading its flags.
func WordFirst(cmd *cobra.Command) {
	cmd.Args = commandNamed
	cmd.SetFlagErrorFunc(func(failed *cobra.Command, err error) error {
		if words := failed.Flags().Args(); failed == cmd && len(words) > 0 {
			return commandNamed(failed, words)
		}
		return UsageError{Err: err}
	})
}

func commandNamed(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	err := fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
	if names := cmd.SuggestionsFor(args[0]); len(names) > 0 {
		err = fmt.Errorf("%w\n\nDid you mean this?\n\t%s", err, strings.Join(names, "\n\t"))
	}
	return UsageError{Err: err}
}
