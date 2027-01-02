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

// UnknownCount is what a report prints for a count it could not read. A read that failed and a
// selection of no issue both print it, so neither reads as a population of zeros.
const UnknownCount = "UNKNOWN"

// The help lines of the commands legiond runs and legion forwards to it, so that both binaries
// list each command in the same words.
const (
	ControllerShort       = "start the operator's controller or print the assembled controller role prompt"
	ControllerStartShort  = "start the operator's controller from controller.yaml"
	ControllerPromptShort = "print the controller's assembled role prompt"
	ControllerPromptLong  = "Print the assembled headless controller role prompt. Use --terminal for the operator's controller."
	ProbeBootShort        = "run a Kubernetes daemon's cluster check and worker image probe from legion.yaml, with no workflow, and exit"
)

// ControllerPromptFlags registers the selectors shown by both CLI binaries.
func ControllerPromptFlags(cmd *cobra.Command) (terminal *bool, repositoryRole *string) {
	terminal = cmd.Flags().Bool("terminal", false, "print the prompt for a controller started in a terminal")
	repositoryRole = cmd.Flags().String("repository-role", "", "path to a repository role file to include in the prompt")
	return terminal, repositoryRole
}

type ExitCode int

func (c ExitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

type UsageError struct{ Err error }

func (e UsageError) Error() string { return e.Err.Error() }
func (e UsageError) Unwrap() error { return e.Err }

// ConfigOnly refuses a word: the configuration is named only by --config, since a file given as
// an argument would otherwise be ignored while ./legion.yaml is read, and `legion config check`
// would vouch for the wrong file.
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

// RequestTimeout bounds a CLI read of a daemon's HTTP API: one budget for every read these
// commands make, rather than one per route, because a budget sized for a small body and a second
// sized for a large one drift apart and nobody re-sizes either as the fleet grows.
//
// Sixty seconds, from a measurement rather than from a failure. Read on 2026-11-12 from an issue
// pod of the INFRA deployment (the test handoff of dispatch://INFRA-2554): six reads of `GET
// /legion/v1/state` of that daemon, 2368 issues and 610 of them waiting, answered in 7.05 s,
// 7.06 s and 7.30 s to the first byte and 7.07 s, 7.08 s and 7.32 s for the whole 4.0 MB body.
// That is a dated reading of one deployment and no property of the daemon: the body grows with
// the issues a project holds, and the issue that reading came from adds a sentence to every
// waiting issue and an answer to every issue that is not working. A reader who needs another
// number re-sizes from that measurement rather than from a guess, and takes a reading of the
// deployment in hand.
//
// What it buys and what it costs, both halves, since the second is the price of the first. A
// daemon that is merely slow is read instead of given up on, which is the common case, and a
// command that cannot run at all is the worse failure. A daemon that accepts a connection and then
// hangs now keeps an operator waiting a minute, where five seconds used to end it; a daemon that
// is down refuses the connection and still fails at once, so the minute is the hung case alone.
// The refusal names the route, how long the read took and this budget (legion's get), so that
// minute reads as a budget passed rather than as a mystery. It is a variable so that a test can
// give it its own deadline (programbound): a stand-in daemon a loaded machine made slower than
// the minute would be given up on, and the row would read the refusal.
var RequestTimeout = 60 * time.Second

func init() {
	programbound.Register(&RequestTimeout)
}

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
