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

const DefaultConfigPath = "./legion.yaml"

const UnknownCount = "UNKNOWN"

const (
	ControllerShort         = "start the operator's controller, the interactive Oh My Pi session an operator talks to"
	ControllerStartShort    = "start the operator's controller from controller.yaml"
	ProbeBootShort          = "run a Kubernetes daemon's cluster check and worker image probe from legion.yaml, with no workflow, and exit"
	MergeHistoryReportShort = "count a project's recorded issues by what the record shows of each merge (ANSWERED, PARTIAL or NONE), reading the database only"
)

type ExitCode int

func (c ExitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

func ConfigOnly(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return UsageError{fmt.Errorf("unexpected argument %q; name the configuration with --config <file>", args[0])}
	}
	return nil
}

func NoArguments(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return UsageError{fmt.Errorf("unexpected argument %q", args[0])}
	}
	return nil
}

type Action func(ctx context.Context, args []string) int

func Runs(do Action) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if code := do(cmd.Context(), args); code != 0 {
			return ExitCode(code)
		}
		return nil
	}
}

func Refuse(cmd *cobra.Command, format string, a ...any) int {
	path := cmd.CommandPath()
	_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\nRun '%s --help' for usage.\n", path, fmt.Sprintf(format, a...), path)
	return 2
}

var RequestTimeout = 60 * time.Second

func init() {
	programbound.Register(&RequestTimeout)
}

func ProcessEnvironment() map[string]string {
	return EnvironmentOf(os.Environ())
}

func EnvironmentOf(environ []string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	return env
}
