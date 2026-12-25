package clicmd

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// Group is cmd as a command that holds children: a word naming none of them is a usage error with
// cobra's suggestions (WordFirst), and the group with no word prints its usage on stderr and exits
// 2. cobra would answer both with the group's help and exit 0, and its suggestions read
// SuggestionsMinimumDistance only where cobra itself looks a word up.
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

// WordFirst makes cmd, whose words are its commands' names alone, refuse a word that names none of
// them (commandNamed), even when a flag that is not cmd's follows the word: cobra reads cmd's flags
// before its words, and `legion workspace-init init --issue X` or `legion launcher role-inix
// --generation 1` would otherwise be refused for the flag. Every other flag error of cmd, and of
// each command under it that sets none of its own, is a usage error.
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
