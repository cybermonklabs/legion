package api

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var asOfCorpusDerived = []string{
	"projects", "issues", "artifacts", "artifact_versions", "artifact_version_counts", "document_search", "events",
	"issue_sessions", "asks", "comments", "messages", "agent_activity", "user_agent_unread", "comment_anchor_artifacts",
	"comment_scope_facts", "comment_scope_dependencies",
}

func deriveAsOfCorpus(t *testing.T, database *store.Store) (bool, map[string]int64) {
	t.Helper()
	var filled, copied bool
	if err := database.Pool.QueryRow(t.Context(), `select exists (select from public.events), to_regclass('corpus.events') is not null`).Scan(&filled, &copied); err != nil {
		t.Fatalf("read whether the copy is derived: %v", err)
	}
	if !copied {
		return false, nil
	}
	if filled {
		fillReusedAsOfCorpus(t, database)
	} else {
		deriveAsOfCorpusWith(t, database, asOfCorpusDerivation(t))
	}
	return true, countAsOfCorpus(t, database)
}

func asOfCorpusDerivation(t *testing.T) string {
	t.Helper()
	statements, err := os.ReadFile("testdata/asof_corpus_derive.test.sql")
	if err != nil {
		t.Fatalf("read the derivation: %v", err)
	}
	return string(statements)
}

func deriveAsOfCorpusWith(t *testing.T, database *store.Store, statements string) {
	t.Helper()
	ctx := t.Context()
	started := time.Now()
	if _, err := database.Pool.Exec(ctx, statements); err != nil {
		t.Fatalf("derive the present tables from the copy: %v", err)
	}
	t.Logf("derived the present tables from corpus.events in %v", time.Since(started).Round(time.Millisecond))
	started = time.Now()
	passed, err := database.FillCommentScopeFacts(ctx)
	if err != nil {
		t.Fatalf("fill comment_scope_facts on the derived copy: %v", err)
	}
	t.Logf("filled comment_scope_facts on the derived copy: %d comments in %v", passed, time.Since(started).Round(time.Millisecond))
	started = time.Now()
	for _, table := range asOfCorpusDerived {
		if err := testdb.ExecSetupMaintenance(ctx, database.Pool, "vacuum analyze public."+table); err != nil {
			t.Fatalf("vacuum public.%s: %v", table, err)
		}
	}
	t.Logf("vacuumed the derived tables in %v", time.Since(started).Round(time.Millisecond))
}

func fillReusedAsOfCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	for _, fill := range []struct {
		tables []string
		run    func(context.Context) (int64, error)
	}{
		{[]string{"issue_sessions"}, database.FillIssueSessions},
		{[]string{"agent_activity"}, database.FillAgentProjection},
		{[]string{"user_agent_unread"}, database.FillUserAgentUnread},
		{[]string{"comment_anchor_artifacts"}, database.FillCommentAnchorArtifacts},
		{[]string{"comment_scope_facts", "comment_scope_dependencies"}, database.FillCommentScopeFacts},
	} {
		filled := strings.Join(fill.tables, " and ")
		started := time.Now()
		written, err := fill.run(t.Context())
		if err != nil {
			t.Fatalf("fill %s on the copy an earlier run derived: %v", filled, err)
		}
		for _, table := range fill.tables {
			if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, "vacuum analyze public."+table); err != nil {
				t.Fatalf("vacuum public.%s: %v", table, err)
			}
		}
		t.Logf("filled %s on the copy an earlier run derived: %d rows in %v", filled, written, time.Since(started).Round(time.Millisecond))
	}
}

func countAsOfCorpus(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64, len(asOfCorpusDerived))
	lines := make([]string, 0, len(asOfCorpusDerived))
	for _, table := range asOfCorpusDerived {
		var rows int64
		if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
			t.Fatalf("count public.%s: %v", table, err)
		}
		counts[table] = rows
		lines = append(lines, fmt.Sprintf("%s %d", table, rows))
	}
	t.Logf("tables derived from the copy of the event log (testdata/asof_corpus_derive.test.sql), with their rows: %s",
		strings.Join(lines, ", "))
	return counts
}

const asOfCorpusDeriveRowName = "the as-of corpus derivation (testdata/asof_corpus_derive.test.sql)"

func deriveSmallAsOfCorpus(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		create schema corpus;
		create table corpus.events (
			id bigint primary key,
			issue_key text,
			artifact_id uuid,
			project text,
			seq integer,
			type text not null,
			actor jsonb not null,
			payload jsonb not null,
			created_at timestamptz not null
		)`); err != nil {
		t.Fatalf("create corpus.events: %v", err)
	}
	const (
		specID     = "11111111-1111-4111-8111-111111111111"
		commentID  = "22222222-2222-4222-8222-222222222222"
		anchoredID = "33333333-3333-4333-8333-333333333333"
		askID      = "44444444-4444-4444-8444-444444444444"
		rootMsgID  = "55555555-5555-4555-8555-555555555555"
		replyMsgID = "66666666-6666-4666-8666-666666666666"
		quietMsgID = "77777777-7777-4777-8777-777777777777"
	)
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)
	type corpusEvent struct {
		id        int64
		issueKey  any
		project   any
		seq       int
		eventType string
		actor     string
		payload   string
		at        time.Time
	}
	seed := []corpusEvent{
		{
			id: 1, project: "TEST", seq: 1, eventType: "project.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"key":"TEST","name":"Test"}`,
			at:      base,
		},
		{
			id: 2, issueKey: "TEST-1", project: "TEST", seq: 1, eventType: "issue.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"key":"TEST-1","number":1,"title":"Corpus issue","status":"open","primary_artifact_id":"` + specID + `"}`,
			at:      base.Add(time.Minute),
		},
		{
			id: 3, issueKey: "TEST-1", project: "TEST", seq: 2, eventType: "comment.created",
			actor:   `{"kind":"session","id":"ses-corpus-1"}`,
			payload: `{"id":"` + commentID + `","author":{"kind":"session","id":"ses-corpus-1"},"body":"Session note"}`,
			at:      base.Add(2 * time.Minute),
		},
		{
			id: 4, issueKey: "TEST-1", project: "TEST", seq: 3, eventType: "comment.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"id":"` + anchoredID + `","author":{"kind":"user","id":"alice"},"body":"Anchored note","anchor":{"artifact_id":"` + specID + `","quote":"Context","version":1}}`,
			at:      base.Add(3 * time.Minute),
		},
		{
			id: 5, issueKey: "TEST-1", project: "TEST", seq: 4, eventType: "ask.opened",
			actor:   `{"kind":"session","id":"ses-corpus-1"}`,
			payload: `{"id":"` + askID + `","author":{"kind":"session","id":"ses-corpus-1"},"question":"Proceed?","state":"open"}`,
			at:      base.Add(4 * time.Minute),
		},
		{
			id: 6, seq: 0, eventType: "message.created",
			actor:   `{"kind":"user","id":"alice"}`,
			payload: `{"id":"` + rootMsgID + `","author":{"kind":"user","id":"alice"},"body":"Status?","target":"session:ses-corpus-2"}`,
			at:      base.Add(5 * time.Minute),
		},
		{
			id: 7, seq: 0, eventType: "message.answered",
			actor:   `{"kind":"session","id":"ses-corpus-2"}`,
			payload: `{"id":"` + replyMsgID + `","author":{"kind":"session","id":"ses-corpus-2"},"body":"All clear","target":"session:ses-corpus-2","in_reply_to":"` + rootMsgID + `"}`,
			at:      base.Add(6 * time.Minute),
		},
		{
			id: 8, seq: 0, eventType: "message.created",
			actor:   `{"kind":"user","id":"bob"}`,
			payload: `{"id":"` + quietMsgID + `","author":{"kind":"user","id":"bob"},"body":"Ping","target":"session:ses-corpus-1"}`,
			at:      base.Add(7 * time.Minute),
		},
	}
	for _, event := range seed {
		if _, err := database.Pool.Exec(ctx, `
			insert into corpus.events (id, issue_key, artifact_id, project, seq, type, actor, payload, created_at)
			values ($1, $2, null, $3, $4, $5, $6::jsonb, $7::jsonb, $8)
		`, event.id, event.issueKey, event.project, event.seq, event.eventType, event.actor, event.payload, event.at); err != nil {
			t.Fatalf("seed corpus.events row %d (%s): %v", event.id, event.eventType, err)
		}
	}
	if derived, _ := deriveAsOfCorpus(t, database); !derived {
		t.Fatalf("deriveAsOfCorpus reported false on a database holding corpus.events")
	}
	return database
}

func requireFillCursorEmpty(t *testing.T, database *store.Store, table string) {
	t.Helper()
	var rows int
	if err := database.Pool.QueryRow(t.Context(), "select count(*) from public."+table).Scan(&rows); err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	if rows != 0 {
		t.Fatalf("%s holds %d cursor row(s), want 0 after the derivation filled its kept value", table, rows)
	}
}

func TestTheDerivedCorpusKeepsEveryCommentsScope(t *testing.T) {
	t.Parallel()
	database := deriveSmallAsOfCorpus(t)
	requireScopes := func(when string) {
		t.Helper()
		var facts, dependencies []string
		if err := database.Pool.QueryRow(t.Context(), `select
			(select array_agg(concat_ws(' ', comment_id, document_id, author_key, blocked) order by comment_id) from public.comment_scope_facts),
			(select array_agg(concat_ws(' ', comment_id, dependency) order by comment_id, dependency) from public.comment_scope_dependencies)`).Scan(&facts, &dependencies); err != nil {
			t.Fatalf("%s: read the scope facts: %v", when, err)
		}
		if want := []string{
			"22222222-2222-4222-8222-222222222222 11111111-1111-4111-8111-111111111111 f",
			"33333333-3333-4333-8333-333333333333 11111111-1111-4111-8111-111111111111 f",
		}; !slices.Equal(facts, want) {
			t.Fatalf("%s: scope facts = %q, want %q", when, facts, want)
		}
		if want := []string{
			"22222222-2222-4222-8222-222222222222 comment/22222222-2222-4222-8222-222222222222",
			"22222222-2222-4222-8222-222222222222 spec/TEST-1",
			"33333333-3333-4333-8333-333333333333 comment/33333333-3333-4333-8333-333333333333",
		}; !slices.Equal(dependencies, want) {
			t.Fatalf("%s: scope dependencies = %q, want %q", when, dependencies, want)
		}
		requireFillCursorEmpty(t, database, "comment_scope_facts_fill")
	}
	requireScopes("a fresh derivation")

	execAll(t, database.Pool, "owe the scope fill on the derived copy",
		`delete from comment_scope_facts`,
		`delete from comment_scope_dependencies`,
		`insert into comment_scope_facts_fill default values`)
	derived, counts := deriveAsOfCorpus(t, database)
	if !derived || counts["comment_scope_facts"] != 2 || counts["comment_scope_dependencies"] != 3 {
		t.Fatalf("the reused copy reports derived %v with %d facts and %d dependencies, want true with 2 and 3",
			derived, counts["comment_scope_facts"], counts["comment_scope_dependencies"])
	}
	requireScopes("a reused copy")
}
