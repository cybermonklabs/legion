// Command rule_project_base_backfill runs graphcensus.BackfillBeforeAskNodes
// against DATABASE_URL and writes its JSON BackfillReport to stdout.
// Built with a Go overlay of required-base graphstore sources so historical
// pre-feature schema tests execute the real backfill without copied-project
// SQL dependencies.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	databaseURL := os.Getenv("DATABASE_URL")
	if databaseURL == "" {
		fmt.Fprintln(os.Stderr, "rule_project_base_backfill: DATABASE_URL is required")
		os.Exit(1)
	}
	ctx := context.Background()
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rule_project_base_backfill: open database: %v\n", err)
		os.Exit(1)
	}
	defer database.Pool.Close()
	report, err := graphcensus.BackfillBeforeAskNodes(ctx, database, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "rule_project_base_backfill: %v\n", err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		fmt.Fprintf(os.Stderr, "rule_project_base_backfill: encode report: %v\n", err)
		os.Exit(1)
	}
}
