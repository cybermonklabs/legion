package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// widenedLosses is `envoy-dispatch widened-losses --since <RFC 3339 time>`: each block a version
// of a document written at or after --since held with widened content (pmdoc.WidenedBlocks) that
// the document's latest version, its current document, lacks or holds without any, one line per
// block on stdout: the document's id, its key, the block's id and the newest version that holds
// the block widened (v<n>), from which an operator restores it. A repair by a build that reads
// such content as outside its schema leaves a document without it, and so does a page of an older
// build that deletes the block; either can reach a process of any build as an ordinary write, so
// the versions themselves are compared, not any process's record of the write. Beside those lines
// it prints, each on a line of its own, a version it cannot parse (`unreadable <key> <document id>
// v<n>: <error>`), and goes on; and a document that owes a settlement (doc_settlements_pending),
// since its live text can be ahead of the latest version it was compared with.
//
// It migrates nothing and writes nothing: it refuses a database with a migration of this build
// still to apply, and reads each document in a read-only transaction of its own, holding none
// across documents and one document's versions in memory at a time (docs.WidenedLosses), so an
// operator runs it from a shell against a database that serves. Exit 0 once every document is
// read, with its counts on stderr; 2 for a usage error; 1 when the database cannot be opened or
// read.
func widenedLosses(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("widened-losses", flag.ContinueOnError)
	flags.SetOutput(stderr)
	since := flags.String("since", "", "an RFC 3339 time, required: read the versions of each document written at or after it, such as this release's first start")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "widened-losses: unexpected argument %q; the one flag is --since\n", flags.Arg(0))
		return 2
	}
	if *since == "" {
		fmt.Fprintln(stderr, "widened-losses: --since is required: an RFC 3339 time, such as this release's first start")
		return 2
	}
	from, err := time.Parse(time.RFC3339, *since)
	if err != nil {
		fmt.Fprintf(stderr, "widened-losses: --since %q is not an RFC 3339 time\n", *since)
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "widened-losses: DATABASE_URL is required")
		return 1
	}
	ctx = poolguard.WithTransactionTracking(ctx)
	database, ok := openWidenedLossesStore(ctx, databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	out := bufio.NewWriter(stdout)
	counts, err := writeWidenedLosses(ctx, database.Pool, from, out)
	if err == nil {
		err = out.Flush()
	}
	if err != nil {
		fmt.Fprintf(stderr, "widened-losses: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "widened-losses: %d documents, %d versions, %d lost blocks, %d unreadable versions, %d owing a settlement\n",
		counts.documents, counts.versions, counts.lost, counts.unreadable, counts.owed)
	return 0
}

// openWidenedLossesStore opens the database widened-losses reads and installs the block schema
// its type nodes build (schemanodes.InstallFromStore), since a type can be a row of the store
// that this binary's file lacks, and a version holding a block of that type parses only against
// it. A database with a migration of this build still to apply (store.CheckVersions, which reads
// in a read-only transaction) is refused: applying it is a write, and the store this build reads
// is not there until it is applied. Each failure is reported on errOut.
func openWidenedLossesStore(ctx context.Context, databaseURL string, errOut io.Writer) (*store.Store, bool) {
	check, err := store.CheckVersions(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "widened-losses: read which migrations the database has still to apply: %v\n", err)
		return nil, false
	}
	if len(check.Pending) > 0 {
		owed := "every migration of this build"
		if check.Recorded > 0 {
			owed = strings.Join(check.Pending, ", ")
		}
		fmt.Fprintf(errOut, "widened-losses: the database has %s still to apply, and widened-losses migrates nothing; boot a server of this build on it first\n", owed)
		return nil, false
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(errOut, "widened-losses: open database: %v\n", err)
		return nil, false
	}
	if err := schemanodes.InstallFromStore(ctx, database.Pool); err != nil {
		fmt.Fprintf(errOut, "widened-losses: install the block schema from the store: %v\n", err)
		database.Pool.Close()
		return nil, false
	}
	return database, true
}

// widenedLossCounts is what one run of widened-losses read and printed.
type widenedLossCounts struct {
	documents, versions, lost, unreadable, owed int
}

// writeWidenedLosses writes to out the lines of each document's report (docs.WidenedLosses), in
// the order the walk reads the documents: each version that does not parse, each lost block, and
// the settlement the document owes, and counts them.
func writeWidenedLosses(ctx context.Context, pool *store.Pool, since time.Time, out io.Writer) (widenedLossCounts, error) {
	var counts widenedLossCounts
	for report, err := range docs.WidenedLosses(ctx, pool, since) {
		if err != nil {
			return counts, err
		}
		counts.documents++
		counts.versions += report.Versions
		for _, version := range report.Unreadable {
			counts.unreadable++
			if _, err := fmt.Fprintf(out, "unreadable %s %s v%d: %v\n", report.Key, report.ArtifactID, version.Number, version.Err); err != nil {
				return counts, err
			}
		}
		for _, lost := range report.Lost {
			counts.lost++
			if _, err := fmt.Fprintf(out, "%s %s %s v%d\n", report.ArtifactID, report.Key, lost.Block, lost.Newest); err != nil {
				return counts, err
			}
		}
		if report.SettlementOwed {
			counts.owed++
			if _, err := fmt.Fprintf(out, "settlement owed %s %s v%d: its live text can be ahead of the version this listing compared with\n", report.Key, report.ArtifactID, report.Latest); err != nil {
				return counts, err
			}
		}
	}
	return counts, nil
}
