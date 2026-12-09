// Command legion-sim simulates a recorded window of a Legion project's work under admission,
// merge and priority rules picked by name (internal/sim): a dev tool of its own, which the legion
// CLI neither holds nor imports, with all of its state in memory. Its commands include `rules`,
// which lists the rules a caller can pick, `build`, which turns a raw directory into a
// compressed window file of the format window.Format names, and `run`, which runs one window
// file under one rule of each kind.
// Its command line keeps the rules cmd/legion's does, which packages/envoy/clitest checks: help
// on every command, a usage error that names the word it refuses and exits 2, flags read after a
// positional, and completion for each shell. The helpers below that keep them follow cmd/legion's
// cli.go, which this command, a program of its own, cannot import.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim"
	// The merge rules github-queue and merge-window register themselves in sim.Rules, which
	// this command lists and a run picks from.
	_ "github.com/sjawhar/legion/daemon/internal/sim/queue"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
	"github.com/spf13/cobra"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, sim.Rules))
}

// heapLimit is the heap at which legion-sim's garbage collector runs, where the caller set no
// pace or limit of its own.
const heapLimit = 1536 << 20

// collectAtLimit turns off the garbage collector's own pace and has it collect only when the
// heap reaches heapLimit, unless the caller named a pace or a limit in GOGC or GOMEMLIMIT. A
// run reads a window of some 300 MB that it keeps to its end and makes about 1 GB more in all,
// so each collection at Go's pace marks the whole window again for little it frees: 0.4 to
// 0.5 s of a run of one seed of a four-day window on one core. Under the limit such a run
// collects once at most, and its process holds about 1.0 to 1.4 GB, under a fifth of the 8 GiB
// of the build Job that times it; a run of many seeds, or of a larger window, collects at the
// limit as often as its heap needs. Only `run` sets it: a collection or a build holds more than
// the limit live, where a collector held to it would run without end, and `forecast` runs many
// seeds at once.
func collectAtLimit() {
	if os.Getenv("GOGC") != "" || os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	debug.SetGCPercent(-1)
	debug.SetMemoryLimit(heapLimit)
}

// run is `legion-sim` on args, the words after its name, listing rules: its exit status what the
// command answered. A usage error, cobra's or a command's own, exits 2 and names the command and
// the help that says how to call it.
func run(args []string, stdout, stderr io.Writer, rules *sim.Registry) int {
	root := newRoot(stdout, stderr, rules)
	root.SetArgs(args)
	cmd, err := root.ExecuteC()
	var code exitCode
	var usage usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &code):
		return int(code)
	case errors.As(err, &usage):
		return refuse(cmd, "%v", usage.error)
	}
	fmt.Fprintf(root.ErrOrStderr(), "%s: %v\n", cmd.CommandPath(), err)
	return 1
}

// newRoot is `legion-sim`'s command line, each command writing to stdout and stderr and reading
// rules, the registry it lists. cobra prints help on stdout and nothing else: every error is
// run's to print, so a command that fails prints one line in one shape.
func newRoot(stdout, stderr io.Writer, rules *sim.Registry) *cobra.Command {
	root := group(&cobra.Command{
		Use:           "legion-sim",
		Short:         "Simulate a recorded window of a Legion project's work under admission, merge and priority rules picked by name",
		SilenceUsage:  true,
		SilenceErrors: true,
	},
		newRulesCommand(stdout, rules),
		newCollectCommand(stdout),
		newBuildCommand(stdout),
		newRunCommand(stdout, rules),
		newScoreCommand(stdout),
		newExpectCommand(stdout, rules),
		newFitCommand(stdout),
		newForecastCommand(stdout, rules),
	)
	root.SetOut(stdout)
	root.SetErr(stderr)
	// cobra's completion command runs nothing of its own, so a word naming none of its shells
	// would print its help and exit 0: it is a group like every other. Each shell's own NoArgs
	// returns a plain error, which exits 1: a word after a shell is a usage error, as after any
	// command that takes none.
	root.InitDefaultCompletionCmd()
	for _, command := range root.Commands() {
		if command.Name() == "completion" {
			group(command)
			for _, shell := range command.Commands() {
				shell.Args = noArguments
			}
		}
	}
	root.SetHelpCommand(newHelpCommand())
	return root
}

// newRulesCommand is `legion-sim rules`: each kind of rule on a line of its own, in sim.Kinds'
// order; under it, indented by two spaces, each rule of that kind rules holds, by name, as
// `<name>: <doc>`, or `(none)` when it holds none; and under each rule, indented by four, each
// parameter it takes, as `+<name>=<value>: <doc>`.
func newRulesCommand(stdout io.Writer, rules *sim.Registry) *cobra.Command {
	return &cobra.Command{
		Use:   "rules",
		Short: "list the rules a run can pick, by kind, each with the parameters it takes",
		Long: "List the rules a run can pick, by kind (admission, merge and priority), each with the parameters it takes.\n" +
			"A run names a rule by its name, then +<parameter>=<value> for each parameter it gives, as main+cap=150+p0bound=20.",
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			for _, kind := range sim.Kinds {
				fmt.Fprintln(stdout, kind)
				described := rules.Describe(kind)
				if len(described) == 0 {
					fmt.Fprintln(stdout, "  (none)")
				}
				for _, rule := range described {
					fmt.Fprintf(stdout, "  %s: %s\n", rule.Name, rule.Doc)
					for _, param := range rule.Params {
						fmt.Fprintf(stdout, "    +%s=<value>: %s\n", param.Name, param.Doc)
					}
				}
			}
			return nil
		},
	}
}

// newBuildCommand is `legion-sim build --raw <dir> [--removal-reasons <file>] --out <file>`: it
// reads a raw window directory into a gzip-compressed window file of the format window.Format
// names and prints its sha256 and size in bytes.
func newBuildCommand(stdout io.Writer) *cobra.Command {
	var rawDir, removalReasons, releaseRecord, releaseRecordSHA256, outPath string
	cmd := &cobra.Command{
		Use:   "build",
		Short: "build a compressed window input file from a raw directory",
		Long: fmt.Sprintf("Read a raw window directory, verify its manifest and build a single gzip-compressed\n"+
			"format-%d window file, printing its sha256 digest and size in bytes.", window.Format),
		Args: noArguments,
		RunE: func(*cobra.Command, []string) error {
			if rawDir == "" {
				return usageError{errors.New("--raw is required")}
			}
			if outPath == "" {
				return usageError{errors.New("--out is required")}
			}
			if (releaseRecord == "") != (releaseRecordSHA256 == "") {
				return usageError{errors.New("--release-record and --release-record-sha256 are required together")}
			}
			w, err := raw.Build(rawDir, raw.BuildOptions{RemovalReasonsPath: removalReasons,
				ReleaseRecordPath: releaseRecord, ReleaseRecordSHA256: releaseRecordSHA256})
			if err != nil {
				return err
			}
			sum, size, err := window.Write(outPath, w)
			if err != nil {
				return err
			}
			fmt.Fprintf(stdout, "sha256: %s\nsize: %d\n", sum, size)
			return nil
		},
	}
	cmd.Flags().StringVar(&rawDir, "raw", "", "path to the raw window directory")
	cmd.Flags().StringVar(&removalReasons, "removal-reasons", "", "optional JSON file of GraphQL merge queue removal reasons")
	cmd.Flags().StringVar(&releaseRecord, "release-record", "", "optional JSON release record with historical daemon spans")
	cmd.Flags().StringVar(&releaseRecordSHA256, "release-record-sha256", "", "required SHA-256 of --release-record, checked before decoding")
	cmd.Flags().StringVar(&outPath, "out", "", "path to write the gzip-compressed window file")
	return cmd
}

// newHelpCommand is `legion-sim help [command]`, cobra's own but for a topic it cannot find:
// cobra resolves every word under a command with an Args of its own to that command, so `help
// nope` would print the root's help and exit 0. Here a word that names no command is a usage
// error.
func newHelpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "help [command]",
		Short: "Help about any command",
		Long:  "Help provides help for any command in the application.\nSimply type legion-sim help [path to command] for full details.",
		Args: func(cmd *cobra.Command, args []string) error {
			if target, rest, err := cmd.Root().Find(args); err != nil || target == nil || len(rest) > 0 {
				return usageError{fmt.Errorf("unknown help topic %q", strings.Join(args, " "))}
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

// exitCode ends a command with that status, once the command has printed what it had to say.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

// usageError is a call the command line cannot run as written: a flag or a word it does not
// know, or a command it does not have. run prints it (refuse) and exits 2.
type usageError struct{ error }

func (e usageError) Unwrap() error { return e.error }

// refuse prints a usage error of cmd, as one line naming the command and one naming its help,
// and answers 2, the status of a usage error.
func refuse(cmd *cobra.Command, format string, a ...any) int {
	path := cmd.CommandPath()
	fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\nRun '%s --help' for usage.\n", path, fmt.Sprintf(format, a...), path)
	return 2
}

// holdsCommands is cmd as a command that holds children: a word naming none of them is a usage
// error with cobra's suggestions (commandNamed), and every flag error of cmd, and of each
// command under it that sets none of its own, is a usage error; a word that names no command,
// followed by a flag that is not cmd's, is refused for the word. cobra's suggestions read
// SuggestionsMinimumDistance only where cobra itself looks a word up.
func holdsCommands(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	cmd.Args = commandNamed
	cmd.SetFlagErrorFunc(func(failed *cobra.Command, err error) error {
		if words := failed.Flags().Args(); failed == cmd && len(words) > 0 {
			return commandNamed(failed, words)
		}
		return usageError{err}
	})
	cmd.SuggestionsMinimumDistance = 2
	cmd.AddCommand(children...)
	return cmd
}

// group is holdsCommands for a command that does nothing of its own: with no word it prints its
// usage on stderr and exits 2, where cobra would print its help and exit 0.
func group(cmd *cobra.Command, children ...*cobra.Command) *cobra.Command {
	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		fmt.Fprint(cmd.ErrOrStderr(), cmd.UsageString())
		return exitCode(2)
	}
	return holdsCommands(cmd, children...)
}

// commandNamed refuses a word that names none of cmd's commands, suggesting the ones it may have
// meant as cobra does: "Did you mean this?", then one name a line.
func commandNamed(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	err := fmt.Errorf("unknown command %q for %q", args[0], cmd.CommandPath())
	if names := cmd.SuggestionsFor(args[0]); len(names) > 0 {
		err = fmt.Errorf("%w\n\nDid you mean this?\n\t%s", err, strings.Join(names, "\n\t"))
	}
	return usageError{err}
}

// noArguments refuses any word: the command takes its flags alone.
func noArguments(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("unexpected argument %q", args[0])}
	}
	return nil
}
