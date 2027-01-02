//go:build testhooks

package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
)

// RequestAsOwner carries request viewer settings on owner-authorized connections for differential tests.
func RequestAsOwner(t testing.TB, database *store.Store) *store.Store {
	t.Helper()
	return beside(t, database, store.OpenRequestPoolAsOwnerForTest, func(step func()) { testcleanup.Add(t, step) })
}
