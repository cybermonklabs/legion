// Command intake-processor is webhook intake's private processor, envoy-intake-processor
// (internal/intake/processor): it processes each stored delivery to its end, runs the CI fold,
// answers reads, reconciles heads and sweeps each hook on its hook list. It reads the settings
// processor.Settings lists.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/intake/processor"
)

// name is the binary's name, as its image holds it.
const name = "envoy-intake-processor"

// errNotBuilt is the processor's start until it is built.
var errNotBuilt = errors.New("the processor is not built")

func main() {
	os.Exit(run(os.Args[1:], os.Environ(), os.Stdout, os.Stderr))
}

// run is the command: it prints its usage on --help, reads its settings from environ, and
// answers the process's exit code.
func run(args, environ []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(flags.Output()) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			usage(stdout)
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", name, flags.Arg(0))
		return 2
	}
	if _, err := processor.ReadSettings(environ); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	fmt.Fprintf(stderr, "%s: %v\n", name, errNotBuilt)
	return 1
}

// usage writes the command's usage, with each setting it reads.
func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nWebhook intake's private processor: it processes each stored delivery to its end, runs the\nCI fold, answers reads, reconciles heads and sweeps each hook on its hook list. It reads these\nsettings:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, setting := range processor.Settings() {
		fmt.Fprintf(table, "  %s\t%s\n", setting.Name, setting.Description)
	}
	_ = table.Flush()
}
