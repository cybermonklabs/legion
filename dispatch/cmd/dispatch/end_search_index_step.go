package main

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

const endSearchIndexStepUsage = "end-search-index-step: end the running step that joins segments of a search index with `envoy-dispatch end-search-index-step`"

// endSearchIndexStep cancels the running step as the server's own processes do, whoever waits for it,
// and returns once the step has given back its pages. It applies no migration, since the step may be
// what holds one up.
func endSearchIndexStep(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		fmt.Fprintln(stderr, endSearchIndexStepUsage)
		return 2
	}
	if strings.TrimSpace(databaseURL) == "" {
		fmt.Fprintln(stderr, "end-search-index-step: DATABASE_URL is required")
		return 1
	}
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		fmt.Fprintf(stderr, "end-search-index-step: open database: %v\n", err)
		return 1
	}
	defer database.Pool.Close()
	held, ended, err := database.EndSearchIndexStep(ctx)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "end-search-index-step: %v\n", err)
	case !held:
		fmt.Fprintln(stderr, "end-search-index-step: another session has cancelled the step already, and it is giving back its pages; wait for its end")
	case !ended:
		fmt.Fprintln(stderr, "end-search-index-step: there is no step to end: none runs, or a short one, which ends by itself within 5 seconds, or one that is older than 16 minutes, which its statement_timeout ends after 20 and which then gives back its pages")
	default:
		fmt.Fprintln(stdout, "end-search-index-step: the step has ended and given back its pages; a worker process starts its join again at a later poll")
		return 0
	}
	return 1
}
