package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type artifactFlags []string

func (a *artifactFlags) String() string { return strings.Join(*a, ",") }

func (a *artifactFlags) Set(value string) error {
	id, err := uuid.Parse(value)
	if err != nil {
		return fmt.Errorf("%q is not a document id", value)
	}
	*a = append(*a, id.String())
	return nil
}

func storedOrder(ctx context.Context, args []string, databaseURL string, out io.Writer) int {
	flags := flag.NewFlagSet("stored-order", flag.ContinueOnError)
	flags.SetOutput(out)
	var artifacts artifactFlags
	flags.Var(&artifacts, "artifact", "a document id to check (repeatable); every document when none is given")
	since := flags.String("since", "", "an RFC 3339 time: updates and versions created before it are folded unchecked")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(out, "stored-order: unexpected argument %q; the flags are --artifact and --since\n", flags.Arg(0))
		return 2
	}
	var from time.Time
	if *since != "" {
		parsed, err := time.Parse(time.RFC3339, *since)
		if err != nil {
			fmt.Fprintf(out, "stored-order: --since %q is not an RFC 3339 time\n", *since)
			return 2
		}
		from = parsed
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(out, "stored-order: DATABASE_URL is required")
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(out, "stored-order: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	if err := schemanodes.InstallFromStore(poolguard.WithTransactionTracking(ctx), database.Pool); err != nil {
		fmt.Fprintf(out, "stored-order: install the block schema from the store: %v\n", err)
		return 1
	}
	ids := []string(artifacts)
	if len(ids) == 0 {
		if ids, err = docs.StoredOrderDocuments(ctx, database.Pool); err != nil {
			fmt.Fprintf(out, "stored-order: %v\n", err)
			return 1
		}
	}
	exitCode := 0
	var clean, mismatched, refused, failed, unchecked int
	for _, id := range ids {
		report, err := docs.CheckStoredOrder(ctx, database.Pool, id, from)
		if err != nil {
			fmt.Fprintf(out, "stored-order: %s error (%v)\n", id, err)
			failed++
			exitCode = 1
			continue
		}
		writeStoredOrderReport(out, report)
		switch {
		case report.Refused != "":
			refused++
		case len(report.Mismatches) > 0:
			mismatched++
		case !report.Checked():
			unchecked++
		default:
			clean++
		}
		if !report.Clean() && (len(report.Mismatches) > 0 || report.Refused != "" || len(artifacts) > 0) {
			exitCode = 1
		}
	}
	if clean+mismatched == 0 {
		exitCode = 1
	}
	fmt.Fprintf(out, "stored-order: documents=%d clean=%d mismatched=%d refused=%d failed=%d unchecked=%d\n", len(ids), clean, mismatched, refused, failed, unchecked)
	return exitCode
}

func writeStoredOrderReport(out io.Writer, report docs.StoredOrderReport) {
	fmt.Fprintf(out, "stored-order: %s base=%d updates_checked=%d updates_skipped=%d versions_checked=%d versions_skipped=%d versions_compacted=%d mismatches=%d",
		report.ArtifactID, report.Base, report.UpdatesChecked, report.UpdatesSkipped,
		report.VersionsChecked, report.VersionsSkipped, report.VersionsCompacted, len(report.Mismatches))
	if report.VersionsCompacted > 0 {
		fmt.Fprintf(out, " compacted=%q", fmt.Sprintf("%d versions record updates below the compaction base %d and were not compared",
			report.VersionsCompacted, report.Base))
	}
	if report.UpdatesAwaitingPredecessor > 0 {
		fmt.Fprintf(out, " awaiting=%q", fmt.Sprintf("%d updates park structs no later update carries: an edit stored ahead of one it builds on that has not arrived, or a dependency never stored",
			report.UpdatesAwaitingPredecessor))
	}
	if report.UpdatesWithSameText > 0 {
		fmt.Fprintf(out, " same_text=%q", fmt.Sprintf("%d updates are stored as a change of content and leave the text as it was",
			report.UpdatesWithSameText))
	}
	if report.Refused != "" {
		fmt.Fprintf(out, " refused=%q", report.Refused)
	}
	fmt.Fprintln(out)
	for _, mismatch := range report.Mismatches {
		fmt.Fprintf(out, "stored-order: %s %s\n", report.ArtifactID, mismatch)
	}
}
