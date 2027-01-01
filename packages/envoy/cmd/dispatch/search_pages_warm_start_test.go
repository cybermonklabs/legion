package main

import (
	"context"
	"maps"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A process with the one keyword list reads the pages of search_items once it has started, and records that.
//
// Negative control: a start that does not run the pass records nothing before the test gives up.
func TestAProcessWithTheOneKeywordListReadsTheSearchPages(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	env := maps.Clone(devEmbedderOptions.Env)
	env["DISPATCH_SEARCH_KEYWORD_LIST"] = "one"
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env})
	testwait.Until(t, "the pass over the search pages to be recorded under the start of the database", func() (bool, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("the process exited before it recorded the pass:\n%s", process.Output.String())
		default:
		}
		var recorded bool
		if err := database.Pool.QueryRow(context.Background(), `select exists (
			select from duty_passes where lease = 'search-pages-warm' and boundary = pg_postmaster_start_time())`).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded
	})
}
