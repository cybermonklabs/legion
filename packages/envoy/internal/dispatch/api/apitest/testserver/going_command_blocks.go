//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type BlocksFixture struct {
	CommandWitness
	Issue, Artifact string
	Blocks          []string
}

func (f BlocksFixture) Text(t *testing.T) string {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v2/artifacts/"+f.Artifact+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read the document", res, http.StatusOK)
	return *apitest.DecodeBody[core.ArtifactV2ForTest](t, res).Markdown
}

func (f BlocksFixture) Suggest(t *testing.T, before string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: apitest.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]any{
		"issue": f.Issue, "artifact": f.Artifact, "body": apitest.BlocksSummary,
		"edits": []map[string]string{{"block": f.Blocks[1], "before": before, "after": apitest.BlocksAfter}},
	})}
}

func (f BlocksFixture) Suggestions(t *testing.T) []model.Comment {
	t.Helper()
	rows, err := f.Db.Pool.Query(t.Context(), `select id::text from comments
		where suggestion is not null and anchor->>'artifact_id' = $1 order by created_at`, f.Artifact)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	comments := make([]model.Comment, len(ids))
	for at, id := range ids {
		res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
		apitest.RequireCommandStatus(t, "read the suggestion", res, http.StatusOK)
		comments[at] = apitest.DecodeBody[struct{ Comment model.Comment }](t, res).Comment
	}
	return comments
}

func (f BlocksFixture) ApproveAndApply(t *testing.T) (string, goingplan.Plan) {
	t.Helper()
	path, client := f.Propose(t, apitest.BlocksWords, f.Suggest(t, apitest.BlocksBefore))
	plan := f.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "Alice approves her plan", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	return path, plan
}
