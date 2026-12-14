package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryaudit"
)

// deliveryAuditUsage is what `envoy-dispatch delivery-audit -h` prints: both modes and their
// flags.
const deliveryAuditUsage = `usage:
  envoy-dispatch delivery-audit comments --from <RFC 3339 time> --to <RFC 3339 time>
      Every comment a person created in the half-open window [--from, --to), one row for each
      session or role it was owed or addressed to: comments.sql's result.
  envoy-dispatch delivery-audit trace --comment <comment uuid>
      Everything Dispatch recorded about one comment's delivery: trace.sql's five results, one
      after the other, each with its header.

Each mode writes CSV to stdout, in the bytes psql --csv writes, read from the database
DATABASE_URL names in one read-only transaction; it migrates nothing. The columns are in
packages/envoy/internal/dispatch/deliveryaudit/README.md.
`

// deliveryAudit is `envoy-dispatch delivery-audit`: the comment delivery audit's two scripts
// (deliveryaudit.CommentsSQL and TraceSQL), run on the database DATABASE_URL names in one
// read-only transaction, each result written to out as psql --csv writes it (deliveryaudit.Run),
// so its output is the input of the same readers as the psql form's in deliveryaudit/README.md.
// Exit 0 when the script ran, 1 when DATABASE_URL is missing or the database could not be reached
// or read (errOut says why, with no password), 2 on a usage error, -h and --help included.
func deliveryAudit(ctx context.Context, identity processIdentity, args []string, databaseURL string, out, errOut io.Writer) int {
	flags := deliveryAuditFlags("delivery-audit", errOut)
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() == 0 {
		fmt.Fprintf(errOut, "delivery-audit: name a mode, comments or trace\n%s", deliveryAuditUsage)
		return 2
	}
	mode := flags.Arg(0)
	var script string
	var variables map[string]string
	var ok bool
	switch mode {
	case "comments":
		script = deliveryaudit.CommentsSQL
		variables, ok = deliveryAuditWindow(flags.Args()[1:], errOut)
	case "trace":
		script = deliveryaudit.TraceSQL
		variables, ok = deliveryAuditComment(flags.Args()[1:], errOut)
	default:
		fmt.Fprintf(errOut, "delivery-audit: unknown mode %q; the modes are comments and trace\n%s", mode, deliveryAuditUsage)
		return 2
	}
	if !ok {
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(errOut, "delivery-audit: DATABASE_URL is required")
		return 1
	}
	if err := deliveryaudit.Run(ctx, databaseURL, script, variables, out, identity.storeOptions()...); err != nil {
		fmt.Fprintf(errOut, "delivery-audit %s: %v\n", mode, err)
		return 1
	}
	return 0
}

// deliveryAuditFlags is the flag set of the subcommand, or of one of its modes, named name: its
// errors go to errOut, and -h, --help and an unknown flag print the whole usage there.
func deliveryAuditFlags(name string, errOut io.Writer) *flag.FlagSet {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { fmt.Fprint(errOut, deliveryAuditUsage) }
	return flags
}

// deliveryAuditWindow reads the comments mode's flags: --from and --to, each an RFC 3339 time,
// --from before --to. It answers comments.sql's variables, each time in UTC, or reports the
// usage error on errOut and answers false.
func deliveryAuditWindow(args []string, errOut io.Writer) (map[string]string, bool) {
	flags := deliveryAuditFlags("delivery-audit comments", errOut)
	from := flags.String("from", "", "the window's start, an RFC 3339 time; a comment created at it is in the window")
	to := flags.String("to", "", "the window's end, an RFC 3339 time; a comment created at it is not")
	if err := flags.Parse(args); err != nil {
		return nil, false
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "delivery-audit comments: unexpected argument %q; the flags are --from and --to\n", flags.Arg(0))
		return nil, false
	}
	start, ok := deliveryAuditTime(errOut, "from", *from)
	if !ok {
		return nil, false
	}
	end, ok := deliveryAuditTime(errOut, "to", *to)
	if !ok {
		return nil, false
	}
	if !start.Before(end) {
		fmt.Fprintf(errOut, "delivery-audit comments: --from %s is not before --to %s; the window [--from, --to) holds no time\n", *from, *to)
		return nil, false
	}
	return map[string]string{"from": start.UTC().Format(time.RFC3339Nano), "to": end.UTC().Format(time.RFC3339Nano)}, true
}

// deliveryAuditTime reads the value of the comments mode's flag --name as an RFC 3339 time, or
// reports why it is none on errOut.
func deliveryAuditTime(errOut io.Writer, name, value string) (time.Time, bool) {
	if value == "" {
		fmt.Fprintf(errOut, "delivery-audit comments: --%s is required\n", name)
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		fmt.Fprintf(errOut, "delivery-audit comments: --%s %q is not an RFC 3339 time, such as 2026-10-01T00:00:00Z\n", name, value)
		return time.Time{}, false
	}
	return parsed, true
}

// deliveryAuditComment reads the trace mode's flag: --comment, a comment's uuid. It answers
// trace.sql's variable, the uuid in its canonical form, or reports the usage error on errOut and
// answers false.
func deliveryAuditComment(args []string, errOut io.Writer) (map[string]string, bool) {
	flags := deliveryAuditFlags("delivery-audit trace", errOut)
	comment := flags.String("comment", "", "the id of the comment to trace, a uuid")
	if err := flags.Parse(args); err != nil {
		return nil, false
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(errOut, "delivery-audit trace: unexpected argument %q; the one flag is --comment\n", flags.Arg(0))
		return nil, false
	}
	if *comment == "" {
		fmt.Fprintln(errOut, "delivery-audit trace: --comment is required")
		return nil, false
	}
	id, err := uuid.Parse(*comment)
	if err != nil {
		fmt.Fprintf(errOut, "delivery-audit trace: --comment %q is not a uuid\n", *comment)
		return nil, false
	}
	return map[string]string{"comment": id.String()}, true
}
