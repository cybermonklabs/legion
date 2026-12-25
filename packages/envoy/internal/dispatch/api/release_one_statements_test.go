//go:build !race

package api

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The statements of release 1 are read off pg_stat_statements, which only api_pg_stat_test's
// Postgres (//bazel/postgres:server_pg_stat) preloads, so this file is out of the race build and
// that part runs its one test.

// messageTableNames matches a statement's text that names a message table or column, as a whole
// word: what the drop of release 2 removes, and what no statement of release 1 may read or write.
var messageTableNames = regexp.MustCompile(`\b(messages|message_deliveries|message_blocks|message_block_state|message_block_refs|message_send_request_keys|user_agent_thread_dismissed|question_message|message_id)\b`)

// sqlComments matches a comment in a statement's text, which names nothing the statement reads.
var sqlComments = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?\*/`)

// messageReadingObjects are the stored functions and views the server's statements call that read
// a message table at the base, with the release that replaces each: pg_stat_statements counts
// only the statements a client sends (track = 'top'), so a read inside one of them is none of
// its statements, and this list names each.
var messageReadingObjects = map[string]string{
	"meaning_vectors_owner": "release 2, the drop, which gives it a body that reads comments alone",
	"graph_edges":           "release 2, the drop, which gives the view comment arms alone",
}

// TestReleaseOneSendsNoStatementThatNamesAMessageTable runs every writer of postWriters, every
// reader of postReaders and one pass of each background job on a server whose database holds a
// moved post of each shape, and fails on each statement the database counted for them whose text
// names a message table or column: release 1 reads no message table, which the drop of release 2
// needs. The seed and the audit run first, and the database's own counts are reset after them;
// the stored functions and views a statement calls are listed (messageReadingObjects) and held
// to still reading a message table. A statement the rig sends in a base process's place while the
// counts run, which holds baseWriteMarker, is none of release 1's and is left out.
func TestReleaseOneSendsNoStatementThatNamesAMessageTable(t *testing.T) {
	// Not parallel: it resets the statements pg_stat_statements counts for its database and reads
	// them back, which a test beside it on the same database would add to.
	rig := newReleaseOneRig(t)
	rig.installAudit(t)
	requireTopStatements(t, rig)
	ctx := context.Background()
	if _, err := rig.database.Pool.Exec(ctx, `
		select pg_stat_statements_reset(0, (select oid from pg_database where datname = current_database()), 0)`); err != nil {
		t.Fatalf("reset this database's statements: %v", err)
	}
	rig.startRelay(t)
	for _, writer := range postWriters {
		t.Run("write "+writer.name(), func(t *testing.T) { writer.drive(t, rig) })
	}
	for _, reader := range postReaders {
		t.Run("read "+reader.name(), func(t *testing.T) {
			reader.read(t, rig, reader.posts.write(t, rig))
			if reader.posts.moved != "" {
				reader.read(t, rig, rig.movedPost(t, reader.posts.moved))
			}
		})
	}
	rig.settleEveryIntent(t)
	t.Run("one pass of each background job", func(t *testing.T) { rig.passEachJob(t) })

	rows, err := rig.database.Pool.Query(ctx, `
		select query from pg_stat_statements
		where dbid = (select oid from pg_database where datname = current_database()) and toplevel`)
	if err != nil {
		t.Fatalf("read this database's statements: %v", err)
	}
	statements, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read this database's statements: %v", err)
	}
	if len(statements) == 0 {
		t.Fatal("pg_stat_statements counted no statement of this database: nothing was read")
	}
	for _, statement := range statements {
		if strings.Contains(statement, baseWriteMarker) {
			continue
		}
		if named := messageTableNames.FindString(sqlComments.ReplaceAllString(statement, "")); named != "" {
			t.Errorf("a statement names %s: %s", named, statement)
		}
	}
	for object, replaced := range messageReadingObjects {
		var body string
		if err := rig.database.Pool.QueryRow(ctx, `
			select coalesce((select string_agg(prosrc, ' ') from pg_proc where proname = $1),
			                (select pg_get_viewdef(c.oid) from pg_class c where c.relname = $1 and c.relkind = 'v'), '')`,
			object).Scan(&body); err != nil {
			t.Fatalf("read the body of %s: %v", object, err)
		}
		if !messageTableNames.MatchString(body) {
			t.Errorf("%s reads no message table now, and messageReadingObjects still names it (replaced by %s)", object, replaced)
		}
	}
}

// requireTopStatements fails t unless the database counts its statements in pg_stat_statements,
// the client's alone (track = 'top'), so a statement a trigger runs is not counted.
func requireTopStatements(t *testing.T, rig *releaseOneRig) {
	t.Helper()
	ctx := context.Background()
	var libraries string
	if err := rig.database.Pool.QueryRow(ctx, "select current_setting('shared_preload_libraries')").Scan(&libraries); err != nil {
		t.Fatalf("read shared_preload_libraries: %v", err)
	}
	if !strings.Contains(libraries, "pg_stat_statements") {
		t.Fatalf("the server does not preload pg_stat_statements (shared_preload_libraries = %q): run this test in api_pg_stat_test", libraries)
	}
	if _, err := rig.database.Pool.Exec(ctx, "create extension if not exists pg_stat_statements"); err != nil {
		t.Fatalf("create pg_stat_statements, which the server preloads: %v", err)
	}
	var track string
	if err := rig.database.Pool.QueryRow(ctx, "select current_setting('pg_stat_statements.track')").Scan(&track); err != nil || track != "top" {
		t.Fatalf("pg_stat_statements.track is %q (%v), want top: a statement a trigger runs would count as one the server sent", track, err)
	}
}

// passEachJob runs one pass of each background job a server runs beside the outbox the rig runs:
// the delivery sweep, the graph census's owed object nodes, the block-index tick, the moved posts'
// tick, the decisions step's boot phase, the reviewer's record of an ask, the keyword fill and the
// search items worker.
func (rig *releaseOneRig) passEachJob(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	if err := rig.served.settleOwedDeliveries(ctx); err != nil {
		t.Errorf("the delivery sweep's pass: %v", err)
	}
	if _, err := graphcensus.WriteOwedObjectNodes(ctx, rig.database, 1); err != nil {
		t.Errorf("the graph census's object nodes: %v", err)
	}
	recorder, ok := rig.served.deps.Docs.(contentWriteRecorder)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want the contentWriteRecorder buildTestServer wraps it in", rig.served.deps.Docs)
	}
	documents := recorder.Service
	if _, err := documents.ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil); err != nil {
		t.Errorf("the block-index tick: %v", err)
	}
	if _, err := documents.ReconcileMovedPosts(ctx); err != nil {
		t.Errorf("the moved posts' tick: %v", err)
	}
	if err := docs.NewDecisionStep(rig.database, "", nil).Boot(ctx); err != nil {
		t.Errorf("the decisions step's boot phase: %v", err)
	}
	subject, err := reviewer.AskSubject(ctx, rig.database, rig.writerAsk(t, rewriteQuestion))
	if err != nil {
		t.Fatalf("the reviewer's subject of an ask: %v", err)
	}
	if _, err := reviewer.BuildRecord(ctx, rig.database, subject); err != nil {
		t.Errorf("the reviewer's record: %v", err)
	}
	if err := textversions.FillToHorizon(ctx, rig.database, events.NewHorizon(rig.database.Pool), versions.HeadForm); err != nil {
		t.Errorf("the keyword fill: %v", err)
	}
	drainSearchItems(t, ctx, rig.database)
}
