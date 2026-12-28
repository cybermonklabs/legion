package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// TestTheRelatedItemsAreLookedUpOneByOne holds each statement that finds the related items of a write to a number of shared
// buffers for each item that it looks up, in a small project and in a larger one. PostgreSQL expects a thousand keys of a
// search function whatever it finds, so a plan that joins them to a table reads all of that table, and a write then costs
// more with each item of the project. The statements are planned without their values, as on a connection of the server
// that has run them before.
func TestTheRelatedItemsAreLookedUpOneByOne(t *testing.T) {
	t.Parallel()
	const buffersEachItem, buffersOfAStatement = 40, 150
	for _, written := range []int{500, 2000} {
		t.Run(fmt.Sprintf("%d items of each kind", written), func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			handler, database := newTestHandlerWithStore(t)
			createInteractionIssue(t, handler, "KEYS", "Routine survey", "Routine notes")
			const (
				author = `'{"kind":"user","id":"alice"}'`
				text   = `case when n <= 5 then 'astrolabium ' else '' end || (select string_agg(md5(n || '-' || w), ' ') from generate_series(1, 30) w)`
				rows   = ` from generate_series(1, $1::int) n`
			)
			for _, statement := range []string{
				`insert into issues (key, project_key, number, title, created_by, rank) select 'KEYS-' || (n + 1), 'KEYS', n + 1, ` + text + `, ` + author + `, 'U' || n` + rows,
				`insert into comments (issue_key, author, body) select 'KEYS-' || (n + 1), ` + author + `, ` + text + rows,
				`insert into asks (issue_key, author, question) select 'KEYS-' || (n + 1), ` + author + `, case when n <= 5 then 'gnomon ' else '' end || ` + text + rows,
				`insert into messages (issue_key, author, body) select 'KEYS-' || (n + 1), ` + author + `, ` + text + rows,
				`with sheet as (insert into artifacts (project_key, slug, name, kind, created_by) select 'KEYS', 'sheet-' || n, 'Sheet ' || n, 'doc', ` + author + rows + ` returning id, slug)
				 insert into artifact_versions (artifact_id, number, markdown, authors)
				 select sheet.id, 1, ` + text + `, '[]' from sheet cross join lateral (select split_part(sheet.slug, '-', 2)::int as n) sheet_number`,
			} {
				seedExec(t, database, "the project's items", statement, written)
			}
			if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze issues, comments, asks, messages, artifacts, document_search"); err != nil {
				t.Fatalf("analyze the project's items: %v", err)
			}
			viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor("alice"))
			if err != nil {
				t.Fatalf("resolve what alice may read: %v", err)
			}
			related := func(excluding ...any) []any {
				arguments := append([]any{"'astrolabium'", "KEYS", suggestionSearchDepth, "astrolabium", headlineOptions, 0,
					contracts.SearchKindDepth, searchFusionK, []string{"astrolabium"}, []float64{2.5}}, excluding...)
				return appendSearchOrigins(ctx, append(arguments, refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(viewer)), false)
			}
			reader := []string{`select set_config('dispatch.viewer_sees', 'KEYS', true), set_config('dispatch.viewer_open', 'true', true), set_config('dispatch.viewer_person', 'alice', true)`}
			for _, found := range []struct {
				name, sql string
				arguments []any
				items     int
			}{
				{"the related items", relatedKeywordQuery, related(), 25},
				{"the related items beside the written one", relatedKeywordExcludingQuery, related([]string{"KEYS-1"}), 25},
				{"the probe of a word that only questions hold", relatedProbeSQL, []any{"KEYS", []string{"gnomon"}, "KEYS-1", nil}, 1},
			} {
				connection, err := database.Pool.Acquire(ctx)
				if err != nil {
					t.Fatalf("acquire a connection for %s: %v", found.name, err)
				}
				defer connection.Release()
				statement := planCorpusStatement{name: found.name, sql: found.sql, arguments: found.arguments, asSent: true, scan: reader}
				readPlanCorpusStatement(t, connection, found.name+" before the measured read", statement, found.sql, "generic")
				reads := readPlanCorpusStatement(t, connection, found.name, statement, found.sql, "generic")
				bound := buffersOfAStatement + buffersEachItem*found.items
				t.Logf("%s: %d shared buffers, at most %d", found.name, reads.buffers, bound)
				if reads.buffers > bound {
					t.Errorf("%s read %d shared buffers for %d found items, want at most %d", found.name, reads.buffers, found.items, bound)
					for _, node := range reads.nodes {
						if node.own > 50 {
							t.Log(node.line)
						}
					}
				}
			}
		})
	}
}
