// Package clicmd holds the CLI command primitives that cmd/legion and
// internal/app/admincmd share: the exit-code and usage-error types, the
// argument validators, the RunE adapter, and the flag-error formatter.
package clicmd

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/programbound"
)

// DefaultConfigPath is the default --config value every command that reads legion.yaml uses.
const DefaultConfigPath = "./legion.yaml"

// UnknownCount is what a report prints for a count it could not read. A read that failed and a
// selection of no issue both print it, so neither reads as a population of zeros.
const UnknownCount = "UNKNOWN"

// ExitCode is a command's exit status as an error: runs and the legiond Main recover it.
type ExitCode int

func (c ExitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

// UsageError wraps an error that is a bad invocation of a command.
type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

// ConfigOnly refuses a positional argument: the configuration is named only by --config.
func ConfigOnly(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return UsageError{fmt.Errorf("unexpected argument %q; name the configuration with --config <file>", args[0])}
	}
	return nil
}

// NoArguments refuses any word: the command takes its flags alone.
func NoArguments(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return UsageError{fmt.Errorf("unexpected argument %q", args[0])}
	}
	return nil
}

// Action is a command's body once cobra has read its flags.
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

// Refuse prints a usage error of cmd, as one line naming the command and one naming its help,
// and answers 2, the status of a usage error.
func Refuse(cmd *cobra.Command, format string, a ...any) int {
	path := cmd.CommandPath()
	fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\nRun '%s --help' for usage.\n", path, fmt.Sprintf(format, a...), path)
	return 2
}

// RequestTimeout bounds a CLI read of a daemon's HTTP API.
var RequestTimeout = 60 * time.Second

func init() {
	programbound.Register(&RequestTimeout)
}

// ProcessEnvironment reads the current process's environment variables as a map.
func ProcessEnvironment() map[string]string {
	return EnvironmentOf(os.Environ())
}

// EnvironmentOf is environ by name, the last entry for a name winning as exec reads it.
func EnvironmentOf(environ []string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	return env
}
