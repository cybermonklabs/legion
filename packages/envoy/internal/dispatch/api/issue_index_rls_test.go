package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestRequestStatementsSearchIssuesByIndexUnderRLS(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{
		`set local enable_seqscan = off`,
		`select set_config('dispatch.viewer_sees', 'SRCH', true), set_config('dispatch.viewer_open', 'true', true)`,
		`set local role ` + store.RequestRole,
	} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	unsearched := func(name, statement string, arguments ...any) []string {
		t.Helper()
		var raw []byte
		if err := tx.QueryRow(ctx, `explain (format json) `+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		return explaintest.ScansWithoutIndexCondOf(t, explaintest.OnePlan(t, raw), "issues")
	}

	viewer := model.Viewer{Person: "alice", Open: true, Sees: []string{"SRCH"}}
	words := []string{"astrolabe"}
	seen, sees := refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)
	picked := relatedTerms{TSQuery: "'astrolabe'", Terms: []relatedTerm{{Lexeme: "astrolabe", Surface: "astrolabe", IDF: 2.5}}}
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	matches := relatedMatches{kinds: []string{"issue"}, ids: []string{"SRCH-1"}, writtenAt: []time.Time{day}, ranks: []float64{1}}
	related := append(append([]any{
		picked.TSQuery, "SRCH", suggestionSearchDepth, "astrolabe", headlineOptions, 0, contracts.SearchKindDepth, searchFusionK,
	}, matches.arguments()...), documentSearchSeen()...)
	search := searchParameters{text: "astrolabe", project: "SRCH", limit: searchDefaultLimit, viewer: viewer}
	engine, err := readSearchEngine(ctx, database.Pool, search.text)
	if err != nil {
		t.Fatalf("read the query's words: %v", err)
	}
	matched, matchedNames := search.bm25Read(searchBM25Narrow)
	everywhere := search
	everywhere.project = ""
	identity := (&fakeEmbedder{}).Identity()
	for _, read := range []struct {
		name, statement string
		arguments       []any
	}{
		{"a search's match of its words", matched, searchBM25ReadArguments(search, engine, matchedNames)},
		{"a search by its words", search.statements().keyword, presentKeywordArguments(t, ctx, database, search)},
		{"a search by meaning in a project", search.statements().meaningScoped, presentMeaningArguments(t, ctx, database, search, queryVector(), identity)},
		{"a search by meaning in every project", search.statements().meaningEvery, presentMeaningArguments(t, ctx, database, everywhere, queryVector(), identity)},
		{"the near-copy score of an issue create", duplicateScoreQuery, []any{"SRCH", words, []string{"2.5"}, []string{}, "0.5", "Astrolabe", seen, sees}},
		{"the near-copy comparison of a short text", duplicateEqualLexemesQuery, []any{"SRCH", "Astrolabe", "", []string{}, seen, sees}},
		{"the counts of a text's words by the kept totals", relatedTermSetSQL, []any{words, "SRCH", "SRCH-1", (*string)(nil)}},
		{"the counts of a text's words over readable rows", relatedTermCountsSQL, []any{words, "SRCH", "SRCH-1", (*string)(nil), seen, sees}},
		{"the related-item check's keyword matches", relatedKeywordMatchesQuery, relatedMatchArguments("SRCH", viewer, picked)},
		{"the related-item check's keyword search", relatedKeywordQuery, related},
		{"the workflow changes of a day", workflowChangesStatement, []any{day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer)}},
		{"the project of a workflow record", workflowRecordVisibilitySQL("$2") + `select ` + workflowRecordVisibleSQL + ` from events e where e.id = $1`, []any{int64(1), access.VisibilityArgument(viewer)}},
		{"the root of an ask's issue", `select ` + historyRoot("coalesce(a.issue_key, ar.issue_key)", false) + ` from asks a left join artifacts ar on ar.id = a.artifact_id`, nil},
		{"the last seen ancestor of an ask's issue", `select ` + historyRoot("coalesce(a.issue_key, ar.issue_key)", true) + ` from asks a left join artifacts ar on ar.id = a.artifact_id`, nil},
		{"the issues that the rows of a list name", issueKeysSeenQuery, []any{[]string{"SRCH-1", "SRCH-2"}}},
		{"an issue at a past time", `select ` + asof.IssueAtCut("(entry.kept->>'issue_key')", "now()") + ` from (select $1::jsonb as kept offset 0) entry`, []any{`{"issue_key":"SRCH-1"}`}},
	} {
		if scans := unsearched(read.name, read.statement, read.arguments...); len(scans) != 0 {
			t.Errorf("%s reads issues with no index condition as %s: %v", read.name, store.RequestRole, scans)
		}
	}
	for name, statement := range map[string]string{
		"a computed key": `select i.title from asks a left join artifacts ar on ar.id = a.artifact_id join issues i on i.key = coalesce(a.issue_key, ar.issue_key)`,
		"a text match":   `select title from issues where search @@ plainto_tsquery('english', 'astrolabe')`,
	} {
		if scans := unsearched(name, statement); len(scans) == 0 {
			t.Errorf("%s compared in the statement itself reads issues by an index condition as %s: this test sees no lost search", name, store.RequestRole)
		}
	}
}
