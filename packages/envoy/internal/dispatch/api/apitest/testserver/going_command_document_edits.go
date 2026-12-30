//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (f BlocksFixture) Edit(t *testing.T, block int, before, after string) agentwire.PlanChange {
	t.Helper()
	return f.Edits(t, map[string]string{"block": f.Blocks[block], "before": before, "after": after})
}

func (f BlocksFixture) Edits(t *testing.T, edits ...map[string]string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: apitest.CommandDocEditTool, Arguments: apitest.CommandJSON(t, map[string]any{
		"issue": f.Issue, "artifact": f.Artifact, "summary": apitest.EditSummary, "edits": edits,
	})}
}

func (f BlocksFixture) Versions(t *testing.T) int {
	t.Helper()
	var count int
	if err := f.Db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions where artifact_id = $1`, f.Artifact).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (f BlocksFixture) Upload(t *testing.T, content string) {
	t.Helper()
	apitest.RequireCommandStatus(t, "Alice writes the spec", apitest.DispatchRequest(t, f.Alice, http.MethodPost, "/api/v2/issues/"+f.Issue+"/artifacts",
		map[string]string{"name": "spec.md", "content": content}, ""), http.StatusCreated)
}
