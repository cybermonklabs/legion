// Command dispatch-cycle-acceptance is cf-production's program.
//
//   - collect reads production's record of the first complete cycle of a named table: the daily ages,
//     the server's and the instance's lines, Cloud Monitoring's series, the write counts, the search
//     records, the idx_scan readings of the traffic window and, after it, the executed plans of
//     identified searches. Every private name it reads is a flag it requires.
//   - evaluate judges a record by every failing rule of the check's negative control and writes
//     verdict.json.
//   - alter writes the altered copies of a record that the negative control lists.
//   - probe runs the evaluation's controls against a server built from the head, in a builds Job.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run answers the process's exit: 0 for a passing evaluation or probe and a finished collect or
// alter, 1 for a failing one or an error, 2 for a usage error.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("dispatch-cycle-acceptance", flag.ContinueOnError)
	flags.SetOutput(stderr)
	mode := flags.String("mode", "", "collect, evaluate, probe or alter")
	record := flags.String("record", "", "evaluate: the record directory")
	deadline := flags.Duration("deadline", 0, "evaluate and collect: R4's deadline from the cycle's due time, such as 20h")
	verdictPath := flags.String("verdict", "", "evaluate: where to write the verdict (default <record>/verdict.json)")
	from := flags.String("from", "", "alter: the passing record")
	into := flags.String("into", "", "alter: an empty directory for the copies")
	output := flags.String("output", "", "collect: the record directory to write; probe: an empty evidence directory")
	collect := collectFlags(flags)
	probe := probeFlags(flags)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "dispatch-cycle-acceptance takes no positional arguments")
		return 2
	}
	collect.output, collect.deadline, probe.output = *output, *deadline, *output
	switch *mode {
	case "evaluate":
		if *record == "" || *deadline <= 0 {
			fmt.Fprintln(stderr, "evaluate requires --record and a positive --deadline")
			return 2
		}
		return runEvaluate(*record, *deadline, *verdictPath, stdout, stderr)
	case "alter":
		if *from == "" || *into == "" {
			fmt.Fprintln(stderr, "alter requires --from and --into")
			return 2
		}
		if err := alter(*from, *into); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		fmt.Fprintf(stdout, "wrote %d copies and %s under %s\n", len(alterations), fileCopies, *into)
		return 0
	case "collect":
		if err := collect.validate(); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if err := runCollect(ctx, *collect, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	case "probe":
		if err := probe.validate(); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		return runProbe(ctx, *probe, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "--mode must be collect, evaluate, probe or alter")
		return 2
	}
}

// runEvaluate evaluates the record in dir and writes its verdict.
func runEvaluate(dir string, deadline time.Duration, verdictPath string, stdout, stderr io.Writer) int {
	record, err := readRecord(dir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	verdict := evaluate(record, deadline)
	if verdictPath == "" {
		verdictPath = filepath.Join(dir, "verdict.json")
	}
	if err := writeJSON(verdictPath, verdict); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	if !verdict.Pass {
		for _, failure := range verdict.Failures {
			fmt.Fprintf(stdout, "FAIL %s: %s\n", failure.Rule, failure.Detail)
		}
		return 1
	}
	fmt.Fprintf(stdout, "PASS cf-production; verdict: %s\n", verdictPath)
	return 0
}
