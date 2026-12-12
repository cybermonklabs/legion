package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// newSeedDocumentService is the server's document service on database, as a server serving the
// seeded database builds it, shut down when the test ends. A test that shut it down already runs
// that shutdown a second time, which does nothing (docs' newShutdownTestService).
func newSeedDocumentService(t *testing.T, database *store.Store) *docs.Service {
	t.Helper()
	documents := docs.New(docs.Deps{Store: database, Events: events.NewBroker(), Origins: seedOrigins})
	t.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	return documents
}

// requireDocumentsLoadAsTheirLatestVersion holds each document ids names to what the document
// service reads of it from its history: the markdown of its latest version, byte for byte, and
// the blocks document_blocks indexes of it, each with its id, its type and the digest of its text,
// at the offsets the seed's own render of that markdown gives them (renderVersion), so every block
// id is the one the seed stamped.
func requireDocumentsLoadAsTheirLatestVersion(t *testing.T, database *store.Store, documents *docs.Service, ids []string) {
	t.Helper()
	ctx := t.Context()
	indexed, err := readIndexedBlocks(ctx, database, ids)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		var stored string
		if err := database.Pool.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&stored); err != nil {
			t.Fatalf("read the latest version of %s: %v", id, err)
		}
		markdown, blocks, err := documents.TextWithBlocks(ctx, id)
		if err != nil {
			t.Fatalf("read document %s: %v", id, err)
		}
		if markdown != stored {
			t.Fatalf("document %s reads as %d bytes that are not its latest version's markdown (%d bytes)", id, len(markdown), len(stored))
		}
		if err := sameIndexedBlocks(indexed[id], markdown, blocks); err != nil {
			t.Fatalf("document %s reads with other blocks than document_blocks indexes: %v", id, err)
		}
		rendered, err := renderVersion(stored, len(blocks))
		if err != nil {
			t.Fatalf("render the latest version of %s as the seed renders it: %v", id, err)
		}
		if !slices.EqualFunc(blocks, rendered.blocks, func(a, b model.ArtifactBlock) bool {
			return a.ID == b.ID && a.Type == b.Type && a.From == b.From && a.To == b.To
		}) {
			t.Fatalf("document %s reads with blocks %v, not the seed's %v", id, blocks, rendered.blocks)
		}
	}
}

// assertSeededDocumentsLoadAndNeedNoBlockIDs holds a seeded database to what a server serving it
// needs of every document's history: the unfiltered block-id backfill (docs.Service's
// BackfillBlockIDs, the command backfill-block-ids) loads every document's room, which reads it
// through the Proof schema, and reports no error, no skip and no id stamped; the document service
// then reads each document as its latest version with the seed's block ids
// (requireDocumentsLoadAsTheirLatestVersion); the whole-database check loads each one as its latest
// version (checkHistoriesLoad); and the service, shut down, has changed no row the seed's checksums
// read, and left each document the one update the seed writes and nothing owed on it
// (checkSeededHistories).
func assertSeededDocumentsLoadAndNeedNoBlockIDs(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	ids, err := allDocumentIDs(ctx, database)
	if err != nil || len(ids) == 0 {
		t.Fatalf("list the seeded documents: %d, %v", len(ids), err)
	}
	counts, sums := seedHistoryFootprint(t, database)
	documents := newSeedDocumentService(t, database)
	reports, err := documents.BackfillBlockIDs(ctx)
	if err != nil || len(reports) != len(ids) {
		t.Fatalf("the unfiltered block-id backfill answered %d reports of %d documents, and %v", len(reports), len(ids), err)
	}
	for index, report := range reports {
		if report.ArtifactID != ids[index] || report.Err != nil || report.Skipped != "" || report.Stamped != 0 {
			t.Errorf("the block-id backfill of document %s reported %+v, want no error, no skip and no id stamped", ids[index], report)
		}
	}
	requireDocumentsLoadAsTheirLatestVersion(t, database, documents, ids)
	var checked bytes.Buffer
	if err := checkHistoriesLoad(ctx, database, ids, "check document history", &checked); err != nil {
		t.Fatalf("check every document's history: %v\n%s", err, &checked)
	}
	if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
		t.Fatal(err)
	}
	requireSeedHistoryFootprint(t, database, counts, sums)
	if err := checkSeededHistories(ctx, database, ids); err != nil {
		t.Fatal(err)
	}
	t.Logf("the block-id backfill loaded %d documents with no error, skip or stamp; %s", len(reports), strings.TrimSpace(checked.String()))
}

// seedHistoryFootprint is what the seed's row counts and checksums read of database
// (rowCountsOf, checksumsOf), the doc_updates rows and every cursor among them.
func seedHistoryFootprint(t *testing.T, database *store.Store) (map[string]int, []string) {
	t.Helper()
	counts, err := rowCountsOf(database)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := checksumsOf(database)
	if err != nil {
		t.Fatal(err)
	}
	return counts, sums
}

// requireSeedHistoryFootprint holds database to the footprint counts and sums
// (seedHistoryFootprint) read of it earlier.
func requireSeedHistoryFootprint(t *testing.T, database *store.Store, counts map[string]int, sums []string) {
	t.Helper()
	afterCounts, afterSums := seedHistoryFootprint(t, database)
	if !maps.Equal(counts, afterCounts) {
		t.Errorf("the row counts moved from %v to %v", counts, afterCounts)
	}
	for index, sum := range sums {
		if sum != afterSums[index] {
			t.Errorf("%s: the checksum moved from %s to %s", checksums[index].table, sum, afterSums[index])
		}
	}
}

// stripSeededHistories leaves each seeded document of database but those keep names as the seed
// left it before it wrote histories: no doc_updates row, and no doc_update_version on any version.
func stripSeededHistories(t *testing.T, database *store.Store, keep ...string) {
	t.Helper()
	ctx := t.Context()
	// A nil slice is sent as null, and `<> all(null)` holds for no row.
	keep = append([]string{}, keep...)
	if _, err := database.Pool.Exec(ctx, `delete from doc_updates where artifact_id <> all($1::uuid[])`, keep); err != nil {
		t.Fatalf("delete the seeded histories: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set doc_update_version = 0 where artifact_id <> all($1::uuid[])`, keep); err != nil {
		t.Fatalf("clear the seeded cursors: %v", err)
	}
}

// The repair writes, to every document of a database the seed filled before it wrote histories,
// the history a fresh seed writes of it, byte for byte, and nothing else: the database, seeded,
// given a document of the server's own creation path, and then stripped of the seed's histories
// but one's (stripSeededHistories), reads after the repair every row count and checksum it read
// before the strip, doc_updates and the cursors among them, so the repair's histories are the
// fresh seed's. The whole-database check refuses the stripped database, naming each stripped
// document, and passes the repaired one. The repair keeps the document the server created, whose
// ids are random, and the seeded one it held, rebuilds no HNSW index, migrates nothing, and a
// second run writes nothing. Every document then loads as its latest version, and the unfiltered
// block-id backfill stamps none.
func TestRepairSeedDocumentHistory(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	var stdout, stderr bytes.Buffer
	url := databaseURLOf(t, database)
	args := []string{"--database-url", url, "--profile", "expert-press", "--scale", "0.001"}
	if code := run(ctx, append(slices.Clone(args), "--no-migrate"), &stdout, &stderr); code != 0 {
		t.Fatalf("the seed exited %d: %s\n%s", code, &stderr, &stdout)
	}
	documents := newSeedDocumentService(t, database)
	project := "SEED1"
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	joined, ledger := documents.Join(ctx, tx)
	defer ledger.Discard()
	editable, _, err := docs.CreateDocument(joined, documents, docs.NewArtifact{
		Project: &project, RefPrefix: project, Slug: "editable", Name: "editable.md",
		CreatedBy: model.Actor{Kind: "user", ID: seedAuthor.ID},
	}, "An editable document.\n")
	if err != nil {
		t.Fatalf("create a document through the server's path: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := docstest.Shutdown(t, context.Background(), documents); err != nil {
		t.Fatal(err)
	}
	counts, sums := seedHistoryFootprint(t, database)
	indexes, err := hnswIndexesOf(database)
	if err != nil {
		t.Fatal(err)
	}
	migrations := migrationVersionsOf(t, database)
	planned := newExpertPressSizes(0.001)
	seeded := newPlan(planned, newLegionPlan(planned)).documentIDs()
	kept := seeded[0]
	stripSeededHistories(t, database, editable.ID, kept)

	stdout.Reset()
	stderr.Reset()
	if code := run(ctx, []string{"--database-url", url, "--check-document-history"}, &stdout, &stderr); code != 1 {
		t.Fatalf("the check of the stripped database exited %d, want 1: %s\n%s", code, &stderr, &stdout)
	}
	if want := fmt.Sprintf("documents %d, loaded as their latest version 2, failed %d", len(seeded)+1, len(seeded)-1); !strings.Contains(stdout.String(), want) {
		t.Errorf("the check of the stripped database reported %q, want %q", stdout.String(), want)
	}
	if !strings.Contains(stderr.String(), "it holds no history, so a room loads it as an empty document, which the Proof schema refuses") {
		t.Errorf("the check of the stripped database refused it with %q, want the empty history named", stderr.String())
	}

	for repeat, wrote := range []int{len(seeded) - 1, 0} {
		stdout.Reset()
		stderr.Reset()
		if code := run(ctx, append(slices.Clone(args), "--repair-document-history"), &stdout, &stderr); code != 0 {
			t.Fatalf("repair %d exited %d: %s\n%s", repeat, code, &stderr, &stdout)
		}
		t.Log(stdout.String())
		if want := fmt.Sprintf("wrote the history of %d documents of the plan's %d", wrote, len(seeded)); !strings.Contains(stdout.String(), want) {
			t.Errorf("repair %d reported %q, want %q", repeat, stdout.String(), want)
		}
		requireSeedHistoryFootprint(t, database, counts, sums)
	}
	afterIndexes, err := hnswIndexesOf(database)
	if err != nil || !slices.Equal(indexes, afterIndexes) {
		t.Errorf("the repair moved the HNSW indexes from %v to %v (%v)", indexes, afterIndexes, err)
	}
	if after := migrationVersionsOf(t, database); !slices.Equal(migrations, after) {
		t.Errorf("the repair migrated the database from %v to %v", migrations, after)
	}

	stdout.Reset()
	stderr.Reset()
	if code := run(ctx, []string{"--database-url", url, "--check-document-history"}, &stdout, &stderr); code != 0 {
		t.Fatalf("the check of the repaired database exited %d: %s\n%s", code, &stderr, &stdout)
	}
	if want := fmt.Sprintf("documents %d, loaded as their latest version %d, failed 0", len(seeded)+1, len(seeded)+1); !strings.Contains(stdout.String(), want) {
		t.Errorf("the check of the repaired database reported %q, want %q", stdout.String(), want)
	}

	reloaded := newSeedDocumentService(t, database)
	reports, err := reloaded.BackfillBlockIDs(ctx)
	if err != nil || len(reports) != len(seeded)+1 {
		t.Fatalf("the unfiltered block-id backfill of the repaired database answered %d reports, and %v", len(reports), err)
	}
	for _, report := range reports {
		if report.Err != nil || report.Skipped != "" || report.Stamped != 0 {
			t.Errorf("the block-id backfill of the repaired database reported %+v", report)
		}
	}
	requireDocumentsLoadAsTheirLatestVersion(t, database, reloaded, seeded)
	if err := docstest.Shutdown(t, context.Background(), reloaded); err != nil {
		t.Fatal(err)
	}
	requireSeedHistoryFootprint(t, database, counts, sums)
}

// The repair refuses, naming the document and writing nothing, a database holding a document it
// cannot give the seed's history: one holding part of a history and no update (a cursor, a
// snapshot, a pending settlement), one holding a history that does not load as its latest version,
// and one whose rebuilt tree is not the one its blocks index (a block's type, a block's text). Once
// each is put back, it repairs the database, and every document loads.
func TestRepairSeedDocumentHistoryRefusesInconsistentData(t *testing.T) {
	ctx := t.Context()
	database := storetest.Open(t)
	sizes := newExpertPressSizes(0.001)
	if _, err := seed(ctx, database, sizes, embeddingShare{}, defaultEmbeddingModel, io.Discard); err != nil {
		t.Fatal(err)
	}
	stripSeededHistories(t, database)
	id := newPlan(sizes, newLegionPlan(sizes)).documents[0].ID
	var sum string
	if err := database.Pool.QueryRow(ctx, `select text_sha256 from document_blocks where artifact_id = $1 and block_id = $2`, id, firstParagraphBlock).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct{ name, change, undo, refusal string }{
		{"a cursor and no history",
			`update artifact_versions set doc_update_version = 1 where artifact_id = $1`,
			`update artifact_versions set doc_update_version = 0 where artifact_id = $1`,
			"it holds no update and no checkpoint, but it holds a version that records a doc_update_version"},
		{"a snapshot and no history",
			`insert into doc_snapshots (artifact_id, name, version, state) values ($1, 'partial', 1, '\x0000')`,
			`delete from doc_snapshots where artifact_id = $1`,
			"it holds no update and no checkpoint, but it holds a row of the work a server owes on a history"},
		{"a pending settlement and no history",
			`insert into doc_settlements_pending (artifact_id) values ($1)`,
			`delete from doc_settlements_pending where artifact_id = $1`,
			"it holds no update and no checkpoint, but it holds a row of the work a server owes on a history"},
		{"a history that does not load",
			`insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, '\x0000', true)`,
			`delete from doc_updates where artifact_id = $1`,
			"the repair writes no history beside one that does not load"},
		{"a block of another type",
			`update document_blocks set type = 'heading' where artifact_id = $1 and block_id = '` + firstParagraphBlock + `'`,
			`update document_blocks set type = 'paragraph' where artifact_id = $1 and block_id = '` + firstParagraphBlock + `'`,
			"is not as the seed wrote it, so the repair writes no history to it: document_blocks holds block b2 as a heading, which it renders as a paragraph"},
		{"a block of another text",
			`update document_blocks set text_sha256 = 'another' where artifact_id = $1 and block_id = '` + firstParagraphBlock + `'`,
			`update document_blocks set text_sha256 = '` + sum + `' where artifact_id = $1 and block_id = '` + firstParagraphBlock + `'`,
			"is not as the seed wrote it, so the repair writes no history to it: document_blocks holds another text of block b2 than it renders"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, test.change, id); err != nil {
				t.Fatal(err)
			}
			counts, sums := seedHistoryFootprint(t, database)
			err := repairDocumentHistories(ctx, database, sizes, io.Discard)
			if err == nil || !strings.Contains(err.Error(), test.refusal) || !strings.Contains(err.Error(), id) {
				t.Errorf("the repair answered %v, want a refusal of document %s holding %q", err, id, test.refusal)
			}
			requireSeedHistoryFootprint(t, database, counts, sums)
			var histories int
			if err := database.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id <> $1`, id).Scan(&histories); err != nil || histories != 0 {
				t.Errorf("the refused repair left %d histories of other documents (%v), want none", histories, err)
			}
			if _, err := database.Pool.Exec(ctx, test.undo, id); err != nil {
				t.Fatal(err)
			}
		})
	}
	var repaired bytes.Buffer
	if err := repairDocumentHistories(ctx, database, sizes, &repaired); err != nil {
		t.Fatalf("the repair of the database put back: %v\n%s", err, &repaired)
	}
	assertSeededDocumentsLoadAndNeedNoBlockIDs(t, database)
}

// The history check takes --database-url alone and the repair takes the profile and the scale
// beside it: a flag that names what the seed writes is refused before anything connects, by its
// name.
func TestTheDocumentHistoryModesRefuseTheSeedsOtherFlags(t *testing.T) {
	dsn := "host=127.0.0.1 port=1 user=seed dbname=dispatch"
	for _, test := range []struct {
		args    []string
		refusal string
	}{
		{[]string{"--check-document-history", "--profile", "expert-press"}, "--check-document-history takes --database-url alone, and writes nothing; omit --profile"},
		{[]string{"--check-document-history", "--scale", "1"}, "--check-document-history takes --database-url alone, and writes nothing; omit --scale"},
		{[]string{"--check-document-history", "--repair-document-history"}, "--check-document-history takes --database-url alone, and writes nothing; omit --repair-document-history"},
		{[]string{"--repair-document-history", "--no-migrate"}, "--repair-document-history takes --database-url, --profile and --scale alone, and never migrates; omit --no-migrate"},
		{[]string{"--repair-document-history", "--embedded-fraction", "0.5"}, "--repair-document-history takes --database-url, --profile and --scale alone, and never migrates; omit --embedded-fraction"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), append([]string{"--database-url", dsn}, test.args...), &stdout, &stderr); code != 2 {
			t.Errorf("run %v = %d, want 2; stderr %q", test.args, code, stderr.String())
		}
		if want := "dispatch-seed: " + test.refusal + "\n"; stderr.String() != want {
			t.Errorf("run %v refused with %q, want %q", test.args, stderr.String(), want)
		}
	}
}
