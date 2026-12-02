//go:build testhooks

package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// The document service main builds carries its test hooks switched on in dispatchd-test, whatever
// DISPATCH_TEST_HOOKS says (documentDeps, documentTestHooks).
func TestDocumentDepsTurnTheDocumentTestHooksOn(t *testing.T) {
	t.Parallel()
	for _, boot := range []bootConfig{{}, {TestHooksEnabled: true}} {
		if got := documentDeps(boot, "", docs.Deps{}).TestHooks; !got.Enabled {
			t.Errorf("DISPATCH_TEST_HOOKS read as %t: docs.Deps.TestHooks = %+v, want the document test hooks on in the testhooks build",
				boot.TestHooksEnabled, got)
		}
	}
}

// requireDocumentCap fails unless the cap capOf reads off documents (docs.Service.RoomCapsForTest)
// is want, where name is set to value (documentCapReachesTheService). The production build's twin
// reads nothing.
func requireDocumentCap(t *testing.T, documents *docs.Service, capOf func(rooms, connections int) int, name, value string, want int) {
	t.Helper()
	if got := capOf(documents.RoomCapsForTest()); got != want {
		t.Errorf("%s=%q: the document service's cap is %d, want %d", name, value, got, want)
	}
}
