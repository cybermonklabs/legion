//go:build testhooks

package issuestest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func SeedProjectArtifactStreamHistory(t *testing.T, handler http.Handler, database *store.Store, project string) {
	t.Helper()
	apitest.CreateInteractionIssue(t, handler, project, "Project artifact stream", "# Spec\n")
	document := testserver.CreateProjectDocument(t, handler, project, "Long history", "# First revision\n")
	testserver.AwaitSettled(t, database, document.ID)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		select a.id, n, repeat('Edition ', 64) || n, jsonb_build_array(a.created_by), a.created_at
		from artifacts a cross join generate_series(2, 160) n where a.id = $1
	`, document.ID); err != nil {
		t.Fatalf("seed the project document history: %v", err)
	}
}
