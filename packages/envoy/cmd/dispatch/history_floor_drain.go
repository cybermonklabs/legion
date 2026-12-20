package main

import (
	"context"
	"flag"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

const historyFloorDrainUsage = `usage: envoy-dispatch history-floor-drain
The rollback of the document history floors (migration 20261220170000): it deletes every stored document
update below its document's floor, the history a rebuild superseded, in batches of at most 1,000 rows and
16 MiB, each one transaction of its own, until none is left. A release before that migration reads every
stored update of a document, the superseded ones included, so run it with every server process stopped
before such a release starts, and start that release only once it exits 0.
It prints the line history-floor-drain: deleted_rows=<n> deleted_bytes=<n>.
It refuses, with exit 1, while a live server process is registered, since such a process's rebuilds go on
setting floors. A run that stops, interrupted or failed, keeps every batch it committed and exits 1; run it
again, and it goes on from what it left.
It opens and migrates the database DATABASE_URL names, and can be run again at any time.
`

// historyFloorDrain runs `envoy-dispatch history-floor-drain`, the rollback's deletion of the
// history rebuilds superseded (docs.DrainHistoryFloors), on the database databaseURL names, once
// no live server process is registered. Exit 0 once no row below a floor is left; 1 when it
// refuses, the database cannot be opened, or a batch fails; 2 on a usage error.
func historyFloorDrain(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("history-floor-drain", flag.ContinueOnError)
	flags.SetOutput(out)
	var usageErr error
	flags.Usage = func() { _, usageErr = fmt.Fprint(out, historyFloorDrainUsage) }
	if err := flags.Parse(args); err != nil {
		if usageErr != nil {
			return 1
		}
		return 2
	}
	if flags.NArg() > 0 {
		if _, err := fmt.Fprintf(out, "history-floor-drain: unexpected argument %q; it takes none\n", flags.Arg(0)); err != nil {
			return 1
		}
		return 2
	}
	database, ok := openMigratedWithoutBlockSchema(ctx, "history-floor-drain", databaseURL, out)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	live, err := processes.Live(ctx, database.Pool)
	if err != nil {
		fmt.Fprintf(out, "history-floor-drain: %v\n", err)
		return 1
	}
	if len(live) > 0 {
		fmt.Fprintf(out, "history-floor-drain: refused: %d live server processes are registered, the first %s of build %s. Stop every server process, then run history-floor-drain again\n",
			len(live), live[0].ID, live[0].Commit)
		return 1
	}
	pool, err := database.Pool.Compaction()
	if err != nil {
		fmt.Fprintf(out, "history-floor-drain: %v\n", err)
		return 1
	}
	rows, bytes, err := docs.DrainHistoryFloors(ctx, pool)
	report := fmt.Sprintf("history-floor-drain: deleted_rows=%d deleted_bytes=%d", rows, bytes)
	code := 0
	if err != nil {
		report += fmt.Sprintf("\nhistory-floor-drain: stopped: %v. Every batch before it stays deleted: run history-floor-drain again", err)
		code = 1
	}
	if _, err := fmt.Fprintln(out, report); err != nil {
		return 1
	}
	return code
}
