//go:build testhooks

package apitest

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func RequireTreeOf(t *testing.T, what string, tree json.RawMessage, text string, mode pmdoc.DisplayMode) {
	t.Helper()
	if text == "" {
		t.Fatalf("%s holds no text, so its tree proves nothing", what)
	}
	if len(tree) == 0 {
		t.Errorf("%s carries no tree of %q", what, text)
		return
	}
	if got, want := SameShape(t, tree), SameShape(t, pmdoc.DisplayJSONWithout(text, mode, nil)); !bytes.Equal(got, want) {
		t.Errorf("%s carries the tree\n\t%s\nwant ReadForDisplay's tree of %q\n\t%s", what, got, text, want)
	}
}
