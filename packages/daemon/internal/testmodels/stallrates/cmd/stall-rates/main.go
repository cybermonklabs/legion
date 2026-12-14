// Command stall-rates captures and checks the rates the stall-notice model's bounds rest on
// (tests/models/stall-notice/README.md, "Rates the bounds rest on"). It reads GitHub and Dispatch
// only. From the repository:
//
//	go -C packages/daemon run ./internal/testmodels/stallrates/cmd/stall-rates MODE ...
//
//	capture [--data DIR]                write DIR's captures from GitHub and Dispatch
//	heads OUTDIR [control PR ...]       count the cohort's head pushes into OUTDIR/per_pr.tsv
//	check [--data DIR] [--expected F]   compare DIR's measurements with F
//	summary [--data DIR]                print DIR's measurements
//	readme [--stdin] [--readme F]       check the README's Result cells against the committed captures
//
// DIR defaults to tests/models/stall-notice/rates, F to its expected.json and the README to the
// model's, each found from the working directory upward. GH_BIN names the gh to call when it is not
// the gh on PATH.
package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/testmodels/stallrates"
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

const usage = "usage: stall-rates capture|check|summary [--data DIR] [--expected FILE] | heads OUTDIR [control PR ...] | readme [--stdin] [--readme FILE]"

// errUsage is a command line stall-rates does not take; it exits 2.
var errUsage = errors.New(usage)

// errFlags is a command line the flag package refused and has said why; it exits 2.
var errFlags = errors.New("refused flags")

// errUnknownRows is a head-push read that left a pull request of the cohort UNKNOWN, which its
// report has printed; it exits 1.
var errUnknownRows = errors.New("a pull request of the cohort is UNKNOWN")

func execute(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := errUsage
	if len(args) > 0 {
		switch mode, rest := args[0], args[1:]; mode {
		case "heads":
			err = heads(rest, stdout)
		case "capture", "check", "summary":
			err = measure(mode, rest, stdout, stderr)
		case "readme":
			err = readme(rest, stdin, stdout, stderr)
		}
	}
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errFlags):
		return 2
	case errors.Is(err, errUsage):
		fmt.Fprintln(stderr, err)
		return 2
	case !errors.Is(err, errUnknownRows):
		fmt.Fprintln(stderr, err)
	}
	return 1
}

func heads(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errUsage
	}
	controls := make([]int, 0, len(args)-1)
	for _, arg := range args[1:] {
		n, err := strconv.Atoi(arg)
		if err != nil {
			return fmt.Errorf("%w: control %q is no pull request number", errUsage, arg)
		}
		controls = append(controls, n)
	}
	ok, err := stallrates.HeadPushes(args[0], controls, cmp.Or(os.Getenv("GH_BIN"), "gh"), stdout)
	if err == nil && !ok {
		return errUnknownRows
	}
	return err
}

func measure(mode string, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("stall-rates "+mode, flag.ContinueOnError)
	flags.SetOutput(stderr)
	data := flags.String("data", "", "directory of the captures (default: the committed tests/models/stall-notice/rates)")
	expected := flags.String("expected", "", "expected measurements (default: the committed expected.json)")
	if err := flags.Parse(args); err != nil {
		return errFlags
	}
	if flags.NArg() > 0 {
		return errUsage
	}
	committed, err := committedRates()
	if err != nil {
		return err
	}
	directory := cmp.Or(*data, committed)
	switch mode {
	case "capture":
		return stallrates.Capture(directory, cmp.Or(os.Getenv("GH_BIN"), "gh"), stdout)
	case "check":
		if _, err := stallrates.Check(directory, cmp.Or(*expected, filepath.Join(committed, "expected.json"))); err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, "rates: all fixed-window measurements match expected.json")
		return err
	}
	summary, err := stallrates.Summarize(directory)
	if err != nil {
		return err
	}
	text, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "%s\n", text)
	return err
}

// readme checks every number of the README's rates table's Result cells against a fresh summary
// of the committed captures, not expected.json or a second copy of the printed numbers.
func readme(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("stall-rates readme", flag.ContinueOnError)
	flags.SetOutput(stderr)
	fromStdin := flags.Bool("stdin", false, "check README text supplied on stdin")
	path := flags.String("readme", "", "the README to check (default: the model's README.md)")
	if err := flags.Parse(args); err != nil {
		return errFlags
	}
	if flags.NArg() > 0 {
		return errUsage
	}
	committed, err := committedRates()
	if err != nil {
		return err
	}
	var text []byte
	if *fromStdin {
		text, err = io.ReadAll(stdin)
	} else {
		text, err = os.ReadFile(cmp.Or(*path, filepath.Join(filepath.Dir(committed), "README.md")))
	}
	if err != nil {
		return err
	}
	summary, err := stallrates.Summarize(committed)
	if err != nil {
		return err
	}
	count, err := stallrates.CheckReadme(string(text), summary)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "README rates: all %d Result cells match the measured values\n", count)
	return err
}

// committedRates is the committed tests/models/stall-notice/rates, found from the working directory
// upward.
func committedRates() (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		rates := filepath.Join(directory, "tests", "models", "stall-notice", "rates")
		if info, err := os.Stat(rates); err == nil && info.IsDir() {
			return rates, nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", errors.New("stall-rates: no tests/models/stall-notice/rates at or above the working directory")
		}
		directory = parent
	}
}
