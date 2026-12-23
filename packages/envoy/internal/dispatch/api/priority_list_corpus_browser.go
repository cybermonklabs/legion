package api

import (
	"context"
	"fmt"
	"io"
)

// RunBrowserListCorpus writes and verifies the priority-list corpus in an existing empty database
// named by --database-url. It leaves the corpus and the filled priority_members for the browser.
func RunBrowserListCorpus(ctx context.Context, out io.Writer, databaseURL string) error {
	database, err := openEmptyCorpusDatabase(ctx, databaseURL)
	if err != nil {
		return err
	}
	defer database.Pool.Close()
	if _, err := database.BuildSearchIndexes(ctx); err != nil {
		return fmt.Errorf("build the search indexes on the list corpus: %w", err)
	}
	corpus, err := writeListCorpus(ctx, database)
	if err != nil {
		return fmt.Errorf("write the list corpus: %w", err)
	}
	if err := corpus.check(); err != nil {
		return err
	}
	// The server must read the stored membership from its first request.
	done, err := database.PriorityMembersFillDone(ctx)
	if err != nil {
		return fmt.Errorf("read the written corpus's priority_members fill: %w", err)
	}
	if !done {
		return fmt.Errorf("the written corpus reads the fill of priority_members done = false, want done")
	}
	// The browser acceptance script checks this line as the marker that the seed succeeded.
	_, err = fmt.Fprintln(out, corpus)
	return err
}
