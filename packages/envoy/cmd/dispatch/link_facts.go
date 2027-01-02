package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const linkFactsProgressBatches = 100

func linkFacts(ctx context.Context, args []string, databaseURL string, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("link-facts", flag.ContinueOnError)
	flags.SetOutput(errOut)
	remove := flags.Bool("delete", false, "delete the facts and vacuum graph_tuples; without this flag the command only counts them")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		_, _ = fmt.Fprintf(errOut, "link-facts: unexpected argument %q; the one flag is --delete\n", flags.Arg(0))
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		_, _ = fmt.Fprintln(errOut, "link-facts: DATABASE_URL is required")
		return 2
	}
	conn, err := store.Connect(ctx, databaseURL, "envoy-dispatch link-facts")
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "link-facts: %v\n", err)
		return 2
	}
	defer func() { _ = conn.Close(context.Background()) }()
	outcome, act := "would be deleted", (*graphcensus.LinkFactsRun).Count
	if *remove {
		outcome, act = "deleted", (*graphcensus.LinkFactsRun).Delete
	}
	say := func(report graphcensus.LinkFactsReport) {
		_, _ = fmt.Fprintf(out, "link-facts: %d facts that repeat a link of a text %s, up to seq %d of %d\n", report.Facts, outcome, report.At, report.Top)
	}
	report, err := act(graphcensus.NewLinkFactsRun(conn, clock.Real(), func(report graphcensus.LinkFactsReport) {
		if report.Batches%linkFactsProgressBatches == 0 {
			say(report)
		}
	}), ctx)
	say(report)
	if err != nil {
		_, _ = fmt.Fprintf(errOut, "link-facts: %v\n", err)
		if errors.Is(err, graphcensus.ErrKeyFillHoldsLinkFacts) {
			return 1
		}
		return 2
	}
	if *remove {
		_, _ = fmt.Fprintln(out, "link-facts: graph_tuples is vacuumed")
	}
	return 0
}
