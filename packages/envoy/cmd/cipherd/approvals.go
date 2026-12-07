package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/approvalload"
)

// approvalsCommand and approvalsCountCommand are the two words that count a period's person
// decisions from grant-log lines instead of serving: `broker approvals count`.
const (
	approvalsCommand      = "approvals"
	approvalsCountCommand = "count"
)

// approvalsCountForm is the subcommand as a person writes it, which its usage line names.
const approvalsCountForm = approvalsCommand + " " + approvalsCountCommand + " --from <day> --to <day> <file>"

// approvalsCountUsage is the one line every usage error of the subcommand prints.
const approvalsCountUsage = "broker: usage: broker " + approvalsCountForm + ", the period's first and last UTC days (YYYY-MM-DD) and one file of log entries"

// approvalsCountName opens every line the subcommand writes on stderr.
const approvalsCountName = approvalsCommand + " " + approvalsCountCommand

// runApprovalsCount counts the person decisions of the UTC days --from to --to, and the waits that
// asked for them, from the file args names: a JSON array of log entries as `gcloud logging read
// --format=json` writes them, of which it reads each entry whose message is the broker's grant-log
// line (approvalload.Count, whose package documentation says what a wait, a person decision, a
// key and each repeat class are). It prints the waits and the person decisions in total, by repeat
// class in a fixed order, the part of each class whose keys are scope-unverified, and by secret
// name in name order, then each unclassified wait with its key's latest earlier request and the
// evidence that request lacks.
//
// It reads the file and nothing else, as `profiles check` does: no configuration, no database and
// no listener. A usage error, an invalid day among them, or a --to before --from, is exit 2 and
// the usage line; a file it cannot read, or one that is not a JSON array of log entries, or holds
// a grant-log line it cannot read, is exit 1 naming why.
func runApprovalsCount(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+approvalsCountName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, approvalsCountUsage) }
	fromDay := flags.String("from", "", "the period's first UTC day, YYYY-MM-DD")
	toDay := flags.String("to", "", "the period's last UTC day, YYYY-MM-DD, which the period holds whole")
	// The file may come before or after the flags, as profiles check takes them: flag.Parse stops
	// at the first argument that is not a flag, so each file is taken out and what follows it is
	// parsed again, and a second file is a usage error rather than an argument quietly ignored.
	var files []string
	rest := args
	for {
		if err := flags.Parse(rest); err != nil {
			return 2
		}
		if flags.NArg() == 0 {
			break
		}
		files = append(files, flags.Arg(0))
		rest = flags.Args()[1:]
	}
	if len(files) != 1 || strings.TrimSpace(files[0]) == "" {
		flags.Usage()
		return 2
	}
	from, until, err := approvalload.Period(*fromDay, *toDay)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", approvalsCountName, err)
		flags.Usage()
		return 2
	}
	path := strings.TrimSpace(files[0])
	file, err := os.Open(path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", approvalsCountName, err)
		return 1
	}
	defer file.Close()
	report, err := approvalload.Count(file, from, until)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %s: %v\n", approvalsCountName, path, err)
		return 1
	}
	writeApprovals(stdout, report)
	return 0
}

// writeApprovals prints report: every class in approvalload.Classes' order and every name in name
// order, a class or a total of none printed as 0 rather than left out, so a reader of two periods
// finds each row in the same place.
func writeApprovals(w io.Writer, report approvalload.Report) {
	tally := func(t approvalload.Tally) string {
		return fmt.Sprintf("%d waits, %d person decisions", t.Waits, t.PersonDecisions)
	}
	fmt.Fprintf(w, "period: %s to %s UTC, [%s, %s)\n", report.From.Format(time.DateOnly), report.Until.AddDate(0, 0, -1).Format(time.DateOnly),
		report.From.Format(time.RFC3339), report.Until.Format(time.RFC3339))
	fmt.Fprintf(w, "total: %s\n", tally(report.Total))
	fmt.Fprintf(w, "waits without recorded scope metadata: %d\n", report.WithoutScope)
	fmt.Fprintf(w, "person decisions on no wait of the period: %d\n", report.OutsideWaits)
	fmt.Fprintln(w, "by class (scope-unverified: keyed by enrollment and names alone, since the request.created line records no target or GitHub narrowing):")
	for _, class := range approvalload.Classes {
		row := report.Classes[class]
		fmt.Fprintf(w, "  %s: %s; scope-unverified %s\n", class, tally(row.All), tally(row.ScopeUnverified))
	}
	var byName approvalload.Tally
	for _, t := range report.Names {
		byName.Waits += t.Waits
		byName.PersonDecisions += t.PersonDecisions
	}
	fmt.Fprintf(w, "by name (a wait of several names under each of them): %s\n", tally(byName))
	for _, name := range slices.Sorted(maps.Keys(report.Names)) {
		fmt.Fprintf(w, "  %s: %s\n", name, tally(report.Names[name]))
	}
	for _, u := range report.Unclassified {
		fmt.Fprintf(w, "unclassified: wait %s, whose key's latest earlier request %s was never decided and has %s\n", u.Wait, u.Latest, u.Missing)
	}
}
