//go:build testhooks

// Command sessionanswers-measure times the agents' answers read on a seeded Dispatch database.
package main

import (
	"flag"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
)

func main() {
	flags := flag.NewFlagSet("sessionanswers-measure", flag.ContinueOnError)
	os.Exit(benchtime.RunCommand(flags, os.Args[1:], os.Stdout, os.Stderr, sessionanswers.MeasureStatements))
}
