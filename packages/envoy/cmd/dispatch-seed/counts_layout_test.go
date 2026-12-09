package main

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestCountsCopyDocumentsKeepTheirTotalsAndTheirLargest holds each counts file's copies to their
// layout: copyDocumentBlocks lays out exactly the copy's documents and its document_blocks, its
// largest document holds largest_document_blocks itself, with none of its blocks moved into the
// others, and the documents the seed grows past the new-document limit (growLiveDocument), those
// heavier than a new document may be, are the largest of INFRA-3149's copy at production-10x
// alone: its 56,000 blocks.
func TestCountsCopyDocumentsKeepTheirTotalsAndTheirLargest(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"ci", "production", "production-10x", "empty"} {
		counts, err := readShapeCounts(filepath.Join("testdata", "counts-"+name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var grown []string
		for _, copy := range counts.Copies.each() {
			total, largest := 0, 0
			blocks := copyDocumentBlocks(copy.counts)
			for number, count := range blocks {
				total += count
				largest = max(largest, count)
				if heavierThanNew(copyDocumentMarkdown(number+1, count)) {
					grown = append(grown, fmt.Sprintf("copies.%s document %d of %d blocks", copy.name, number+1, count))
				}
			}
			if len(blocks) != copy.counts.Documents || total != copy.counts.DocumentBlocks || largest != copy.counts.LargestDocumentBlocks {
				t.Errorf("%s copies.%s lays out %d documents, %d blocks, largest %d; want %d, %d, %d",
					name, copy.name, len(blocks), total, largest, copy.counts.Documents, copy.counts.DocumentBlocks, copy.counts.LargestDocumentBlocks)
			}
			if len(blocks) > 0 && blocks[len(blocks)-1] != copy.counts.LargestDocumentBlocks {
				t.Errorf("%s copies.%s's last document holds %d blocks, not its largest_document_blocks %d", name, copy.name, blocks[len(blocks)-1], copy.counts.LargestDocumentBlocks)
			}
		}
		var want []string
		if name == "production-10x" {
			want = []string{fmt.Sprintf("copies.most_parts document %d of 56000 blocks", counts.Copies.MostParts.Documents)}
		}
		if !slices.Equal(grown, want) {
			t.Errorf("%s: the documents heavier than a new document may be are %q, want %q", name, grown, want)
		}
	}
}

// TestShapePlanPutsEachParentBeforeItsChildren holds the plans of the large shapes, which this pod
// does not seed, to the order writeIssues needs: for testdata/counts-production.json and
// counts-production-10x.json, which `shapes:counts` writes and shapes.test.ts's byte row holds,
// the counts validate, and every child's parent stands at a lower place in the plan and in a batch
// of batchRows no later than its own, since each batch commits on its own and
// issues_parent_key_fkey is not deferred.
func TestShapePlanPutsEachParentBeforeItsChildren(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"production", "production-10x"} {
		path := filepath.Join("testdata", "counts-"+name+".json")
		counts, err := readShapeCounts(path)
		if err != nil {
			t.Fatalf("%s does not validate: %v", path, err)
		}
		shape, err := newShapePlan(counts)
		if err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		children := 0
		for index, issue := range shape.plan.issues {
			if issue.Parent < 0 {
				continue
			}
			children++
			parent := shape.plan.issues[issue.Parent]
			if issue.Parent >= index || issue.Parent/batchRows > index/batchRows {
				t.Errorf("%s: %s, at %d in the plan (batch %d), has its parent %s at %d (batch %d)",
					name, issue.Key, index, index/batchRows, parent.Key, issue.Parent, issue.Parent/batchRows)
			}
		}
		if want := counts.subjectChildren(); children != want {
			t.Errorf("%s: the plan holds %d children, and the counts %d", name, children, want)
		}
		t.Logf("%s: %d issues, %d of them children, each after its parent", name, len(shape.plan.issues), children)
	}
}

// Each writer of a --counts seed states an issue's or a document's node before it inserts the row,
// in the same transaction, so the trigger of object_nodes_owed (migration 20261208100000) finds the
// node and queues nothing, and a server's first object pass reads no seeded row: writeIssues'
// copy, writeDocument, createLiveDocument by each of its paths and writeShapeFiles. A trigger the
// test installs on the queue records every key an insert queues or queues again, whatever pass
// deletes it later in the seed, so a writer that inserts its row before its node fails here, naming
// the key; and every row each writer inserted holds its own node, not gone.
//
// Its control is writeIssues copying its rows before it writes their nodes: every issue's key is
// then recorded.
func TestCountsLeavesNoOwedObjectNode(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	counts, err := readShapeCounts(filepath.Join("testdata", "counts-ci.json"))
	if err != nil {
		t.Fatal(err)
	}
	shape, err := newShapePlan(counts)
	if err != nil {
		t.Fatal(err)
	}
	recorded := storetest.RecordObjectQueue(t, database)
	seedErr := seedCounts(ctx, database, "ci", counts, "", io.Discard)
	queued := recorded()
	if len(queued) != 0 {
		t.Errorf("the seed queued %d rows in object_nodes_owed (first %q), want none: each writer states the row's node before it inserts the row",
			len(queued), queued[:min(len(queued), 5)])
	}
	if seedErr != nil {
		t.Fatalf("seed ci with the object queue's writes recorded: %v", seedErr)
	}
	var objectsOwed, documentsOwed int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from object_nodes_owed), (select count(*) from document_nodes_owed)
	`).Scan(&objectsOwed, &documentsOwed); err != nil {
		t.Fatalf("read both object-pass queues after the seed: %v", err)
	}
	if objectsOwed != 0 || documentsOwed != 0 {
		t.Errorf("after the seed object_nodes_owed holds %d rows and document_nodes_owed holds %d, want both empty", objectsOwed, documentsOwed)
	}
	inventory := []struct {
		writer, table, key, kind, address string
		ids                               []string
	}{
		{writer: "writeIssues CopyFrom", table: "issues", key: "key", kind: graphstore.KindIssue, address: "key"},
		{writer: "writeDocument ordinary documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument primary documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument role and project documents", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "createLiveDocument shared upload steps", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
		{writer: "writeShapeFiles uploads", table: "artifacts", key: "id", kind: graphstore.KindArtifact, address: "ref_key"},
	}
	for _, issue := range shape.plan.issues {
		inventory[0].ids = append(inventory[0].ids, issue.Key)
	}
	for _, document := range shape.plan.documents {
		path := 1
		switch {
		case document.LiveSpec == nil:
		case document.Primary:
			path = 2
		case document.LiveSpec.Role != "" || document.Issue < 0:
			path = 3
		default:
			path = 4
		}
		inventory[path].ids = append(inventory[path].ids, document.ID)
	}
	for _, file := range shape.files {
		inventory[5].ids = append(inventory[5].ids, file.ID)
	}
	for _, writer := range inventory {
		t.Run(writer.writer, func(t *testing.T) {
			if len(writer.ids) == 0 {
				t.Fatal("the writer inventory holds no row of this writer, so its proof is empty")
			}
			var found, standing int
			if err := database.Pool.QueryRow(ctx, `
				select count(*), count(*) filter (where n.state is not null and n.state <> 'gone')
				from `+writer.table+` o
				left join graph_nodes n on n.kind = $2 and n.id = o.`+writer.address+`
				where o.`+writer.key+`::text = any($1::text[])
			`, writer.ids, writer.kind).Scan(&found, &standing); err != nil {
				t.Fatal(err)
			}
			if found != len(writer.ids) || standing != found {
				t.Fatalf("%d of the %d rows the writer inserted hold their own node standing, of %d planned; want every one",
					standing, found, len(writer.ids))
			}
			t.Logf("%s: %d rows hold their own (%s, %s) node and queued nothing", writer.writer, found, writer.kind, writer.address)
		})
	}
}
