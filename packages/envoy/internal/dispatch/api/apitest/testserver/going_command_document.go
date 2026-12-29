//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CommandDocumentFixture struct {
	CommandWitness
	Issue, Artifact string
	blocks          []apitest.DocumentPreconditionBlock
}

func SeedCommandDocument(t *testing.T, w CommandWitness) CommandDocumentFixture {
	t.Helper()
	issue := apitest.CreateInteractionIssue(t, w.Alice, apitest.CommandWitnessProject, "Harbour access plan", apitest.CommandDocumentBefore)
	f := CommandDocumentFixture{CommandWitness: w, Issue: issue.Key, Artifact: issue.PrimaryArtifactID}
	f.RequireDocument(t, "seed", apitest.CommandDocumentState{Markdown: apitest.CommandDocumentBefore, Version: 1, VersionCount: 1})
	f.RequireSuggestions(t, 0, 0)
	f.blocks = apitest.ReadDocumentPreconditionBlocks(t, w.Alice, f.Artifact)
	if len(f.blocks) != 4 || f.blocks[1].ID == f.blocks[2].ID || f.blocks[1].Token == f.blocks[2].Token {
		t.Fatalf("seed must expose four blocks with two distinct guarded targets: %+v", f.blocks)
	}
	return f
}

func (f CommandDocumentFixture) Document(t *testing.T) apitest.CommandDocumentState {
	t.Helper()
	path := strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact)
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, path+"?include=text", nil, "")
	apitest.RequireCommandStatus(t, "read live spec and its version history count", res, http.StatusOK)
	got := apitest.DecodeBody[core.ArtifactV2ForTest](t, res)
	if got.ID != f.Artifact || got.Markdown == nil || got.LatestVersion == nil || got.VersionCount < 1 {
		t.Fatalf("read did not find the seeded versioned spec: %s", res.Body)
	}
	return apitest.CommandDocumentState{Markdown: *got.Markdown, Version: *got.LatestVersion, VersionCount: got.VersionCount}
}

func (f CommandDocumentFixture) RequireDocument(t *testing.T, stage string, want apitest.CommandDocumentState) {
	t.Helper()
	if got := f.Document(t); got != want {
		t.Fatalf("%s: spec markdown = %q, latest version = %d, versions = %d; want %q, %d, %d",
			stage, got.Markdown, got.Version, got.VersionCount, want.Markdown, want.Version, want.VersionCount)
	}
}

func (f CommandDocumentFixture) RequireSuggestions(t *testing.T, wantTotal, wantOpen int) {
	t.Helper()
	var total, open int
	if err := f.Db.Pool.QueryRow(t.Context(), `select count(*),
		count(*) filter (where not resolved and suggestion->>'accepted' is null and deleted_at is null)
		from comments where suggestion is not null and
		(issue_key = $1 or artifact_id::text = $2 or anchor->>'artifact_id' = $2)`, f.Issue, f.Artifact).
		Scan(&total, &open); err != nil {
		t.Fatalf("count stored suggestions: %v", err)
	}
	if total != wantTotal || open != wantOpen {
		t.Fatalf("spec has %d stored suggestions (%d open), want %d (%d open)", total, open, wantTotal, wantOpen)
	}
}

func (f CommandDocumentFixture) ReadSuggestion(t *testing.T, id string) model.Comment {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodGet, "/api/v1/comments/"+id, nil, "")
	apitest.RequireCommandStatus(t, "read stored suggestion", res, http.StatusOK)
	return apitest.DecodeBody[struct{ Comment model.Comment }](t, res).Comment
}

func (f CommandDocumentFixture) RequireOpenRevision(t *testing.T) string {
	t.Helper()
	var id string
	if err := f.Db.Pool.QueryRow(t.Context(), `select id::text from comments
		where anchor->>'artifact_id' = $1 and anchor->>'quote' = $2 and suggestion is not null`,
		f.Artifact, apitest.CommandDocumentQuote).Scan(&id); err != nil {
		t.Fatalf("find the suggestion on both target blocks: %v", err)
	}
	got := f.ReadSuggestion(t, id)
	if got.ID != id || got.Anchor == nil || got.Anchor.ArtifactID != f.Artifact || got.Anchor.Orphaned ||
		got.Suggestion == nil || got.Suggestion.ReplaceWith != apitest.CommandDocumentReplacement || got.Resolved || got.Suggestion.Accepted != nil {
		t.Fatalf("want a live, open replacement on the seeded spec, got %+v", got)
	}
	return id
}

func (f CommandDocumentFixture) Accept(t *testing.T, id string) {
	t.Helper()
	res := apitest.DispatchRequest(t, f.Alice, http.MethodPut, "/api/v2/comments/"+id+"/state", map[string]string{"state": "accepted"}, "")
	apitest.RequireCommandStatus(t, "Accept the open suggestion", res, http.StatusOK)
	got := f.ReadSuggestion(t, id)
	if got.Suggestion == nil || got.Suggestion.Accepted == nil || !*got.Suggestion.Accepted || !got.Resolved {
		t.Fatalf("Accept did not settle the suggestion: %+v", got)
	}
}

func (f CommandDocumentFixture) DirectEdit() map[string]any {
	return map[string]any{
		"ops": []map[string]string{
			{"op": "move", "block": f.blocks[2].ID, "before": "block:" + f.blocks[1].ID},
			{"op": "replace", "find": "See the old ferry map.", "with": "See the current ferry map."},
			{"op": "replace", "find": "North gate opens at eight.", "with": "North gate opens at nine."},
		},
		"precondition": map[string][]apitest.DocumentPreconditionBlock{"blocks": f.blocks[1:3]},
		"summary":      apitest.CommandDocumentSummary,
	}
}

func (f CommandDocumentFixture) SuggestChange(t *testing.T) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: apitest.CommandSuggestTool, Arguments: apitest.CommandJSON(t, map[string]string{
		"issue": f.Issue, "artifact": f.Artifact, "quote": apitest.CommandDocumentQuote,
		"replace_with": apitest.CommandDocumentReplacement, "body": apitest.CommandDocumentRationale,
	})}
}

func (f CommandDocumentFixture) ApproveDocument(t *testing.T, words string, change agentwire.PlanChange, openBefore int) goingplan.Plan {
	t.Helper()
	before := f.Document(t)
	path, client := f.Propose(t, words, change)
	plan := f.ReadPlan(t, path)
	if plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 || plan.Rows[0].Tool != change.Tool || plan.Rows[0].State != agentwire.StateWaiting {
		t.Fatalf("want one waiting %s row, got %+v", change.Tool, plan)
	}
	var preview struct {
		Diff string `json:"diff"`
	}
	if err := json.Unmarshal(plan.Rows[0].After, &preview); err != nil ||
		!strings.Contains(preview.Diff, "+See the current ferry map.\n") ||
		!strings.Contains(preview.Diff, "+North gate opens at nine.\n") ||
		strings.Index(preview.Diff, "+See the current ferry map.\n") > strings.Index(preview.Diff, "+North gate opens at nine.\n") {
		t.Fatalf("review must show the actual reordered document diff: %q (%v)", preview.Diff, err)
	}
	f.RequireDocument(t, "before Approve", before)
	f.RequireSuggestions(t, openBefore, openBefore)
	apitest.RequireCommandStatus(t, "approve only the displayed doc row", f.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	f.RequireDocument(t, "after Approve, before the leased worker runs", before)
	f.RequireSuggestions(t, openBefore, openBefore)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	return plan
}

func (f CommandDocumentFixture) PostSuggestion(t *testing.T, quote, replacement string) string {
	t.Helper()
	tool, ok := goingtools.Lookup(apitest.CommandSuggestTool)
	if !ok {
		t.Fatalf("%s is absent from the route inventory", apitest.CommandSuggestTool)
	}
	for _, route := range tool.Routes {
		if route.Path["key"] != "issue" {
			continue
		}
		path := strings.ReplaceAll(route.Pattern, "{key}", f.Issue)
		res := apitest.DispatchRequest(t, f.Alice, route.Method, path, map[string]any{
			"body":       apitest.CommandDocumentRationale,
			"anchor":     map[string]string{"artifact": f.Artifact, "quote": quote},
			"suggestion": map[string]string{"replace_with": replacement},
		}, "")
		apitest.RequireCommandStatus(t, "post a standard suggestion", res, http.StatusCreated)
		return apitest.DecodeBody[model.Comment](t, res).ID
	}
	t.Fatalf("%s has no registered issue route", apitest.CommandSuggestTool)
	return ""
}
