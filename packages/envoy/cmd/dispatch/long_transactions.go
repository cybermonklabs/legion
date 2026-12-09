package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// longTransactions reads the transaction log without a database or any setting.
func longTransactions(_ context.Context, args []string, _ settingValues, stdout, stderr io.Writer) int {
	return readLongTransactions(args, os.Stdin, stdout, stderr)
}

// processList is the repeatable --process flag.
type processList []string

func (p *processList) String() string { return strings.Join(*p, ",") }

func (p *processList) Set(value string) error {
	if value == "" {
		return fmt.Errorf("a process is the source its records name, not empty")
	}
	*p = append(*p, value)
	return nil
}

// readLongTransactions judges the span --from to --to of the logs it is given (longtx.Judge) and
// prints every record in the span, each long transaction open in it, each coverage record and
// coverage gap, and the verdict, in text or as JSON. It exits 0 only when the span is proven:
// some process covered it, no gap, no long transaction and no coverage record. It exits 1 for any
// other reading, an empty log among them, and 2 for arguments or a log it cannot read.
func readLongTransactions(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("long-transactions", flag.ContinueOnError)
	flags.SetOutput(stderr)
	fromArg := flags.String("from", "", "start of the inclusive span, as RFC 3339")
	toArg := flags.String("to", "", "end of the inclusive span, as RFC 3339")
	source := flags.String("source", "", "the source a local log's records name; each file's own name, or stdin, when empty")
	format := flags.String("format", "text", "text or json")
	var processes processList
	flags.Var(&processes, "process", "a source known to have served in the span, from rollout or lifecycle evidence; repeatable")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-dispatch long-transactions --from <RFC 3339> --to <RFC 3339> [--source <name>] [--process <source>]... [--format text|json] [file ...]")
	}
	if err := flags.Parse(args); err != nil {
		return 2
	}
	from, fromErr := time.Parse(time.RFC3339Nano, *fromArg)
	to, toErr := time.Parse(time.RFC3339Nano, *toArg)
	if fromErr != nil || toErr != nil || to.Before(from) || (*format != "text" && *format != "json") {
		fmt.Fprintln(stderr, "long-transactions: --from and --to must be RFC 3339 times, with --from no later than --to, and --format text or json")
		flags.Usage()
		return 2
	}
	var logs []longtx.Log
	named := func(name string) string {
		if *source != "" {
			return *source
		}
		return name
	}
	if flags.NArg() == 0 {
		data, err := io.ReadAll(stdin)
		if err != nil {
			fmt.Fprintf(stderr, "long-transactions: stdin: %v\n", err)
			return 2
		}
		logs = append(logs, longtx.Log{Source: named("stdin"), Data: data})
	}
	for _, name := range flags.Args() {
		data, err := os.ReadFile(name)
		if err != nil {
			fmt.Fprintf(stderr, "long-transactions: %v\n", err)
			return 2
		}
		logs = append(logs, longtx.Log{Source: named(name), Data: data})
	}
	verdict, err := longtx.Judge(logs, from, to, processes)
	if err != nil {
		fmt.Fprintf(stderr, "long-transactions: %v\n", err)
		return 2
	}
	if *format == "json" {
		encoder := json.NewEncoder(stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(verdict); err != nil {
			fmt.Fprintf(stderr, "long-transactions: %v\n", err)
			return 2
		}
	} else {
		writeVerdict(stdout, verdict)
	}
	if !verdict.Pass {
		return 1
	}
	return 0
}

// stamp is a time as the command prints it.
func stamp(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// writeVerdict prints verdict as text: each record in the span, then each long transaction, each
// coverage record, each gap and each process, then the counts and the verdict.
func writeVerdict(w io.Writer, verdict longtx.Verdict) {
	for _, line := range verdict.Records {
		fmt.Fprintf(w, "%s %s %s process=%s", stamp(line.Time), line.Source, line.Kind, line.Process)
		switch line.Kind {
		case longtx.OpenLine:
			fmt.Fprintf(w, " tx=%s age_ms=%d earliest_start=%s path=%q", line.Tx, line.AgeMs, stamp(line.EarliestStart), line.Path)
		case longtx.EndLine:
			fmt.Fprintf(w, " tx=%s length_min_ms=%d length_ms=%d end=%s seen=%s closed=%t earliest_start=%s path=%q",
				line.Tx, line.LengthMinMs, line.LengthMs, line.End, line.Seen, line.Closed, stamp(line.EarliestStart), line.Path)
		case longtx.CoverageLine:
			fmt.Fprintf(w, " reason=%q from=%s tx=%s path=%q", line.Reason, stamp(line.From), line.Tx, line.Path)
		case longtx.CoveredLine, longtx.StoppedLine:
			fmt.Fprintf(w, " from=%s failures=%d unresolved=%d incomplete=%d", stamp(line.From), line.Failures, line.Unresolved, line.Incomplete)
		}
		fmt.Fprintln(w)
	}
	for _, tx := range verdict.Transactions {
		end := "no end record"
		if tx.Ended {
			end = fmt.Sprintf("ended %s length_min_ms=%d length_ms=%d end=%s", stamp(tx.Last), tx.LengthMinMs, tx.LengthMs, tx.End)
		}
		fmt.Fprintf(w, "long transaction %s %s tx=%s opened=%s age_ms=%d %s path=%q\n",
			tx.Source, tx.Process, tx.Tx, stamp(tx.Opened), tx.AgeMs, end, tx.Path)
	}
	for _, line := range verdict.Coverage {
		fmt.Fprintf(w, "coverage %s %s %s reason=%q from=%s tx=%s\n", line.Source, line.Process, stamp(line.Time), line.Reason, stamp(line.From), line.Tx)
	}
	for _, gap := range verdict.Gaps {
		fmt.Fprintf(w, "gap %s %s %s to %s: %s\n", gap.Source, gap.Process, stamp(gap.From), stamp(gap.To), gap.Reason)
	}
	for _, process := range verdict.Processes {
		fmt.Fprintf(w, "process %s %s started=%s stopped=%s covered=%d\n", process.Source, process.Process, stamp(process.Started), stamp(process.Stopped), process.Covered)
	}
	result := "FAIL"
	if verdict.Pass {
		result = "PASS"
	}
	fmt.Fprintf(w, "long-transactions: %s from %s to %s: %d records, %d long transactions, %d coverage records, %d gaps, %d processes, %d acknowledgements\n",
		result, verdict.From.UTC().Format(time.RFC3339Nano), verdict.To.UTC().Format(time.RFC3339Nano),
		len(verdict.Records), len(verdict.Transactions), len(verdict.Coverage), len(verdict.Gaps), len(verdict.Processes), verdict.Acknowledgements)
}
