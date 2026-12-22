//go:build twobuild

// The storage guard's writes on a database this build's runner migrated at boot over the release
// before's (TestTheContentVersionsMigrationThroughTheRunnerServesTheCapabilityCreatable): the
// guard is the migration's, on the store the deploy migrates, not one storetest builds, so the row
// writes through connections it opens itself, each declaring the schema version it is given
// (store.SchemaVersionSetting) or none, as a process of each build opens its own. The writes are
// those of store's storage guard rows (internal/dispatch/store/storage_guard_test.go), which this
// package cannot import.

package main

import (
	"context"
	"errors"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The migrations of this release the runner applies beside contentVersionsMigration: the read
// floor table, the storage guard, whose file storageGuardMigrationName names, and the four types'
// creation version.
const (
	readFloorsMigration               = 20261221190100
	storageGuardMigration             = 20261221193000
	storageGuardMigrationName         = "20261221193000_document_storage_guard"
	contentVersionsCreatableMigration = 20261221193200
)

// guardConnection is one connection to the database url names that declares version, or no
// version where version is 0, closed when t ends.
func guardConnection(t *testing.T, url string, version int) *pgx.Conn {
	t.Helper()
	config, err := store.ConnConfig(url)
	if err != nil {
		t.Fatalf("read the database's URL: %v", err)
	}
	delete(config.RuntimeParams, store.SchemaVersionSetting)
	if version > 0 {
		config.RuntimeParams[store.SchemaVersionSetting] = strconv.Itoa(version)
	}
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect declaring version %d: %v", version, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// guardSeed writes a row of the document $1 into every table the storage guard guards: version 1, a
// block b1 with its text and its mention of an issue, the document's owed mention of that issue
// (excerpt_version null), a window and its state, and its block index at version 1.
var guardSeed = []string{
	`insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x01')`,
	`insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'snapshot', 1, '\x01')`,
	`insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 1, '\x01')`,
	`insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, E'# Held\n')`,
	`insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1, 'b1', 'GUARD/doc#b1', 'paragraph', 'sum', 'Held', 1, now())`,
	`insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b1', 1, 'Held')`,
	`insert into document_indexed_versions (artifact_id, version) values ($1, 1)`,
	`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1, 'b1', 'GUARD/doc#b1', 'issue', 'GUARD-1', 'mentions', 1)`,
	`insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1::text, 'issue', 'GUARD-1', 'mentions')`,
	`insert into embeddings (kind, id, text_snapshot, content_hash, covers) values ('document_block', $1::text || '#0', 'Held', 'hash', '{b1}')`,
	`insert into embedding_window_states (kind, owner_key, block_state) values ('document_block', $1::text, '1')`,
	`insert into document_block_versions (artifact_id, version, store_version) values ($1, 1, 1)
		on conflict (artifact_id) do update set version = 1, store_version = 1`,
}

// guardWrite is one write the storage guard guards, of table, on a document: an insert on a
// document that holds no row yet, an update or a delete on one that holds guardSeed's rows (onHeld).
// write answers how many rows it wrote.
type guardWrite struct {
	name, table string
	onHeld      bool
	write       func(ctx context.Context, tx pgx.Tx, document string) (int64, error)
}

func guardStatement(table, name, statement string, onHeld bool) guardWrite {
	return guardWrite{name: name, table: table, onHeld: onHeld, write: func(ctx context.Context, tx pgx.Tx, document string) (int64, error) {
		tag, err := tx.Exec(ctx, statement, document)
		return tag.RowsAffected(), err
	}}
}

// guardWrites are the writes the storage guard guards, by table, as its migration lists them, and
// main's record of a document's excerpts over its owed mention row (refs.RecordExcerpts with no
// excerpts, as main's reconciliation runs it on a document it cannot read), which writes the
// mention row's excerpt columns.
func guardWrites() []guardWrite {
	insert := func(table, statement string) guardWrite {
		return guardStatement(table, "insert into "+table, statement, false)
	}
	update := func(table, column, statement string) guardWrite {
		return guardStatement(table, "update of "+table+"."+column, statement, true)
	}
	remove := func(table, statement string) guardWrite {
		return guardStatement(table, "delete from "+table, statement, true)
	}
	return []guardWrite{
		insert("doc_updates", `insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x01')`),
		update("doc_updates", "update", `update doc_updates set update = '\x02' where artifact_id = $1`),
		remove("doc_updates", `delete from doc_updates where artifact_id = $1`),
		insert("doc_snapshots", `insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'snapshot', 1, '\x01')`),
		update("doc_snapshots", "state", `update doc_snapshots set state = '\x02' where artifact_id = $1`),
		insert("doc_checkpoints", `insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, 1, '\x01')`),
		update("doc_checkpoints", "state", `update doc_checkpoints set state = '\x02' where artifact_id = $1`),
		insert("artifact_versions", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 1, E'# Empty\n')`),
		insert("document_blocks", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			values ($1, 'b1', 'GUARD/doc#b1', 'paragraph', 'sum', 'Empty', 1, now())`),
		update("document_blocks", "excerpt", `update document_blocks set excerpt = 'Other' where artifact_id = $1`),
		insert("document_block_texts", `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, 'b1', 1, 'Empty')`),
		insert("document_indexed_versions", `insert into document_indexed_versions (artifact_id, version) values ($1, 1)`),
		insert("block_refs", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1, 'b1', 'GUARD/doc#b1', 'issue', 'GUARD-1', 'mentions', 1)`),
		insert("refs", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1::text, 'issue', 'GUARD-1', 'mentions')`),
		insert("embeddings", `insert into embeddings (kind, id, text_snapshot, content_hash, covers) values ('document_block', $1::text || '#0', 'Empty', 'hash', '{b1}')`),
		insert("embedding_window_states", `insert into embedding_window_states (kind, owner_key, block_state) values ('document_block', $1::text, '1')`),
		guardStatement("document_block_versions", "insert into document_block_versions of a version",
			`insert into document_block_versions (artifact_id, version) values ($1, 1)`, false),
		{name: "main's record of the document's excerpts over its owed mention row (refs.RecordExcerpts)", table: "refs", onHeld: true,
			write: func(ctx context.Context, tx pgx.Tx, document string) (int64, error) {
				if _, err := refs.RecordExcerpts(ctx, tx, document, 1, nil); err != nil {
					return 0, err
				}
				var recorded int64
				err := tx.QueryRow(ctx, `select count(*) from refs where from_kind = 'artifact' and from_id = $1::text and excerpt_version = 1`, document).Scan(&recorded)
				return recorded, err
			}},
	}
}

// guardDocument writes a document of project whose slug is slug through database, and answers its
// id.
func guardDocument(t *testing.T, database *store.Store, project, slug string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ($1, $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}') returning id::text`, project, slug).Scan(&id); err != nil {
		t.Fatalf("write document %s: %v", slug, err)
	}
	return id
}

// guardSeeded writes guardSeed's rows of document through database, and its read floor at floor
// where floor is above 0.
func guardSeeded(t *testing.T, database *store.Store, document string, floor int) {
	t.Helper()
	ctx := context.Background()
	for _, statement := range guardSeed {
		if _, err := database.Pool.Exec(ctx, statement, document); err != nil {
			t.Fatalf("seed %s: %q: %v", document, statement, err)
		}
	}
	guardFloor(t, database, document, floor)
}

func guardFloor(t *testing.T, database *store.Store, document string, floor int) {
	t.Helper()
	if floor == 0 {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `insert into document_read_floors (artifact_id, read_version) values ($1, $2)`, document, floor); err != nil {
		t.Fatalf("give %s its read floor %d: %v", document, floor, err)
	}
}

// storageGuardWrites runs the storage guard's writes on the database url names, which database, a
// store that declares every version, seeds: for a document whose floor is this release's version,
// each of guardWrites from a connection that declares no version and from one that declares lower,
// main's version, is refused with store.StorageGuardRefused naming its table, and from one that
// declares this release's version writes its row; a document with no floor takes each from all
// three. From the undeclared connection, main's owed-mark statement (refs.RebuildMarkStatement, the
// upsert docs' oweDocumentIndexStatement makes for one document) and main's stale-excerpt marking
// (refs.MarkStaleExcerpts, markStaleDocumentStatement for each document) are taken on floored
// documents, the marking setting null the excerpt version of a mention row stamped below the
// document's latest version and raising the freshness of a document whose mention row is stamped at
// its latest version, which the marking's walk lists since it holds a mention; the record of
// a floored document's excerpts with no owed or stale mention row is taken, since it writes only
// the freshness; and an update of a window's claim and vector columns is taken. Each guarded write
// runs in a transaction of its own, rolled back after it, so each meets the rows as seeded.
func storageGuardWrites(t *testing.T, url string, database *store.Store, lower int) {
	t.Helper()
	ctx := context.Background()
	floor := pmdoc.SchemaVersion()
	project := uniqueProjectKey(t, "GRD")
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, 'Guarded', 'alice')`, project); err != nil {
		t.Fatalf("write the project: %v", err)
	}
	undeclared := guardConnection(t, url, 0)
	writers := []struct {
		name     string
		conn     *pgx.Conn
		declared int
	}{
		{"a connection that declares no version", undeclared, 0},
		{"a connection that declares " + strconv.Itoa(lower), guardConnection(t, url, lower), lower},
		{"a connection that declares " + strconv.Itoa(floor), guardConnection(t, url, floor), floor},
	}
	documents := []struct {
		name        string
		floor       int
		held, empty string
	}{
		{name: "a document whose read floor is " + strconv.Itoa(floor), floor: floor},
		{name: "a document with no read floor"},
	}
	for i := range documents {
		document := &documents[i]
		document.held = guardDocument(t, database, project, "held-"+strconv.Itoa(i))
		document.empty = guardDocument(t, database, project, "empty-"+strconv.Itoa(i))
		guardSeeded(t, database, document.held, document.floor)
		guardFloor(t, database, document.empty, document.floor)
	}
	for _, document := range documents {
		for _, writer := range writers {
			refused := writer.declared < document.floor
			for _, write := range guardWrites() {
				target := document.empty
				if write.onHeld {
					target = document.held
				}
				written, err := func() (int64, error) {
					tx, err := writer.conn.Begin(ctx)
					if err != nil {
						return 0, err
					}
					defer func() { _ = tx.Rollback(ctx) }()
					return write.write(ctx, tx, target)
				}()
				var refusal *pgconn.PgError
				isRefusal := errors.As(err, &refusal) && refusal.Code == store.StorageGuardRefused
				switch {
				case refused && (!isRefusal || refusal.TableName != write.table):
					t.Errorf("%s of %s from %s wrote %d rows and answered %v, want the storage guard's refusal (%s) naming %s",
						write.name, document.name, writer.name, written, err, store.StorageGuardRefused, write.table)
				case !refused && (err != nil || written != 1):
					t.Errorf("%s of %s from %s wrote %d rows and answered %v, want one row written", write.name, document.name, writer.name, written, err)
				}
			}
		}
	}

	stale := guardDocument(t, database, project, "stale")
	fresh := guardDocument(t, database, project, "fresh")
	recorded := guardDocument(t, database, project, "recorded")
	for _, document := range []string{stale, fresh, recorded} {
		guardSeeded(t, database, document, 0)
		if _, err := database.Pool.Exec(ctx, `update refs set excerpt_version = 1 where from_kind = 'artifact' and from_id = $1::text`, document); err != nil {
			t.Fatalf("stamp the mention row of %s at version 1: %v", document, err)
		}
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, E'# Held again\n')`, stale); err != nil {
		t.Fatalf("write version 2 of the stale document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number, markdown) values ($1, 2, E'# Fresh again\n')`, fresh); err != nil {
		t.Fatalf("write version 2 of the fresh document: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update refs set excerpt_version = 2 where from_kind = 'artifact' and from_id = $1::text`, fresh); err != nil {
		t.Fatalf("stamp the mention row of the fresh document at its latest version: %v", err)
	}
	for _, document := range []string{stale, fresh, recorded} {
		guardFloor(t, database, document, floor)
	}
	read := func(what, query string, args ...any) string {
		t.Helper()
		var value *string
		err := database.Pool.QueryRow(ctx, query, args...).Scan(&value)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			return "none"
		case err != nil:
			t.Fatalf("read %s: %v", what, err)
		case value == nil:
			return "null"
		}
		return *value
	}
	taken := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Errorf("%s from a connection that declares no version: %v", what, err)
		}
	}

	_, err := undeclared.Exec(ctx, refs.RebuildMarkStatement, refs.BlockIndexMarkingRule)
	taken("main's mark of every document owed a block index", err)
	if version := read("the block index mark", `select coalesce(version::text, 'owed') from document_block_versions where artifact_id = $1`, stale); version != "owed" {
		t.Errorf("the floored document's block index stands at %s after the mark, want owed", version)
	}

	_, err = refs.MarkStaleExcerpts(ctx, undeclared)
	taken("main's stale-excerpt marking", err)
	if version := read("the stale mention row", `select excerpt_version::text from refs where from_kind = 'artifact' and from_id = $1::text`, stale); version != "null" {
		t.Errorf("the stale document's mention row stands at %s after the marking, want owed (null)", version)
	}
	if version := read("the fresh document's freshness", `select version::text from reference_excerpt_freshness where artifact_id = $1`, fresh); version != "2" {
		t.Errorf("the document whose mention row is stamped at its latest version has its freshness at %s after the marking, want 2", version)
	}

	if _, err := database.Pool.Exec(ctx, `delete from reference_excerpt_freshness where artifact_id = $1`, recorded); err != nil {
		t.Fatalf("clear the recorded document's freshness: %v", err)
	}
	_, err = refs.RecordExcerpts(ctx, undeclared, recorded, 1, nil)
	taken("main's record of a document with no owed or stale mention row", err)
	if version := read("the recorded document's freshness", `select version::text from reference_excerpt_freshness where artifact_id = $1`, recorded); version != "1" {
		t.Errorf("the recorded document's freshness stands at %s after the record, want 1", version)
	}

	for _, write := range []struct{ what, statement string }{
		{"a window's claim", `update embeddings set next_attempt_at = now() + interval '1 minute', attempt_count = attempt_count + 1
			where kind = 'document_block' and id = $1::text || '#0'`},
		{"a window's vector columns", `update embeddings set embedded_hash = content_hash, model = 'a test model', embedded_at = now()
			where kind = 'document_block' and id = $1::text || '#0'`},
	} {
		tag, err := undeclared.Exec(ctx, write.statement, stale)
		if err == nil && tag.RowsAffected() != 1 {
			t.Errorf("%s wrote %d rows, want one", write.what, tag.RowsAffected())
		}
		taken(write.what, err)
	}
}
