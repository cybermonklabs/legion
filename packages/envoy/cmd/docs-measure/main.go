//go:build testhooks

// Command docs-measure times document anchor reads on a seeded Dispatch database.
package main

import (
	"flag"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func main() {
	flags := flag.NewFlagSet("docs-measure", flag.ContinueOnError)
	os.Exit(benchtime.RunCommand(flags, os.Args[1:], os.Stdout, os.Stderr, docs.MeasureStatements))
}
