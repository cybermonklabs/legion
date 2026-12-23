//go:build testhooks

// Command refs-measure measures reference reads and excerpt statements on a seeded database.
package main

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func main() {
	flags := flag.NewFlagSet("refs-measure", flag.ContinueOnError)
	excerptPlans := flags.Bool("excerpt-plans", false, "print excerpt plans for the schema on the database instead of statement timings")
	repairPlans := flags.Bool("repair-plans", false, "print repair insertion plans on the current schema instead of statement timings")
	os.Exit(benchtime.RunCommand(flags, os.Args[1:], os.Stdout, os.Stderr,
		func(ctx context.Context, databaseURL string, out io.Writer) error {
			if *excerptPlans || *repairPlans {
				return refs.MeasureExcerptPlans(ctx, databaseURL, out, *repairPlans)
			}
			return refs.MeasureStatements(ctx, databaseURL, out)
		}))
}
