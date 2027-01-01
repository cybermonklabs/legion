package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphcensus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const graphCopiesProgressBatches = 100

func graphCopies(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("graph-copies", flag.ContinueOnError)
	flags.SetOutput(errOut)
	remove := flags.Bool("delete", false, "delete the rows that go; without this flag the command only reports and writes nothing")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(errOut, "graph-copies: unexpected argument %q; the one flag is --delete\n", flags.Arg(0))
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		_, _ = fmt.Fprintln(errOut, "graph-copies: DATABASE_URL is required")
		return 2
	}
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch graph-copies")
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "graph-copies: %v\n", err)
		return 2
	}
	defer func() { _ = conn.Close(context.Background()) }()
	outcome, act := "would be deleted", (*graphcensus.CopiesRun).Report
	if *remove {
		outcome, act = "deleted", (*graphcensus.CopiesRun).Delete
	}
	run := graphcensus.NewCopiesRun(conn, clock.Real(), func(report graphcensus.CopiesReport) {
		if report.Batches%graphCopiesProgressBatches == 0 {
			_, _ = fmt.Fprintf(out, "graph-copies: %s %s, batches so far: %d\n", copyCounts(report.Goes), outcome, report.Batches)
		}
	})
	report, err := act(run, ctx)
	if !*remove && !report.RunStart.IsZero() {
		_, _ = fmt.Fprintf(out, "graph-copies: judges the rows up to the first start of --delete, %s, alone\n", report.RunStart.UTC().Format(time.RFC3339))
	}
	if report.Goes != nil {
		writeGraphCopies(out, report, outcome)
	}
	if report.Compared {
		_, _ = fmt.Fprintf(out, "graph-copies: %d documents read again, %d of them left out because they had changed\n", report.Sampled, report.LeftOut)
	}
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "graph-copies: %v\n", err)
		if errors.Is(err, graphcensus.ErrCopiesDiffer) || errors.Is(err, graphcensus.ErrNoCopiesCompared) || errors.Is(err, graphcensus.ErrKeyFillHoldsCopies) {
			return 1
		}
		return 2
	}
	if *remove {
		_, _ = fmt.Fprintln(out, "graph-copies: the store is as the first start kept it, but for the deleted rows")
	}
	return 0
}

func writeGraphCopies(out io.Writer, report graphcensus.CopiesReport, outcome string) {
	_, _ = fmt.Fprintf(out, "graph-copies: %s %s, batches: %d\n", copyCounts(report.Goes), outcome, report.Batches)
	for _, reason := range slices.Sorted(maps.Keys(report.Stays)) {
		kept := report.Stays[reason]
		_, _ = fmt.Fprintf(out, "graph-copies: kept, %s: %s, such as those of %s\n", reason, copyCounts(kept.Rows), kept.Example)
	}
}

func copyCounts(rows graphcensus.CopyCounts) string {
	return fmt.Sprintf("%d project rows and %d visibility rows", rows[graphstore.AttributeProject], rows[graphstore.AttributeVisibility])
}
