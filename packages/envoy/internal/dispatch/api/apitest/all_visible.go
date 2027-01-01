//go:build testhooks

package apitest

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// VacuumUntilAllVisible vacuums and analyzes table until each of its pages is marked all-visible,
// which an index-only scan needs to leave the table alone. One vacuum is not enough where the server
// commits asynchronously: it does not mark a page whose rows' commit is not flushed yet. Without
// index_cleanup no number of them is enough where under 2% of the pages hold dead rows: PostgreSQL
// then skips the indexes, and a page that keeps its dead rows' line pointers is never marked.
func VacuumUntilAllVisible(t testing.TB, database *store.Store, table string) {
	t.Helper()
	testwait.Until(t, "every page of "+table+" all-visible", func() (string, bool) {
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze, index_cleanup on) `+pgx.Identifier{table}.Sanitize()); err != nil {
			t.Fatalf("vacuum %s: %v", table, err)
		}
		var pages, visible int
		if err := database.Pool.QueryRow(t.Context(), `select relpages, relallvisible from pg_class where oid = $1::regclass`, table).Scan(&pages, &visible); err != nil {
			t.Fatalf("read the visibility of %s: %v", table, err)
		}
		return fmt.Sprintf("%d of %d pages all-visible", visible, pages), pages > 0 && visible == pages
	})
}
