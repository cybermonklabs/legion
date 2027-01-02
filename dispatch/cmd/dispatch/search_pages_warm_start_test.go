package main

import (
	"context"
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// A process with the one keyword list reads the pages of search_items once it has started, and records that.
// It reads no more bytes than DISPATCH_SEARCH_PAGES_WARM_BYTES: with one page, the index by words is left out.
//
// Negative control: a start that does not run the pass records nothing before the test gives up, and one that does not hand the setting to the pass leaves nothing out.
func TestAProcessWithTheOneKeywordListReadsTheSearchPages(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	env := maps.Clone(devEmbedderOptions.Env)
	env["DISPATCH_SEARCH_KEYWORD_LIST"], env["DISPATCH_SEARCH_PAGES_WARM_BYTES"] = "one", "8192"
	process := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: env})
	testwait.Until(t, "the pass over the search pages to be recorded under the start of the database and to write its closing line", func() (bool, bool) {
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
		return recorded, recorded && strings.Contains(process.Output.String(), "dispatch: read the pages of search_items")
	})
	if output := process.Output.String(); !strings.Contains(output, "index by words: ") {
		t.Errorf("with DISPATCH_SEARCH_PAGES_WARM_BYTES=8192 the closing line of the pass does not leave out the index by words:\n%s", output)
	}
}
