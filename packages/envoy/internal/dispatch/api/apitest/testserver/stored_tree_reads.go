//go:build testhooks

package testserver

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func StoredTreeOf(t *testing.T, database *store.Store, text string) (json.RawMessage, bool) {
	t.Helper()
	return StoredTreeIn(t, database, pmdoc.DisplayLatest, text)
}

func StoredTreeIn(t *testing.T, database *store.Store, mode pmdoc.DisplayMode, text string) (json.RawMessage, bool) {
	t.Helper()
	AwaitQuietDatabase(t, database, false)
	return apitest.TableTreeIn(t, database, mode, text)
}
