//go:build testhooks

package testserver

import (
	"bytes"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireStoredTree(t *testing.T, database *store.Store, what, text string) {
	t.Helper()
	requireStoredTreeIn(t, database, pmdoc.DisplayLatest, what, text)
}

func RequireStoredBodyTree(t *testing.T, database *store.Store, what, text string) {
	t.Helper()
	requireStoredTreeIn(t, database, pmdoc.DisplayBody, what, text)
}

func requireStoredTreeIn(t *testing.T, database *store.Store, mode pmdoc.DisplayMode, what, text string) {
	t.Helper()
	if text == "" {
		t.Fatalf("%s: the test's text is empty, which has no tree and stores no row", what)
	}
	tree, held := StoredTreeIn(t, database, mode, text)
	if !held {
		t.Fatalf("%s: the table holds no display tree of %q in mode %d", what, text, mode)
	}
	if want := pmdoc.DisplayJSONWithout(text, mode, nil); !bytes.Equal(tree, want) {
		t.Errorf("%s: the stored tree of %q is\n\t%s\nwant\n\t%s", what, text, tree, want)
	}
}
