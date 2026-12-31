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

// RunCutBulk writes one fixture batch per transaction. It omits controller feeds when no
// controller is published. The publication_revision predicate in events_controller_feed()
// (20261231044551_controller_feeds.up.sql) then leaves its feed and project sequence writes
// with no rows to process.
func RunCutBulk(t *testing.T, database *store.Store, what string, statements []CutBulkStatement) {
	t.Helper()
	runCutBulk(t, database, what, statements, true)
}

// RunCutBulkWithControllerFeeds writes the reference fixture through the normal triggers for
// comparison with RunCutBulk.
func RunCutBulkWithControllerFeeds(t *testing.T, database *store.Store, what string, statements []CutBulkStatement) {
	t.Helper()
	runCutBulk(t, database, what, statements, false)
}

func runCutBulk(t *testing.T, database *store.Store, what string, statements []CutBulkStatement, canSkipFeeds bool) {
	t.Helper()
	ctx := t.Context()
	observe := t.Name() == "TestAListAtACutBuildsNoIssueThatNobodyTouched"
	started := time.Now()
	record := func(phase string, index int) {
		if observe {
			now := time.Now()
			t.Logf("fixture-phase bulk %q %s %d %.6f", what, phase, index, now.Sub(started).Seconds())
			started = now
		}
	}
	tx, err := database.Pool.Begin(ctx)
	record("begin", 0)
	if err != nil {
		t.Fatalf("begin %s: %v", what, err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the statement_timeout of %s off: %v", what, err)
	}
	record("statement-timeout", 0)
	const publishedController = `exists (
		select 1 from public.project_controllers where publication_revision is not null
	)`
	const feedTriggersEnabled = `(
		select count(*) = 2 from pg_catalog.pg_trigger
		where tgrelid = 'public.events'::regclass
		  and tgname in ('events_controller_feed_lock', 'events_controller_feed')
		  and tgenabled = 'O'
	)`
	var enabled bool
	if err := tx.QueryRow(ctx, `select `+feedTriggersEnabled).Scan(&enabled); err != nil {
		t.Fatalf("read the controller-feed triggers before %s: %v", what, err)
	}
	if !enabled {
		t.Fatalf("controller-feed triggers must be enabled before %s", what)
	}
	skipFeeds := false
	if canSkipFeeds {
		if _, err := tx.Exec(ctx, `lock table public.project_controllers in share mode`); err != nil {
			t.Fatalf("lock controller publications for %s: %v", what, err)
		}
		var published bool
		if err := tx.QueryRow(ctx, `select `+publishedController).Scan(&published); err != nil {
			t.Fatalf("check for published controllers before %s: %v", what, err)
		}
		skipFeeds = !published
	}
	if skipFeeds {
		if _, err := tx.Exec(ctx, `alter table public.events
			disable trigger events_controller_feed_lock, disable trigger events_controller_feed`); err != nil {
			t.Fatalf("pause controller-feed triggers for %s: %v", what, err)
		}
	}
	if skipFeeds {
		record("feed-pause", 0)
	} else {
		record("feed-normal", 0)
	}
	for index, statement := range statements {
		if _, err := tx.Exec(ctx, statement.Text, statement.Arguments...); err != nil {
			t.Fatalf("%s: %v\n%s", what, err, statement.Text)
		}
		record("statement", index+1)
	}
	if skipFeeds {
		if _, err := tx.Exec(ctx, `set constraints all immediate`); err != nil {
			t.Fatalf("flush deferred triggers for %s: %v", what, err)
		}
		record("constraint-flush", 0)
		var published bool
		if err := tx.QueryRow(ctx, `select `+publishedController).Scan(&published); err != nil {
			t.Fatalf("check for published controllers after %s: %v", what, err)
		}
		if published {
			t.Fatalf("controller published while controller-feed triggers were paused for %s", what)
		}
		if _, err := tx.Exec(ctx, `alter table public.events
			enable trigger events_controller_feed_lock, enable trigger events_controller_feed`); err != nil {
			t.Fatalf("restore controller-feed triggers after %s: %v", what, err)
		}
	}
	if err := tx.QueryRow(ctx, `select `+feedTriggersEnabled).Scan(&enabled); err != nil {
		t.Fatalf("read the controller-feed triggers after %s: %v", what, err)
	}
	if !enabled {
		t.Fatalf("controller-feed triggers must be enabled after %s", what)
	}
	record("trigger-check-and-restoration", 0)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s: %v", what, err)
	}
	record("commit", 0)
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
