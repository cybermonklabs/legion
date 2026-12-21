package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
)

// refillIssueListTimesUsage is what `envoy-dispatch refill-issue-list-times -h` prints.
const refillIssueListTimesUsage = `usage: envoy-dispatch refill-issue-list-times
Writes issue_list_times again from issues (migration 20261220171500), in the database DATABASE_URL
names: in one transaction that takes issues in SHARE ROW EXCLUSIVE mode, which holds every write of
issues back until it commits, it deletes each row whose key no issue holds, inserts each issue's
missing row and updates each row whose times differ from its issue's. Run it after any write of
issues that fired no trigger, one made under session_replication_role = replica or with the
triggers of issues disabled: until then a continued /api/v2 issue list with updated_from,
updated_to, closed_from or closed_to reads those issues by their old times. It keeps the table,
so a continued first page answers while it runs.
It prints the line refill-issue-list-times: deleted=<n> written=<n>, and exits 0. Where the refill
fails, a second line says why, it writes nothing, and it exits 1; an argument exits 2.
It opens and migrates the database DATABASE_URL names, and can be run again at any time: on a table
that kept up it writes nothing.
`

// refillIssueListTimes runs `envoy-dispatch refill-issue-list-times`, the operator's run of
// store.RefillIssueListTimes. It writes issue_list_times alone, never a document, so it installs no
// block schema (openMigratedWithoutBlockSchema).
func refillIssueListTimes(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("refill-issue-list-times", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, refillIssueListTimesUsage) }
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) && usageErr == nil {
			return 0
		}
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 {
		if _, err := fmt.Fprintf(out, "refill-issue-list-times: unexpected argument %q; it takes none\n", flags.Arg(0)); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "refill-issue-list-times", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	refill, err := database.RefillIssueListTimes(ctx)
	report := fmt.Sprintf("refill-issue-list-times: deleted=%d written=%d", refill.Deleted, refill.Written)
	code := 0
	if err != nil {
		report += fmt.Sprintf("\nrefill-issue-list-times: stopped: %v", err)
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}
