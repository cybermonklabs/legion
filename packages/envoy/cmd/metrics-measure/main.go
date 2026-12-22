//go:build testhooks

// Command metrics-measure measures Dispatch metrics statements or event insert cost.
package main

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/legion/metrics"
)

func main() {
	flags := flag.NewFlagSet("metrics-measure", flag.ContinueOnError)
	commit := flags.String("commit", "", "commit this build was made from (required)")
	insertCost := flags.Bool("insert-cost", false, "measure event inserts on the current schema instead of statement timings")
	os.Exit(benchtime.RunCommand(flags, os.Args[1:], os.Stdout, os.Stderr,
		func(ctx context.Context, databaseURL string, out io.Writer) error {
			if *insertCost {
				return metrics.MeasureEventInsertCost(ctx, databaseURL, *commit, out)
			}
			return metrics.MeasureStatements(ctx, databaseURL, *commit, out)
		}))
}
