//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func BoundAtCut(t testing.TB, statement string, cut asof.Cut) string {
	t.Helper()
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind a statement to the cut %s: %v", cut, err)
	}
	return bound
}

func CreateAtCutIssue(t *testing.T, handler http.Handler, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title}
	maps.Copy(body, fields)
	return AsOfIssue(t, handler, body).Key
}

func CutAfterSettling(t *testing.T, database *store.Store, settle func()) asof.Cut {
	t.Helper()
	settle()
	cut := DatabaseCut(t, database)
	AwaitDatabasePast(t, database, cut.Time())
	return cut
}

func SharedBlocks(t testing.TB, database *store.Store, statement string, arguments ...any) (float64, json.RawMessage) {
	t.Helper()
	explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	plan := explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	top := explaintest.Nodes(t, plan)[0]
	return top.SharedHitBlocks + top.SharedReadBlocks, plan
}

type CutBulkStatement struct {
	Text      string
	Arguments []any
}

func RunCutBulk(t *testing.T, database *store.Store, what string, statements []CutBulkStatement) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	record := func(phase string, index int) {
		now := time.Now()
		if t.Name() == "TestAListAtACutBuildsNoIssueThatNobodyTouched" {
			t.Logf("fixture-phase bulk %q %s %d %.6f", what, phase, index, now.Sub(started).Seconds())
		}
		started = now
	}
	tx, err := database.Pool.Begin(ctx)
	record("begin", 0)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`)
	record("statement-timeout", 0)
	if err != nil {
		t.Fatalf("turn the statement_timeout of %s off: %v", what, err)
	}
	for index, statement := range statements {
		_, err := tx.Exec(ctx, statement.Text, statement.Arguments...)
		record("statement", index+1)
		if err != nil {
			t.Fatalf("%s: %v\n%s", what, err, statement.Text)
		}
	}
	if t.Name() == "TestAListAtACutBuildsNoIssueThatNobodyTouched" {
		err = issuelistseed.ProfileSeedCommit(ctx, database.Pool, tx, what, t.Logf)
	} else {
		err = tx.Commit(ctx)
	}
	record("commit", 0)
	if err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
}

// CutBulkInsert also turns off search_coverage_embeddings_insert, which refreshes the search
// coverage row of each issue one at a time (search_coverage_issue_refresh): the tests that write
// through it read no search coverage table.
func CutBulkInsert(insert CutBulkStatement, keys string) []CutBulkStatement {
	return []CutBulkStatement{
		{`alter table embeddings disable trigger search_coverage_embeddings_insert`, nil},
		{`alter table issues disable trigger issues_issue_resolved_insert, disable trigger issues_priority_members_insert,
			disable trigger meaning_vectors_issue_insert, disable trigger task_progress_owe_issues,
			disable trigger issues_embeddings_enqueue, disable trigger search_coverage_issues_rows`, nil},
		insert,
		{EnqueueIssueEmbeddings(keys), nil},
		{cutBulkOwnerRepairs(keys), nil},
		{`alter table issues enable trigger issues_issue_resolved_insert, enable trigger issues_priority_members_insert,
			enable trigger meaning_vectors_issue_insert, enable trigger task_progress_owe_issues,
			enable trigger issues_embeddings_enqueue, enable trigger search_coverage_issues_rows`, nil},
		{`alter table embeddings enable trigger search_coverage_embeddings_insert`, nil},
	}
}

// EnqueueIssueEmbeddings returns the statement that writes the embeddings rows
// issues_embeddings_enqueue writes, for a bulk insert that turns that trigger off. keys is the SQL
// expression of the issues' keys, a text[].
func EnqueueIssueEmbeddings(keys string) string {
	return `with enqueued as (
			insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			select 'issue', i.key, text.snapshot, encode(sha256(convert_to(text.snapshot, 'UTF8')), 'hex'), i.project_key
			from issues i
			cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as snapshot) text
			where i.key = any(` + keys + `)
			returning 1
		)
		select pg_notify('dispatch_embeddings', '') where exists (select from enqueued)`
}

func cutBulkOwnerRepairs(keys string) string {
	return `select public.meaning_vectors_queue_owner_if_source('issue', e.id) from public.embeddings e
		where e.kind = 'issue' and e.id = any(` + keys + `) and e.embedding is not null and e.model is not null`
}
