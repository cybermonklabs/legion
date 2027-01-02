//go:build testhooks

package callerfixture

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/sidebyside"
)

func (w *CallerWorld) Set(t *testing.T, state sidebyside.State) {
	t.Helper()
	if w.Note != nil {
		w.Note(state)
	}
	testserver.WorldParts{Served: w.Served}.Set(t, state)
}
