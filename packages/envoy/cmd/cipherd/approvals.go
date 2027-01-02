package main

import (
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/approvalload"
)

const (
	approvalsCommand      = "approvals"
	approvalsCountCommand = "count"
)

const approvalsCountForm = approvalsCommand + " " + approvalsCountCommand + " --from <day> --to <day> <file>"

const approvalsCountUsage = "broker: usage: broker " + approvalsCountForm + ", the period's first and last UTC days (YYYY-MM-DD) and one file of log entries"

const approvalsCountName = approvalsCommand + " " + approvalsCountCommand

func runApprovalsCount(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("broker "+approvalsCountName, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprintln(stderr, approvalsCountUsage) }
	fromDay := flags.String("from", "", "the period's first UTC day, YYYY-MM-DD")
	toDay := flags.String("to", "", "the period's last UTC day, YYYY-MM-DD, which the period holds whole")
	path, ok := oneFileArg(flags, args)
	if !ok {
		return 2
	}
	from, until, err := approvalload.Period(*fromDay, *toDay)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", approvalsCountName, err)
		flags.Usage()
		return 2
	}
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
		byName.Add(t)
	}
	fmt.Fprintf(w, "by name (a wait of several names under each of them): %s\n", tally(byName))
	for _, name := range slices.Sorted(maps.Keys(report.Names)) {
		fmt.Fprintf(w, "  %s: %s\n", name, tally(report.Names[name]))
	}
	for _, u := range report.Unclassified {
		fmt.Fprintf(w, "unclassified: wait %s, whose key's latest earlier request %s was never decided and has %s\n", u.Wait, u.Latest, u.Missing)
	}
}
