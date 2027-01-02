package storetest

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// MakeVersionWords makes the search words of every document version that waits for them, as the builders of a worker
// process do after a save.
func MakeVersionWords(t testing.TB, database *store.Store) {
	t.Helper()
	for {
		filled, err := database.FillVersionWords(t.Context())
		if err != nil {
			t.Fatalf("make the search words of the document versions: %v", err)
		}
		if filled.ID == "" {
			return
		}
	}
}
