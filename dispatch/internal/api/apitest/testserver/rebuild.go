//go:build testhooks

package testserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func NewBrokenTestServer(t *testing.T) (http.Handler, *store.Store, *apitest.InvalidLoadOnceStore) {
	t.Helper()
	var broken *apitest.InvalidLoadOnceStore
	handler, database, _ := NewTestServer(t, TestServerOptions{
		Settle: time.Hour,
		Rooms:  roombus.None(),
		Persistence: func(database *store.Store) docs.VersionedStore {
			broken = &apitest.InvalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), Invalid: make(map[string]bool)}
			return broken
		},
	})
	return handler, database, broken
}
