package main

import (
	"context"
	"fmt"
	"io"
)

const recountSearchWordsUsage = "recount-search-words: count the words of one project's search rows again with `envoy-dispatch recount-search-words <KEY>`"

func recountSearchWords(ctx context.Context, args []string, databaseURL string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, recountSearchWordsUsage)
		return 2
	}
	project := args[0]
	database, ok := openMigrated(ctx, "recount-search-words", databaseURL, stderr)
	if !ok {
		return 1
	}
	defer database.Pool.Close()
	var known bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from projects where key = $1)`, project).Scan(&known); err != nil {
		fmt.Fprintf(stderr, "recount-search-words: read project %s: %v\n", project, err)
		return 1
	}
	if !known {
		fmt.Fprintf(stderr, "recount-search-words: no project has the key %s\n", project)
		return 2
	}
	if err := database.RecountSearchWordCounts(ctx, project); err != nil {
		fmt.Fprintf(stderr, "recount-search-words: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "recount-search-words: the running server counts project %s again at its next look, within about a minute\n", project)
	return 0
}
