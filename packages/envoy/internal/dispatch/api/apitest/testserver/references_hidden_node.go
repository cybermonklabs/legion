//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func HideProject(t *testing.T, database *store.Store, deps core.Deps, project string) {
	t.Helper()
	SeedMember(t, database, deps, "alice", "full", "")
	SeedMember(t, database, deps, "bob", "full", "")
	apitest.SeedExec(t, database, "make "+project+" private to alice", `update projects set owner = 'alice', visibility = 'private' where key = $1`, project)
	apitest.SeedExec(t, database, "place the session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`,
		apitest.HiddenNodeSession, project)
	apitest.SeedExec(t, database, "tie the session to alice alone", `insert into session_owners (session_id, login) values ($1, 'alice')`, apitest.HiddenNodeSession)
	apitest.SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
}
