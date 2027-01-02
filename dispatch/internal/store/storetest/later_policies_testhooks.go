//go:build testhooks

package storetest

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// CloseTables gives each named table, which no migration closes yet, the key columns that it lacks, and the key stamps and the
// row policies that its class has in the end. A row from before has no keys, so a test closes the tables before it writes one.
func CloseTables(t testing.TB, database *store.Store, names ...string) {
	t.Helper()
	closing, err := store.RowSecurityClosingSQLForTest(names...)
	if err != nil {
		t.Fatalf("render what closes %q: %v", names, err)
	}
	if err := RunScript(context.Background(), database.Pool, closing); err != nil {
		t.Fatalf("close %q: %v", names, err)
	}
	changeState(t, database, `select public.dispatch_equal_request_roles()`)
}
