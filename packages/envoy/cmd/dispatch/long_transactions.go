package main

import (
	"cmp"
	"context"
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
// the processes' coverage holds the whole span, no gap, no long transaction and no coverage
// record. It exits 1 for any other reading, an empty log among them, and 2 for arguments or a log
// it cannot read. Every file is opened before any log is read, so a missing one exits 2 at once.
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
	if flags.NArg() == 0 {
		logs = append(logs, longtx.Log{Source: cmp.Or(*source, "stdin"), Reader: stdin})
	}
	for _, name := range flags.Args() {
		file, err := os.Open(name)
		if err != nil {
			fmt.Fprintf(stderr, "long-transactions: %v\n", err)
			return 2
		}
		defer file.Close()
		logs = append(logs, longtx.Log{Source: cmp.Or(*source, name), Reader: file})
	}
	verdict, err := longtx.Judge(logs, from, to, processes)
	if err != nil {
		fmt.Fprintf(stderr, "long-transactions: %v\n", err)
		return 2
	}
	if *format == "json" {
		err = writeJSON(stdout, verdict)
	} else {
		err = writeText(stdout, func(w reportWriter) { writeVerdict(w, verdict) })
	}
	if err != nil {
		fmt.Fprintf(stderr, "long-transactions: write the report: %v\n", err)
		return 2
	}
	if !verdict.Pass {
		return 1
	}
	return 0
}

// writeVerdict prints verdict as text: each record in the span, then each long transaction, each
// coverage record, each gap and each process, then the counts and the verdict.
func writeVerdict(w reportWriter, verdict longtx.Verdict) {
	for _, line := range verdict.Records {
		w.printf("%s %s %s process=%s", longtx.Stamp(line.Time), line.Source, line.Kind, line.Process)
		switch line.Kind {
		case longtx.OpenLine:
			w.printf(" tx=%s age_ms=%d earliest_start=%s path=%q", line.Tx, line.AgeMs, longtx.Stamp(line.EarliestStart), line.Path)
		case longtx.EndLine:
			w.printf(" tx=%s length_min_ms=%d length_ms=%d end=%s seen=%s closed=%t earliest_start=%s path=%q",
				line.Tx, line.LengthMinMs, line.LengthMs, line.End, line.Seen, line.Closed, longtx.Stamp(line.EarliestStart), line.Path)
		case longtx.ShortLine:
			w.printf(" tx=%s bound_ms=%d state_change=%s xact_start=%s earliest_start=%s path=%q",
				line.Tx, line.BoundMs, line.StateChange, line.XactStart, longtx.Stamp(line.EarliestStart), line.Path)
		case longtx.CoverageLine:
			w.printf(" reason=%q from=%s tx=%s path=%q", line.Reason, longtx.Stamp(line.From), line.Tx, line.Path)
			if line.StateChange != "" {
				w.printf(" bound_ms=%d state_change=%s xact_start=%s", line.BoundMs, line.StateChange, line.XactStart)
			}
		case longtx.CoveredLine, longtx.StoppedLine:
			w.printf(" from=%s failures=%d unresolved=%d incomplete=%d", longtx.Stamp(line.From), line.Failures, line.Unresolved, line.Incomplete)
			if line.Candidates != "" {
				w.printf(" incomplete_candidates=%q", line.Candidates)
			}
		}
		w.println()
	}
	for _, tx := range verdict.Transactions {
		w.printf("long transaction %s %s tx=%s opened=%s age_ms=%d %s path=%q\n",
			tx.Source, tx.Process, tx.Tx, longtx.Stamp(tx.Opened), tx.AgeMs, endText(tx), tx.Path)
	}
	for _, line := range verdict.Coverage {
		w.printf("coverage %s %s %s reason=%q from=%s tx=%s\n", line.Source, line.Process, longtx.Stamp(line.Time), line.Reason, longtx.Stamp(line.From), line.Tx)
	}
	for _, gap := range verdict.Gaps {
		w.printf("gap %s %s %s to %s: %s", gap.Source, gap.Process, longtx.Stamp(gap.From), longtx.Stamp(gap.To), gap.Reason)
		if gap.Candidates != "" {
			w.printf(" (%s)", gap.Candidates)
		}
		w.println()
	}
	for _, process := range verdict.Processes {
		w.printf("process %s %s started=%s stopped=%s covered=%d\n", process.Source, process.Process, longtx.Stamp(process.Started), longtx.Stamp(process.Stopped), process.Covered)
	}
	result := "FAIL"
	if verdict.Pass {
		result = "PASS"
	}
	w.printf("long-transactions: %s from %s to %s: %d records, %d long transactions, %d coverage records, %d gaps, %d processes, %d acknowledgements\n",
		result, verdict.From.UTC().Format(time.RFC3339Nano), verdict.To.UTC().Format(time.RFC3339Nano),
		len(verdict.Records), len(verdict.Transactions), len(verdict.Coverage), len(verdict.Gaps), len(verdict.Processes), verdict.Acknowledgements)
}

// endText is the end evidence of a long transaction as both text reports print it.
func endText(tx longtx.Transaction) string {
	if !tx.Ended {
		return "no end record"
	}
	return fmt.Sprintf("ended %s length_min_ms=%d length_ms=%d end=%s", longtx.Stamp(tx.Last), tx.LengthMinMs, tx.LengthMs, tx.End)
}
