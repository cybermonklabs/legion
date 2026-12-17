// Command dispatch-gauge-test serves cf-gauge, the Cloud SQL gauge's captured-response check.
//
//	dispatch-gauge-test --mode mutants --root <checkout> --output <dir>
//	dispatch-gauge-test --mode scrub --capture <raw capture> --output <dir> --replace <private>=<placeholder> ...
//
// mutants writes the five wrong decoders of internal/dispatch/dbgauge/cloudsql.go outside the
// checkout, each a checked substitution with its go test -overlay file, and identities.json, which
// names each one's overlay, the test that must fail on it and the phrase its failure must print.
//
// scrub copies a capture that `envoy-dispatch database-gauge --capture` wrote into one that may be
// committed: it replaces each --replace value, the Cloud SQL Admin API instance's own identifiers
// and Cloud Monitoring's page tokens with placeholders, changes no other byte, and refuses to
// write when a replaced value is still there afterwards.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stderr))
}

// replacements is the repeatable --replace flag.
type replacements [][2]string

func (r *replacements) String() string { return fmt.Sprint(len(*r)) }

func (r *replacements) Set(value string) error {
	private, placeholder, ok := strings.Cut(value, "=")
	if !ok || private == "" || placeholder == "" {
		return errors.New("want <private>=<placeholder>")
	}
	*r = append(*r, [2]string{private, placeholder})
	return nil
}

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-gauge-test", flag.ContinueOnError)
	flags.SetOutput(stderr)
	mode := flags.String("mode", "", "mutants or scrub")
	root := flags.String("root", "", "mutants: the checkout root")
	capture := flags.String("capture", "", "scrub: the raw capture directory")
	output := flags.String("output", "", "the directory to write, absent or empty")
	var replace replacements
	flags.Var(&replace, "replace", "scrub: a private value and its placeholder, <private>=<placeholder>; repeat for each")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	usage := func(text string) int {
		_, _ = fmt.Fprintln(stderr, text)
		return 2
	}
	if flags.NArg() != 0 || *output == "" {
		return usage("--output is required, with no positional arguments")
	}
	var err error
	switch *mode {
	case "mutants":
		if *root == "" {
			return usage("mutants requires --root")
		}
		err = writeMutants(*root, *output)
	case "scrub":
		if *capture == "" || len(replace) == 0 {
			return usage("scrub requires --capture and at least one --replace")
		}
		err = scrub(*capture, *output, replace)
	default:
		return usage("--mode must be mutants or scrub")
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}
