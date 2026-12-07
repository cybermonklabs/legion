// Command intake-receiver is webhook intake's public receiver, envoy-intake-receiver
// (internal/intake/receiver): it checks each GitHub and Slack delivery's signature, stores the
// delivery in ENVOY_INTAKE_DELIVERIES and answers. It reads a closed list of settings
// (receiver.Settings) and refuses to start, naming the setting, beside a setting of another Envoy
// or Dispatch program, a GitHub credential or a private-name term list.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"text/tabwriter"

	"github.com/sjawhar/envoy/internal/intake/receiver"
)

// name is the binary's name, as its image holds it.
const name = "envoy-intake-receiver"

// errNotBuilt is the receiver's start until it is built.
var errNotBuilt = errors.New("the receiver is not built")

func main() {
	os.Exit(run(os.Args[1:], os.Environ(), os.Stdout, os.Stderr))
}

// run is the command: it prints its usage on --help, reads its settings from environ and refuses
// a start they refuse, naming the setting, and answers the process's exit code.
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
	if _, err := receiver.ReadSettings(environ); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", name, err)
		return 2
	}
	fmt.Fprintf(stderr, "%s: %v\n", name, errNotBuilt)
	return 1
}

// usage writes the command's usage, with each setting it reads.
func usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s\n\nWebhook intake's public receiver: it checks each GitHub and Slack delivery's signature,\nstores the delivery and answers. It reads these settings and refuses to start beside any other\nsetting of an Envoy or Dispatch program, a GitHub credential or a private-name term list:\n\n", name)
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, setting := range receiver.Settings() {
		fmt.Fprintf(table, "  %s\t%s\n", setting.Name, setting.Description)
	}
	_ = table.Flush()
}
