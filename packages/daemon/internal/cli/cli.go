// Package cli defines the Cobra command behavior shared by Legion and its harness.
package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"
)

// Execute runs root and returns the command's exit status. The caller configures
// root to silence Cobra's own error and usage output.
func Execute(ctx context.Context, root *cobra.Command, args []string) int {
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(ctx)
	var code ExitCode
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		return Refuse(cmd, "%v", usage.error)
	}
	fmt.Fprintf(root.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
	return 1
}

// ExitCode ends a command with that status, once the command has printed what it had to say.
type ExitCode int

func (c ExitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// UsageError marks a command the CLI cannot run as written, such as one with
// an unknown flag or command name. Execute prints it through Refuse and exits 2.
func UsageError(err error) error { return usageError{err} }

// Refuse prints a usage error of cmd, as one line naming the command and one naming its help,
// and returns 2, the status of a usage error.
func Refuse(cmd *cobra.Command, format string, a ...any) int {
	path := cmd.CommandPath()
	fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\nRun '%s --help' for usage.\n", path, fmt.Sprintf(format, a...), path)
	return 2
}

// Action is a command's body once Cobra has read its flags: it runs on the words left and
// answers the command's exit status, having printed whatever it reports.
type Action func(ctx context.Context, args []string) int

// Runs is the RunE of a command whose body is do.
func Runs(do Action) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if code := do(cmd.Context(), args); code != 0 {
			return ExitCode(code)
		}
		return nil
	}
}

// Group makes cmd take a child command. With no name it prints usage on stderr
// and exits 2; an unknown name is a usage error with suggestions. Without
// these handlers Cobra can print help and exit 0 instead.
func Group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	WordFirst(cmd)
	// Cobra sets this default when it looks up a name itself, not when
	// commandNamed calls SuggestionsFor directly.
	cmd.SuggestionsMinimumDistance = 2
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
		return ExitCode(2)
	}
	cmd.AddCommand(children...)
	return cmd
}

// WordFirst refuses an unknown command name before a flag that follows it.
// Cobra parses flags before validating arguments, so `legion launcher role-inix
// --generation 1` would otherwise report an unknown flag, not the mistyped
// command. All other flag errors in cmd or a child that inherits the handler
// are also usage errors.
func WordFirst(cmd *cobra.Command) {
	cmd.Args = commandNamed
	cmd.SetFlagErrorFunc(func(failed *cobra.Command, err error) error {
		if words := failed.Flags().Args(); failed == cmd && len(words) > 0 {
			return commandNamed(failed, words)
		}
		return UsageError(err)
	})
}

// commandNamed refuses a word that names none of cmd's commands, suggesting the ones it may have
// meant as Cobra does: "Did you mean this?", then one name a line.
func commandNamed(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	err := fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
	if names := cmd.SuggestionsFor(args[0]); len(names) > 0 {
		err = fmt.Errorf("%w\n\nDid you mean this?\n\t%s", err, strings.Join(names, "\n\t"))
	}
	return UsageError(err)
}

// NoArguments refuses any word: the command takes its flags alone.
func NoArguments(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return UsageError(fmt.Errorf("unexpected argument %q", args[0]))
	}
	return nil
}

// NewHelpCommand implements `legion help [command]`. Cobra's lookup can return
// the nearest command with an Args validator and leave the unmatched words
// unconsumed. Reject those words so `legion help nope` does not print root
// help and exit 0.
func NewHelpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Long:  "Help provides help for any command in the application.\nSimply type legion help [path to command] for full details.",
		Args: func(cmd *cobra.Command, args []string) error {
			if target, rest, err := cmd.Root().Find(args); err != nil || target == nil || len(rest) > 0 {
				return UsageError(fmt.Errorf("unknown help topic %q", strings.Join(args, " ")))
			}
			return nil
		},
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
			target, _, err := cmd.Root().Find(args)
			if err != nil || target == nil {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			var names []cobra.Completion
			for _, child := range target.Commands() {
				if child.IsAvailableCommand() && strings.HasPrefix(child.Name(), toComplete) {
					names = append(names, cobra.CompletionWithDesc(child.Name(), child.Short))
				}
			}
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			target, _, _ := cmd.Root().Find(args)
			target.InitDefaultHelpFlag()
			return target.Help()
		},
	}
}
