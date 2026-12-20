package api

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// meaningCopyStep is one statement of a write the tests below make on each of their two databases,
// with the rows it must write: -1 where the count is the statement's own business.
type meaningCopyStep struct {
	statement string
	rows      int64
}

// runMeaningCopySteps runs steps through exec, failing t on an error or on a count other than a
// step's own.
func runMeaningCopySteps(t *testing.T, exec func(string) (pgconn.CommandTag, error), steps []meaningCopyStep) {
	t.Helper()
	for _, step := range steps {
		tag, err := exec(step.statement)
		if err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(step.statement), err)
		}
		if step.rows >= 0 && tag.RowsAffected() != step.rows {
			t.Fatalf("%s wrote %d rows, want %d", strings.TrimSpace(step.statement), tag.RowsAffected(), step.rows)
		}
	}
}

// inOneTransaction runs steps in one transaction of database's, committed after the last.
func inOneTransaction(t *testing.T, database *store.Store, steps []meaningCopyStep) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	runMeaningCopySteps(t, func(statement string) (pgconn.CommandTag, error) { return tx.Exec(ctx, statement) }, steps)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// meaningCopyRows reads query's rows, each one text column, in its order.
func meaningCopyRows(t *testing.T, database *store.Store, query string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	var read []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("read a row of %s: %v", query, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return read
}

// TestTheCorpusCopyIntoMeaningVectorsWritesWhatTheSyncTriggersWrite holds searchResultsMeaningCopy,
// which writeSearchResultsCorpus runs with embeddings' two per-row copy triggers off, to what those
// triggers write: the same windows written on two databases, one with the triggers on and one as
// the corpus writes them, leave the same meaning_vectors rows. The issues' windows are set by an
// update and the other kinds' are inserted, as the corpus writes them. Among them are an issue's
// window in each of two projects and one window of each other kind whose owner stands in a project,
// which each get a copy; and a window of a deleted message, a window of a comment that does not
// exist and an issue's window with no vector, which get none.
func TestTheCorpusCopyIntoMeaningVectorsWritesWhatTheSyncTriggersWrite(t *testing.T) {
	t.Parallel()
	const (
		document = "a0000000-0000-4000-8000-000000000001"
		comment  = "c0000000-0000-4000-8000-000000000001"
		ask      = "b0000000-0000-4000-8000-000000000001"
		message  = "d0000000-0000-4000-8000-000000000001"
		deleted  = "d0000000-0000-4000-8000-000000000002"
		missing  = "e0000000-0000-4000-8000-000000000009"
	)
	sources := []meaningCopyStep{
		{`insert into projects (key, name, default_assignee) values ('MVCA', 'Copy A', 'alice'), ('MVCB', 'Copy B', 'alice')`, 2},
		{`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('MVCA-1', 'MVCA', 1, 'Wombat census', 'todo', '{"kind":"user","id":"alice"}', 'U1'),
			       ('MVCA-2', 'MVCA', 2, 'Wombat count', 'todo', '{"kind":"user","id":"bob"}', 'U2'),
			       ('MVCB-1', 'MVCB', 1, 'Wombat survey', 'todo', '{"kind":"user","id":"bob"}', 'U3')`, 3},
		{`insert into artifacts (id, project_key, issue_key, slug, name, kind, created_by)
			values ('` + document + `', 'MVCA', 'MVCA-1', 'ibex-notes', 'Ibex notes.md', 'doc', '{"kind":"user","id":"alice"}')`, 1},
		{`insert into comments (id, issue_key, author, body) values ('` + comment + `', 'MVCA-1', '{"kind":"user","id":"bob"}', 'An okapi sighting.')`, 1},
		{`insert into asks (id, issue_key, author, question) values ('` + ask + `', 'MVCA-1', '{"kind":"user","id":"alice"}', 'A quokka count?')`, 1},
		{`insert into messages (id, issue_key, author, body, deleted_at)
			values ('` + message + `', 'MVCA-1', '{"kind":"user","id":"alice"}', 'A tapir sighting.', null),
			       ('` + deleted + `', 'MVCA-1', '{"kind":"user","id":"alice"}', 'A deleted tapir sighting.', now())`, 2},
	}
	windows := []meaningCopyStep{
		{`update embeddings set embedded_hash = content_hash, model = 'copy-model', embedded_at = now(),
			embedding = ` + searchResultsVectorSQL("0", "case id when 'MVCA-1' then 1 else 2 end") + `
			where kind = 'issue' and id in ('MVCA-1', 'MVCB-1')`, 2},
		{`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'A window of ' || w.id, md5(w.id), md5(w.id), 'copy-model', ` + searchResultsVectorSQL("w.dimension", "w.n") + `, now(), array['b1']
			from (values ('document_block', '` + document + `#b1', 1, 3), ('comment_block', 'comment/` + comment + `#b1', 2, 4),
			             ('ask_part', 'ask/` + ask + `#b1', 3, 5), ('message_block', 'message/` + message + `#b1', 4, 6),
			             ('message_block', 'message/` + deleted + `#b1', 4, 7), ('comment_block', 'comment/` + missing + `#b1', 2, 8)
			) w(kind, id, dimension, n)`, 6},
	}
	const copies = `select project_key || ' ' || kind || ' ' || id || ' ' || owner_id || ' ' || coalesce(author_kind, '-') || ' ' ||
		model || ' ' || md5(embedding::text) from meaning_vectors order by project_key, kind, id`

	withTriggers := storetest.Open(t)
	runMeaningCopySteps(t, func(statement string) (pgconn.CommandTag, error) {
		return withTriggers.Pool.Exec(context.Background(), statement)
	}, append(slices.Clone(sources), windows...))

	bulk := storetest.Open(t)
	runMeaningCopySteps(t, func(statement string) (pgconn.CommandTag, error) {
		return bulk.Pool.Exec(context.Background(), statement)
	}, sources)
	inOneTransaction(t, bulk, slices.Concat(
		[]meaningCopyStep{{`alter table embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`, -1}},
		windows,
		[]meaningCopyStep{
			{searchResultsMeaningCopy, -1},
			{`alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, -1},
		}))

	want := meaningCopyRows(t, withTriggers, copies)
	if got := meaningCopyRows(t, bulk, copies); !slices.Equal(got, want) {
		t.Fatalf("the corpus's copy wrote\n%s\nwhere the triggers write\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var copied []string
	for _, row := range want {
		fields := strings.Fields(row)
		copied = append(copied, strings.Join(fields[:3], " "))
	}
	if wantCopied := []string{
		"MVCA ask_part ask/" + ask + "#b1",
		"MVCA comment_block comment/" + comment + "#b1",
		"MVCA document_block " + document + "#b1",
		"MVCA issue MVCA-1",
		"MVCA message_block message/" + message + "#b1",
		"MVCB issue MVCB-1",
	}; !slices.Equal(copied, wantCopied) {
		t.Fatalf("the triggers copied %v, want %v: the fixture no longer holds the windows this test compares", copied, wantCopied)
	}
}

// TestTheBulkIssueInsertQueuesTheOwnerRepairsItsTriggerQueues holds cutBulkOwnerRepairs, which
// cutBulk.write runs with meaning_vectors_issue_insert off, to what that trigger queues: the same
// issues inserted on two databases, one with the trigger on and one as the bulk writes them, leave
// the same owner repairs. Before its issue exists, one window holds a vector and a model, one a
// vector and no model, one neither, and the fourth issue has no window, so only the first is
// queued.
func TestTheBulkIssueInsertQueuesTheOwnerRepairsItsTriggerQueues(t *testing.T) {
	t.Parallel()
	windows := []meaningCopyStep{
		{`insert into projects (key, name, default_assignee) values ('MVQ', 'Queue', 'alice')`, 1},
		{`insert into embeddings (kind, id, text_snapshot, content_hash, model, embedding, embedded_at)
			values ('issue', 'MVQ-1', 'A window', 'v1', 'copy-model', ` + searchResultsVectorSQL("0", "1") + `, now()),
			       ('issue', 'MVQ-2', 'A window', 'v1', null, ` + searchResultsVectorSQL("0", "2") + `, now()),
			       ('issue', 'MVQ-3', 'A window', 'v1', null, null, null)`, 3},
		// The embedded window of an issue that does not exist yet queues its owner itself
		// (meaning_vectors_sync); only what the issues' insert queues is compared.
		{`delete from meaning_vectors_owner_repairs`, -1},
	}
	const insert = `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'MVQ-' || n, 'MVQ', n, 'Issue ' || n, 'todo', '{"kind":"user","id":"alice"}', lpad(n::text, 12, '0')
		from generate_series(1, 4) n`
	const repairs = `select kind || ' ' || owner_id from meaning_vectors_owner_repairs order by kind, owner_id`

	withTrigger := storetest.Open(t)
	runMeaningCopySteps(t, func(statement string) (pgconn.CommandTag, error) {
		return withTrigger.Pool.Exec(context.Background(), statement)
	}, append(slices.Clone(windows), meaningCopyStep{insert, 4}))

	bulk := storetest.Open(t)
	runMeaningCopySteps(t, func(statement string) (pgconn.CommandTag, error) {
		return bulk.Pool.Exec(context.Background(), statement)
	}, windows)
	// As in cutBulk.write, the two deferred insert triggers go off with it: ALTER TABLE refuses a
	// table whose transaction holds pending trigger events, and their rows are not compared here.
	inOneTransaction(t, bulk, []meaningCopyStep{
		{`alter table issues disable trigger issues_issue_resolved_insert, disable trigger issues_priority_members_insert,
			disable trigger meaning_vectors_issue_insert`, -1},
		{insert, 4},
		{cutBulkOwnerRepairs(`array(select 'MVQ-' || n from generate_series(1, 4) n)`), -1},
		{`alter table issues enable trigger issues_issue_resolved_insert, enable trigger issues_priority_members_insert,
			enable trigger meaning_vectors_issue_insert`, -1},
	})

	want := meaningCopyRows(t, withTrigger, repairs)
	if got := meaningCopyRows(t, bulk, repairs); !slices.Equal(got, want) {
		t.Fatalf("the bulk queued %v where the trigger queues %v", got, want)
	}
	if wantQueued := []string{"issue MVQ-1"}; !slices.Equal(want, wantQueued) {
		t.Fatalf("the trigger queued %v, want %v: the fixture no longer holds the windows this test compares", want, wantQueued)
	}
}
