//go:build testhooks

package apitest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/api/graph/graphkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/search/searchkit"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// ReopenForCutCounts opens database again for CutListedCounts: a function of its public schema, which
// holds nothing yet, goes before PostgreSQL's own of the same name. It is there before the first
// statement, since a prepared statement keeps the function that it found.
func ReopenForCutCounts(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	reopened := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	})
	holdQuotedWord(t, reopened, "")
	return reopened
}

// CutListedCounts holds each later live count of a listed project at word, or at its first word where
// word is "", until the count's own limit ends it. The hold is in the function that quotes the word for
// the count's query, and it holds no other statement. database is one that ReopenForCutCounts opened.
func CutListedCounts(t testing.TB, database *store.Store, word string) {
	t.Helper()
	holdQuotedWord(t, database, word, searchkit.RelatedTermCountsSQLForTest, searchkit.RelatedTermShownCountsSQLForTest)
}

// CutListedCountsAndScores holds each later live count of a listed project at its first word, as
// CutListedCounts does, and each later score of the near-copy gate too, until a limit ends it.
func CutListedCountsAndScores(t testing.TB, database *store.Store) {
	t.Helper()
	holdQuotedWord(t, database, "", searchkit.RelatedTermCountsSQLForTest, searchkit.RelatedTermShownCountsSQLForTest, graphkit.DuplicateScoreQueryForTest)
}

func holdQuotedWord(t testing.TB, database *store.Store, word string, statements ...string) {
	t.Helper()
	held := make([]string, len(statements))
	for index, statement := range statements {
		held[index] = "$held$" + statement + "$held$"
	}
	SeedExec(t, database, fmt.Sprintf("hold %d statements at %q", len(statements), word), fmt.Sprintf(`
		create or replace function public.quote_literal(value text) returns text language plpgsql immutable as $hold$
		begin
		  if current_query() = any (array[%s]::text[]) and '%s' in ('', value) then
		    perform pg_sleep(3600);
		  end if;
		  return pg_catalog.quote_literal(value);
		end $hold$`, strings.Join(held, ", "), word))
}
