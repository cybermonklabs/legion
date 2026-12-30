//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func HideProject(t *testing.T, database *store.Store, deps core.Deps, project string) {
	t.Helper()
	SeedMember(t, database, deps, "alice", "full", "")
	SeedMember(t, database, deps, "bob", "full", "")
	apitest.SeedExec(t, database, "make "+project+" private to alice", `update projects set owner = 'alice', visibility = 'private' where key = $1`, project)
	apitest.PlaceSession(t, database, apitest.HiddenNodeSession, project, "alice")
	apitest.EndSessionFill(t, database)
}
