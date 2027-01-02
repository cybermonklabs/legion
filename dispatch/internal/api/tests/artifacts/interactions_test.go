//go:build testhooks

package artifacts_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func newInteractionDeps(t *testing.T, makeDocs func(*store.Store) docs.API) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, makeDocs)
	return handler, database, deps
}
