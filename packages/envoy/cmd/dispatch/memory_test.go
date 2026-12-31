//go:build memory && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	requestMemoryBound        = 256 << 20
	concurrentMemoryBound     = 512 << 20
	documentCap               = 1 << 20
	documentReadBudgetForTest = 256 << 20
	marginEditAllowance       = 128 << 20
)

// If this test fails because it is brittle, delete it.
func TestEveryUploadAtTheCapStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	for _, shape := range capShapes() {
		modes := []string{"json"}
		if shape.name == ")_" {
			modes = append(modes, "multipart")
		}
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			markdown := shape.markdown()
			if len(markdown) != documentCap {
				t.Fatalf("shape is %d bytes, want the %d-byte cap", len(markdown), documentCap)
			}
			for _, mode := range modes {
				t.Run(mode, func(t *testing.T) {
					t.Parallel()
					memory := newMemoryHarness(t)
					server := memory.start(t)
					var upload uploadResult
					peak := server.peakAboveIdle(t, func() {
						upload = server.upload(t, mode, memory.issue, markdown)
						memory.waitForSettlement(t, upload)
					})
					server.kill(t)
					requireAnswered(t, upload)
					t.Logf("%s %s: %d, %d MiB above idle in %s", shape.name, mode, upload.status, peak>>20, upload.elapsed)
					if peak > requestMemoryBound {
						t.Errorf("upload of %s (%s) held %d MiB above idle, want at most %d MiB", shape.name, mode, peak>>20, requestMemoryBound>>20)
					}
					if within, bounded := capShapeAnswersWithin[shape.name]; bounded && upload.elapsed > within {
						t.Errorf("upload of %s (%s) answered in %s, want at most %s", shape.name, mode, upload.elapsed, within)
					}
				})
			}
		})
	}
}

func appendColdReadMemoryUpdates(t *testing.T, memory *memoryHarness, artifactID string, count int) {
	t.Helper()
	memory.appendUpdates(t, artifactID, count, func(document *crdt.Doc, index int) error {
		meta := document.GetMap("cold-read-memory")
		document.Transact(func(txn *crdt.Transaction) {
			meta.Set(txn, fmt.Sprintf("update-%d", index), "x")
		})
		return nil
	})
	if _, err := memory.database.Pool.Exec(context.Background(), `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear synthetic updates' settlement marker: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestAColdReadOfAHeavyMultiUpdateHistoryStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	shape := admittedShape{name: `\)\_`, markdown: heaviestAdmittedNamed(t, `\)\_`)}
	memory, artifactID := storedCopyForConsumer(t, shape).open(t)
	appendColdReadMemoryUpdates(t, memory, artifactID, 4)
	updates, _ := memory.storedLog(t, artifactID)
	if updates < 2 {
		t.Fatalf("multi-update history has %d row, want at least 2", updates)
	}

	reader := memory.start(t)
	peak := reader.peakAboveIdle(t, func() {
		reader.get(t, "/api/v1/artifacts/"+artifactID+"/text")
	})
	reader.kill(t)
	t.Logf("%s: %d durable updates, cold text peak %d MiB above idle", shape.name, updates, peak>>20)
	if peak > requestMemoryBound {
		t.Errorf("cold text read of %s with %d updates held %d MiB above idle, want at most %d MiB", shape.name, updates, peak>>20, requestMemoryBound>>20)
	}
}

// coldReadShapeName names the admitted shape whose copies fill the cold-read cache in
// TestColdReadCacheEvictionPlateaus. TestTheHeaviestStoredDocumentsStayWithinTheMemoryBound
// uploads the same shape and checks the copies against that upload (requireSeededCopyIsTheUpload).
const coldReadShapeName = "headings"

// storeColdReadCopies stores count new documents in memory's issue, each holding update as its
// whole stored history, in one statement, and answers their ids. An upload of a new document
// stores that: one doc_updates row, version 1, content changed, holding the seed's encoding
// (docs.SeededUpdateForTest), in a non-primary artifact of kind doc that the session memory-test
// created. requireSeededCopyIsTheUpload checks every column of such a copy against an upload.
func storeColdReadCopies(t *testing.T, memory *memoryHarness, update []byte, count int) []string {
	t.Helper()
	rows, err := memory.database.Pool.Query(context.Background(), `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select issues.key, issues.project_key, copy.slug, copy.slug || '.md', 'doc', false,
				jsonb_build_object('kind', 'session', 'id', 'memory-test')
			from issues, lateral (
				select format('cold-cache-%s', lpad(n::text, 3, '0')) as slug
				from generate_series(0, $2::integer - 1) n
			) copy
			where issues.key = $1
			returning id
		), stored as (
			insert into doc_updates (artifact_id, version, update, content_changed)
			select id, 1, $3, true from created
		)
		select id::text from created
	`, memory.issue, count, update)
	if err != nil {
		t.Fatalf("store %d copies of the cache-fill document: %v", count, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read the id of a stored copy: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("store %d copies of the cache-fill document: %v", count, err)
	}
	if len(ids) != count {
		t.Fatalf("stored %d copies of the cache-fill document, want %d", len(ids), count)
	}
	return ids
}

// requireSeededCopyIsTheUpload checks that a copy storeColdReadCopies stores of markdown's seed
// (docs.SeededUpdateForTest) is what the upload of markdown stored as uploadedID. Both documents
// hold one doc_updates row, equal in every column but the document it belongs to, the time it was
// written and the update. A seed draws its client id and its blocks' ids at random, so the update
// is checked byte for byte against the seed drawn as the upload's was
// (docs.SeededUpdateAsStoredForTest), and the copy's own update is checked the same way against
// itself. The copy's artifact row equals the upload's in every column but its id, its slug, its
// name, its reference key, the time it was created and the count of its events (last_seq), which a
// copy with no events has at zero. TestColdReadCacheEvictionPlateaus reads only such copies, so
// this keeps its seed the product's.
func requireSeededCopyIsTheUpload(t *testing.T, memory *memoryHarness, uploadedID, markdown string) {
	t.Helper()
	update, err := docs.SeededUpdateForTest(markdown)
	if err != nil {
		t.Fatalf("encode the seed of the cold-read document: %v", err)
	}
	seededID := storeColdReadCopies(t, memory, update, 1)[0]
	type storedDocument struct {
		rows              int
		columns, artifact string
		update            []byte
	}
	read := func(artifactID string) storedDocument {
		t.Helper()
		var stored storedDocument
		if err := memory.database.Pool.QueryRow(context.Background(), `
			select (select count(*) from doc_updates where artifact_id = $1),
				coalesce((select (to_jsonb(u) - 'artifact_id' - 'created_at' - 'update')::text from doc_updates u where artifact_id = $1 limit 1), ''),
				coalesce((select update from doc_updates where artifact_id = $1 limit 1), ''::bytea),
				coalesce((select (to_jsonb(a) - 'id' - 'slug' - 'name' - 'ref_key' - 'created_at' - 'last_seq')::text from artifacts a where id = $1), '')
		`, artifactID).Scan(&stored.rows, &stored.columns, &stored.update, &stored.artifact); err != nil {
			t.Fatalf("read the stored row of document %s: %v", artifactID, err)
		}
		return stored
	}
	uploaded, seeded := read(uploadedID), read(seededID)
	if uploaded.rows != 1 || seeded.rows != 1 {
		t.Fatalf("the upload of the cold-read document stored %d doc_updates rows and its seeded copy %d, want one each", uploaded.rows, seeded.rows)
	}
	if seeded.columns != uploaded.columns {
		t.Errorf("the seeded copy of the cold-read document stores the row %s, want the upload's %s", seeded.columns, uploaded.columns)
	}
	if seeded.artifact != uploaded.artifact {
		t.Errorf("the seeded copy of the cold-read document is the artifact %s, want the upload's %s", seeded.artifact, uploaded.artifact)
	}
	if !bytes.Equal(seeded.update, update) {
		t.Errorf("the seeded copy of the cold-read document stores a %d-byte update, want the %d bytes its seed encoded", len(seeded.update), len(update))
	}
	for _, stored := range []struct {
		name   string
		update []byte
	}{{"upload", uploaded.update}, {"seeded copy", seeded.update}} {
		redrawn, err := docs.SeededUpdateAsStoredForTest(markdown, stored.update)
		if err != nil {
			t.Fatalf("draw the seed of the cold-read document as its %s's was drawn: %v", stored.name, err)
		}
		if !bytes.Equal(redrawn, stored.update) {
			t.Errorf("the seed of the cold-read document, drawn as its %s's was, encodes %d bytes, want the %d bytes the %s stored, byte for byte", stored.name, len(redrawn), len(stored.update), stored.name)
		}
	}
}

func TestColdReadCacheEvictionPlateaus(t *testing.T) {
	t.Parallel()
	shape := admittedShape{name: coldReadShapeName, markdown: heaviestAdmittedNamed(t, coldReadShapeName)}
	markdown := withSentinelWord(t, shape.markdown)
	requireStoredCopyWeight(t, shape, markdown)
	weight, err := docs.DocumentReadWeightForTest(markdown)
	if err != nil {
		t.Fatalf("weigh cache-fill document: %v", err)
	}
	if weight > documentReadBudgetForTest/8 {
		t.Fatalf("cache-fill document weighs %d MiB, want at most docs.ColdReadBudgetDefault/8 (%d MiB)", weight>>20, (documentReadBudgetForTest/8)>>20)
	}
	perFill := int((2*int64(documentReadBudgetForTest) + weight - 1) / weight)
	// The case reads copies of one document, never the document itself, so it stores the copies
	// as an upload of a new document stores it (storeColdReadCopies) rather than uploading the
	// document and copying its row: the upload's settlement and block index read nothing here.
	update, err := docs.SeededUpdateForTest(markdown)
	if err != nil {
		t.Fatalf("encode the seed of the cache-fill document: %v", err)
	}
	memory := newMemoryHarness(t)
	artifactIDs := storeColdReadCopies(t, memory, update, perFill*2)
	memory.env = []string{"DISPATCH_PPROF_PORT=0"}
	reader := memory.start(t)
	memory.env = nil
	var address string
	var listening bool
	testwait.Eventually(t, "the reader's line naming its profiler's address, or its exit", func() bool {
		address, listening = pprofListeningAddress(reader.output.String())
		select {
		case <-reader.exited:
			return true
		default:
			return listening
		}
	})
	if !listening {
		t.Fatalf("the reader logged no line naming its profiler's address:\n%s", reader.outputTail())
	}
	cache := func() docs.ReadCacheFigures {
		t.Helper()
		response, err := http.Get("http://" + address + "/debug/vars")
		if err != nil {
			t.Fatalf("GET /debug/vars on the reader's profiler: %v", err)
		}
		defer response.Body.Close()
		var vars struct {
			Rooms *docs.RoomFigures `json:"dispatch_rooms"`
		}
		if err := json.NewDecoder(response.Body).Decode(&vars); err != nil || response.StatusCode != http.StatusOK || vars.Rooms == nil {
			t.Fatalf("GET /debug/vars on the reader's profiler = %d (%v), want the process's expvar variables with dispatch_rooms", response.StatusCode, err)
		}
		return vars.Rooms.ReadCache
	}
	read := func(ids []string) {
		for _, artifactID := range ids {
			reader.get(t, "/api/v1/artifacts/"+artifactID+"/text")
		}
	}
	firstPeak := reader.peakAboveIdle(t, func() { read(artifactIDs[:perFill]) })
	first := cache()
	secondPeak := reader.peakAboveIdle(t, func() { read(artifactIDs[perFill:]) })
	second := cache()
	reader.kill(t)
	t.Logf("cache eviction: weight %d MiB, %d documents/fill, budget %d MiB, idle %d MiB; first fill: %d entries of %d bytes, peak %d MiB above idle; second fill: %d entries of %d bytes, peak %d MiB above idle",
		weight>>20, perFill, documentReadBudgetForTest>>20, reader.idle>>20, first.Entries, first.Bytes, firstPeak>>20, second.Entries, second.Bytes, secondPeak>>20)
	for _, fill := range []struct {
		name  string
		cache docs.ReadCacheFigures
	}{{"first", first}, {"second", second}} {
		held := fill.cache
		if held.Budget != documentReadBudgetForTest {
			t.Fatalf("the server's cache budget is %d MiB, want docs.ColdReadBudgetDefault's %d MiB (documentReadBudgetForTest)", held.Budget>>20, documentReadBudgetForTest>>20)
		}
		// Production's put (read_cache.go) evicts the oldest entry only while the cache holds
		// more than its budget, and every entry here is a copy of one document, so a full cache
		// holds more than its budget less one entry.
		if held.Entries == 0 || held.Bytes <= held.Budget-held.Bytes/int64(held.Entries) {
			t.Errorf("after the %s fill the cache holds %d entries of %d bytes, want more than its %d-byte budget less one entry, so that neither a cache that stores nothing nor one that evicts before it reaches its budget passes", fill.name, held.Entries, held.Bytes, held.Budget)
		}
		if held.Bytes > held.Budget {
			t.Errorf("after the %s fill the cache holds %d entries of %d MiB, past its %d MiB budget", fill.name, held.Entries, held.Bytes>>20, held.Budget>>20)
		}
	}
	if secondPeak > firstPeak+requestMemoryBound {
		t.Errorf("second cache fill peaked %d MiB above idle after first peak %d MiB, want at most one request (%d MiB) more", secondPeak>>20, firstPeak>>20, requestMemoryBound>>20)
	}
}

// If this test fails because it is brittle, delete it.
func TestTwoUploadsAtOnceStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	heaviest := heaviestAdmittedNamed(t, ")_")
	for _, pair := range []struct{ name, markdown string }{
		{name: "cap-sized )_", markdown: fill(")_")},
		{name: "heaviest admitted )_", markdown: heaviest},
	} {
		t.Run(pair.name, func(t *testing.T) {
			t.Parallel()
			memory := newMemoryHarness(t)
			server := memory.start(t)
			var uploads [2]uploadResult
			var failures [2]error
			peak := server.peakAboveIdle(t, func() {
				var group sync.WaitGroup
				for index := range uploads {
					group.Go(func() { uploads[index], failures[index] = server.tryUpload("json", memory.issue, pair.markdown) })
				}
				testwait.Returns(t, "the two uploads at once to return", group.Wait)
				if err := errors.Join(failures[:]...); err != nil {
					t.Fatal(err)
				}
				for _, upload := range uploads {
					memory.waitForSettlement(t, upload)
				}
			})
			server.kill(t)
			for _, upload := range uploads {
				requireAnswered(t, upload)
			}
			t.Logf("two uploads of %s: %d and %d, %d MiB above idle", pair.name, uploads[0].status, uploads[1].status, peak>>20)
			if peak > concurrentMemoryBound {
				t.Errorf("two uploads of %s at once held %d MiB above idle, want at most %d MiB", pair.name, peak>>20, concurrentMemoryBound>>20)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestConcurrentColdReadsStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	var shapes []admittedShape
	for _, shape := range heaviestAdmittedShapes(t) {
		if shape.name == ")_" || shape.name == "images" || strings.HasPrefix(shape.name, "hard breaks") {
			shapes = append(shapes, shape)
		}
	}
	for _, shape := range append(shapes, escapedAdmittedShapes(t)...) {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			stored := storedCopyForConsumer(t, shape)
			twoDB, artifactID := stored.open(t)
			fourDB, _ := stored.open(t)
			dispatchSlots.reserve(t, 2)

			two := &memoryWindow{
				name: "two text reads", harness: twoDB, kill: true,
				during: func(p *memoryServer) error { return p.tryColdTextReads(artifactID, 2) },
			}
			four := &memoryWindow{
				name: "four text reads", harness: fourDB, kill: true,
				during: func(p *memoryServer) error { return p.tryColdTextReads(artifactID, 4) },
			}
			group := atOnce(t)
			group.start(two, four)
			group.wait()
			for _, reading := range [...]struct {
				readers int
				peak    int64
			}{{2, two.peak}, {4, four.peak}} {
				readers, peak := reading.readers, reading.peak
				t.Logf("%s: %d cold text reads at once, %d MiB above idle", shape.name, readers, peak>>20)
				if readers == 2 && peak > concurrentMemoryBound {
					t.Errorf("two cold reads of %s at once held %d MiB above idle, want at most %d MiB", shape.name, peak>>20, concurrentMemoryBound>>20)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryQuoteAtTheCapStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireMemoryLinux(t)
	routes := []struct {
		name string
		path func(createdIssue) string
		body func(quote string) map[string]any
	}{
		{"an edit's find", func(issue createdIssue) string { return "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/edits" }, func(quote string) map[string]any {
			return map[string]any{"ops": []map[string]any{{"op": "replace", "find": quote, "with": "x"}}}
		}},
		{"a comment's quote", func(issue createdIssue) string { return "/api/v1/issues/" + issue.Key + "/comments" }, func(quote string) map[string]any {
			return map[string]any{"body": "why", "anchor": map[string]any{"artifact": "spec", "quote": quote}}
		}},
		{"an ask's quote", func(issue createdIssue) string { return "/api/v1/issues/" + issue.Key + "/asks" }, func(quote string) map[string]any {
			return map[string]any{"question": "why?", "anchor": map[string]any{"artifact": "spec", "quote": quote}}
		}},
	}
	for _, unit := range []string{")_", "- a\n"} {
		for _, route := range routes {
			t.Run(fmt.Sprintf("%s of %q", route.name, unit), func(t *testing.T) {
				t.Parallel()
				memory, issue := quotedMemoryIssue(t).open(t)
				body := bodyAtTheCap(t, unit, route.body)
				server := memory.start(t)
				var answer response
				peak := server.peakAboveIdle(t, func() {
					answer = server.send(t, http.MethodPost, route.path(issue), "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
				})
				server.kill(t)
				var refusal struct{ Code, Error string }
				if answer.status >= 500 || answer.status >= 400 && (json.Unmarshal(answer.body, &refusal) != nil || refusal.Code == "") {
					t.Fatalf("%s answered %d %.300s, want a success or a 4xx naming its code", route.name, answer.status, answer.body)
				}
				t.Logf("%s of %q: %d %s, %d MiB above idle", route.name, unit, answer.status, refusal.Code, peak>>20)
				if peak > requestMemoryBound {
					t.Errorf("%s of %q held %d MiB above idle, want at most %d MiB", route.name, unit, peak>>20, requestMemoryBound>>20)
				}
			})
		}
	}
}

func quotedMemoryIssue(t *testing.T) memoryTemplate[createdIssue] {
	t.Helper()
	return memorySnapshotFromSeed(t, "quoted issue", func(t *testing.T, h *memoryHarness) createdIssue {
		var issue createdIssue
		err := withMemorySeedRouter(h.database, func(handler http.Handler) error {
			var err error
			issue, err = createSeedIssue(handler, `{"project":"MEM","title":"Quotes","spec":"Before.\n"}`)
			if err != nil {
				return fmt.Errorf("create the quoted issue: %w", err)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return issue
	})
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByHeadings(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByParenUnderscores(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByTableRows(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByProse(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByListItems(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByHardBreaksAndCode(t *testing.T) {
	t.Parallel()
	requireWriteLimits(t)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForEmptyFootnoteDefinitions(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginEmptyFootnotes, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForEmptyListItems(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginEmptyListItems, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForParenUnderscores(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginParenUnderscores, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForTwoColumnTables(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginTwoColumnTables, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForHTMLSpans(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginHTMLSpans, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForHardBreaks(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginHardBreaks, 1)
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForImages(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginImages, 2)
}

type shapePart struct {
	test   func(*testing.T)
	shapes []string
}

func shapesOfThisPart(t *testing.T, prefix string, shapes []string, parts []shapePart) map[string]bool {
	t.Helper()
	requireMemoryPartSelection(t)
	self := runtime.FuncForPC(reflect.ValueOf(shapesOfThisPart).Pointer()).Name()
	pkg, named := strings.CutSuffix(self, ".shapesOfThisPart")
	if !named || len(shapes) == 0 || len(parts) == 0 {
		t.Fatalf("read %d shapes, %d parts and this helper's own name as %q, want shapes, parts and a name ending in .shapesOfThisPart", len(shapes), len(parts), self)
	}
	holders := make(map[string][]string, len(shapes))
	for _, shape := range shapes {
		if _, repeated := holders[shape]; repeated {
			t.Fatalf("two shapes are named %q", shape)
		}
		holders[shape] = []string{}
	}
	var mine map[string]bool
	tests := make(map[string]bool, len(parts))
	for _, part := range parts {
		function := runtime.FuncForPC(reflect.ValueOf(part.test).Pointer()).Name()
		test, top := strings.CutPrefix(function, pkg+".")
		if !top || !strings.HasPrefix(test, prefix) || strings.ContainsAny(test, ".()[]") || tests[test] {
			t.Fatalf("a part runs %q, want a top-level test of %s whose name starts with %s and that no other part runs", function, pkg, prefix)
		}
		tests[test] = true
		for _, shape := range part.shapes {
			held, known := holders[shape]
			if !known {
				t.Fatalf("%s names %q, which is none of the shapes its parts split", test, shape)
			}
			holders[shape] = append(held, test)
		}
		if test == t.Name() {
			mine = make(map[string]bool, len(part.shapes))
			for _, shape := range part.shapes {
				mine[shape] = true
			}
		}
	}
	for _, shape := range shapes {
		if held := holders[shape]; len(held) != 1 {
			t.Fatalf("the shape %q is in %d parts %q, want exactly one, so that it runs once", shape, len(held), held)
		}
	}
	if len(mine) == 0 {
		t.Fatalf("%s is no part, or its part names no shape", t.Name())
	}
	return mine
}

func TestEachMemoryPartRunsInExactlyOneTarget(t *testing.T) {
	t.Parallel()
	requireMemoryPartSelection(t)
}

func memoryPartTests() []func(*testing.T) {
	var tests []func(*testing.T)
	for _, parts := range [][]shapePart{writeLimitParts(), slices.Collect(maps.Values(fullMarginParts())), storedMemoryParts(), coldEditParts()} {
		for _, part := range parts {
			tests = append(tests, part.test)
		}
	}
	return tests
}

const memorySelectorsEnv = "DISPATCH_MEMORY_SELECTORS"

type memorySelector struct {
	Run  *string `json:"run"`
	Skip *string `json:"skip"`
}

func requireMemoryPartSelection(t *testing.T) {
	t.Helper()
	binary := dispatchCopy(t)
	declared := declaredMemoryTests(t, binary)
	self := runtime.FuncForPC(reflect.ValueOf(requireMemoryPartSelection).Pointer()).Name()
	pkg, named := strings.CutSuffix(self, ".requireMemoryPartSelection")
	if !named {
		t.Fatalf("read this helper's own name as %q, want a name ending in .requireMemoryPartSelection", self)
	}
	var parts, problems []string
	for _, test := range memoryPartTests() {
		name := strings.TrimPrefix(runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name(), pkg+".")
		parts = append(parts, name)
		if !declared[name] {
			problems = append(problems, fmt.Sprintf("a part runs %s, which is no test that %s -test.list names, so go test never runs it", name, binary))
		}
	}
	selectors := memorySelectors(t)
	rules := slices.Sorted(maps.Keys(selectors))
	selected := make(map[string]func(string) bool, len(rules))
	for _, rule := range rules {
		selects, err := selectionOf(selectors[rule])
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", rule, err))
			continue
		}
		selected[rule] = selects
		if run := selectors[rule].Run; run != nil && !slices.ContainsFunc(slices.Collect(maps.Keys(declared)), selects) {
			problems = append(problems, fmt.Sprintf("%s runs -test.run %q, which selects no test that %s -test.list names, so it passes with no test run", rule, *run, binary))
		}
	}
	for _, part := range parts {
		var by []string
		for _, rule := range rules {
			if selects := selected[rule]; selects != nil && selects(part) {
				by = append(by, rule)
			}
		}
		if selectors != nil && len(by) != 1 {
			problems = append(problems, fmt.Sprintf("%s is selected by %d targets %q, want exactly one, so that it runs once", part, len(by), by))
		}
	}
	if len(problems) > 0 {
		t.Fatalf("the memory parts and the Bazel targets that run them disagree:\n%s", strings.Join(problems, "\n"))
	}
	if selectors == nil {
		t.Logf("each of %d memory parts is a test that %s declares; no target's selection was read", len(parts), binary)
		return
	}
	t.Logf("each of %d memory parts is a test that %s declares, selected by one of the %d targets that run it", len(parts), binary, len(rules))
}

var memoryTestList struct {
	once     sync.Once
	declared map[string]bool
	err      error
}

var listedTestName = regexp.MustCompile(`^(Test|Fuzz|Example)[\p{L}\p{N}_]*$`)

var shardSuffix = regexp.MustCompile(`_shard_[0-9]+$`)

func declaredMemoryTests(t *testing.T, binary string) map[string]bool {
	t.Helper()
	declared, err := testsDeclaredBy(binary)
	if err != nil {
		t.Fatal(err)
	}
	return declared
}

func testsDeclaredBy(binary string) (map[string]bool, error) {
	memoryTestList.once.Do(func() {
		unset := []string{"GO_TEST_WRAP", "GO_TEST_CASE_FRAME", "TEST_TOTAL_SHARDS", "TEST_SHARD_INDEX", "XML_OUTPUT_FILE", "LEGION_GO_CASE_RECORD"}
		command := exec.Command(binary, "-test.list", "^(Test|Fuzz|Example)")
		command.Env = append(slices.DeleteFunc(os.Environ(), func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return slices.Contains(unset, name)
		}), "GO_TEST_WRAP=0")
		listed, err := command.Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				err = fmt.Errorf("%w: %s", err, exit.Stderr)
			}
			memoryTestList.err = fmt.Errorf("list the tests %s declares: %w", binary, err)
			return
		}
		declared := make(map[string]bool)
		for line := range strings.Lines(string(listed)) {
			name := strings.TrimSuffix(line, "\n")
			if !listedTestName.MatchString(name) {
				memoryTestList.err = fmt.Errorf("%s -test.list printed %q, want one test name a line", binary, line)
				return
			}
			declared[name] = true
		}
		if len(declared) == 0 {
			memoryTestList.err = fmt.Errorf("%s -test.list named no test", binary)
			return
		}
		memoryTestList.declared = declared
	})
	return memoryTestList.declared, memoryTestList.err
}

func init() {
	testMainRefusals = append(testMainRefusals, emptyMemorySelection)
}

func emptyMemorySelection() error {
	if _, given := os.LookupEnv(memorySelectorsEnv); !given {
		return nil
	}
	target := os.Getenv("TEST_TARGET")
	if flag.Lookup("test.count").Value.String() == "0" {
		return fmt.Errorf("%s runs with -test.count=0, so it would pass with no test run", target)
	}
	run, skip := flag.Lookup("test.run").Value.String(), flag.Lookup("test.skip").Value.String()
	runs, err := topLevelMatchOf(run)
	if err != nil {
		return fmt.Errorf("%s: -test.run %q: %w", target, run, err)
	}
	skips, err := topLevelMatchOf(skip)
	if err != nil {
		return fmt.Errorf("%s: -test.skip %q: %w", target, skip, err)
	}
	binary := os.Args[0]
	declared, err := testsDeclaredBy(binary)
	if err != nil {
		return err
	}
	for test := range declared {
		if runsAtTopLevel(runs, skips, test) {
			return nil
		}
	}
	return fmt.Errorf("%s runs -test.run %q -test.skip %q, which select none of the %d tests %s declares, so it would pass with no test run",
		target, run, skip, len(declared), binary)
}

type topLevelAlternative struct {
	first    *regexp.Regexp
	elements int
}

func topLevelMatchOf(pattern string) ([]topLevelAlternative, error) {
	if pattern == "" {
		return nil, nil
	}
	var alternatives []topLevelAlternative
	start, firstEnd, elements, brackets, parens := 0, -1, 1, 0, 0
	end := func(at int) error {
		if firstEnd < 0 {
			firstEnd = at
		}
		first, err := regexp.Compile(rewriteAsTesting(pattern[start:firstEnd]))
		if err != nil {
			return err
		}
		alternatives = append(alternatives, topLevelAlternative{first, elements})
		return nil
	}
	for i := 0; i < len(pattern); i++ {
		switch c := pattern[i]; {
		case c == '\\':
			i++
		case c == '[':
			brackets++
		case c == ']':
			brackets = max(brackets-1, 0)
		case c == '(' && brackets == 0:
			parens++
		case c == ')' && brackets == 0:
			parens--
		case c == '/' && brackets == 0 && parens == 0:
			if elements == 1 {
				firstEnd = i
			}
			elements++
		case c == '|' && brackets == 0 && parens == 0:
			if err := end(i); err != nil {
				return nil, err
			}
			start, firstEnd, elements = i+1, -1, 1
		}
	}
	if err := end(len(pattern)); err != nil {
		return nil, err
	}
	return alternatives, nil
}

func rewriteAsTesting(element string) string {
	var rewritten strings.Builder
	for _, r := range element {
		switch {
		case unicode.IsSpace(r):
			rewritten.WriteByte('_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			rewritten.WriteString(quoted[1 : len(quoted)-1])
		default:
			rewritten.WriteRune(r)
		}
	}
	return rewritten.String()
}

func runsAtTopLevel(run, skip []topLevelAlternative, test string) bool {
	matches := func(alternative topLevelAlternative) bool { return alternative.first.MatchString(test) }
	if run != nil && !slices.ContainsFunc(run, matches) {
		return false
	}
	if first := slices.IndexFunc(skip, matches); first >= 0 {
		return skip[first].elements > 1
	}
	return true
}

func TestAnEmptyMemorySelectionReadsPatternsAsTheTestingPackageDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		run, skip, test string
		runs            bool
	}{
		{"", "", "TestA", true},
		{"^(?:TestA|TestB)$", "", "TestB", true},
		{"^(?:TestA|TestB)$", "", "TestC", false},
		{"TestA/sub", "", "TestA", true},
		{"TestX/sub|TestA", "", "TestA", true},
		{"TestA[/|]?", "", "TestA", true},
		{`TestA\/x`, "", "TestA", false},
		{"^Test[ -z]$", "", "TestA", false},
		{"^Test[ -z]$", "", "Testa", true},
		{`\QTestA`, "", "TestA", true},
		{"", "TestA", "TestA", false},
		{"", "TestA/sub", "TestA", true},
		{"", "TestA/sub|TestA", "TestA", true},
		{"", "TestA|TestA/sub", "TestA", false},
		{"", "TestB|TestA", "TestA", false},
	} {
		runs, err := topLevelMatchOf(row.run)
		if err != nil {
			t.Fatal(err)
		}
		skips, err := topLevelMatchOf(row.skip)
		if err != nil {
			t.Fatal(err)
		}
		if got := runsAtTopLevel(runs, skips, row.test); got != row.runs {
			t.Errorf("-test.run %q -test.skip %q runs %s: %v, want %v", row.run, row.skip, row.test, got, row.runs)
		}
	}
}

func memorySelectors(t *testing.T) map[string]memorySelector {
	t.Helper()
	target := os.Getenv("TEST_TARGET")
	path, given := os.LookupEnv(memorySelectorsEnv)
	if !given {
		if target != "" {
			t.Fatalf("Bazel runs %s with no %s, the runfile that holds each target's -test.run and -test.skip", target, memorySelectorsEnv)
		}
		t.Logf("%s is unset, so this run outside Bazel checks no target's selection of the memory parts", memorySelectorsEnv)
		return nil
	}
	root := os.Getenv("TEST_SRCDIR")
	if root == "" || !filepath.IsLocal(filepath.FromSlash(path)) {
		t.Fatalf("%s=%q must name a runfile under TEST_SRCDIR (%q)", memorySelectorsEnv, path, root)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
	if err != nil {
		t.Fatalf("read the targets' selections that %s names: %v", memorySelectorsEnv, err)
	}
	var selectors map[string]memorySelector
	if err := json.Unmarshal(data, &selectors); err != nil {
		t.Fatalf("decode the targets' selections that %s names: %v", memorySelectorsEnv, err)
	}
	if _, rule, _ := strings.Cut(target, ":"); target != "" {
		_, named := selectors[rule]
		if _, base := selectors[shardSuffix.ReplaceAllString(rule, "")]; !named && !base {
			t.Fatalf("%s names %d targets' selections, none of them %s's or its shard 0's, which runs this test", memorySelectorsEnv, len(selectors), target)
		}
	}
	return selectors
}

func selectionOf(selector memorySelector) (func(string) bool, error) {
	compile := func(flag string, pattern *string) (*regexp.Regexp, error) {
		if pattern == nil || flag == "-test.skip" && *pattern == "" {
			return nil, nil
		}
		if strings.Contains(*pattern, "/") {
			return nil, fmt.Errorf("%s %q names subtests, and this check reads patterns of top-level tests alone", flag, *pattern)
		}
		return regexp.Compile(*pattern)
	}
	run, err := compile("-test.run", selector.Run)
	if err != nil {
		return nil, err
	}
	skip, err := compile("-test.skip", selector.Skip)
	if err != nil {
		return nil, err
	}
	return func(test string) bool {
		return (run == nil || run.MatchString(test)) && (skip == nil || !skip.MatchString(test))
	}, nil
}

func writeLimitParts() []shapePart {
	return []shapePart{
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByHeadings, []string{"a thousand headings"}},
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByParenUnderscores, []string{"42 KB of )_"}},
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByTableRows, []string{"a thousand table rows"}},
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByProse, []string{"900 KB of prose"}},
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByListItems, []string{"three thousand list items"}},
		{TestAWriteCannotGrowADocumentPastWhatOneUploadMayHoldByHardBreaksAndCode, []string{"two thousand hard breaks", "900 KB of a code block's text"}},
	}
}

func requireWriteLimits(t *testing.T) {
	const spec = "Before sentinel.\n"
	prose := func(bytes int) string { return strings.Repeat("word ", bytes/5) }
	shapes := []struct {
		name, spec, after, chunk string
		inserts                  int
		byBytes                  bool
	}{
		{"900 KB of prose", spec, "end", prose(900_000), 32, true},
		{"900 KB of a code block's text", spec, "end", "```\n" + strings.Repeat("a line of code, forty bytes long; more\n", 22_500) + "```\n", 32, true},
		{"42 KB of )_", spec, "end", strings.Repeat(")_", 21_000), 5, false},
		{"a thousand headings", spec, "end", strings.Repeat("# a\n", 1_000), 18, false},
		{"two thousand hard breaks", spec, "end", strings.Repeat("a  \n", 2_000) + "a\n", 11, false},
		{"three thousand list items", spec, "end", strings.Repeat("- a\n", 3_000), 6, false},
		{"a thousand table rows", spec + "\n| a | b |\n| - | - |\n| A10 | b |\n", "A10", strings.Repeat("| x | y |\n", 1_000), 8, false},
	}
	names := make([]string, 0, len(shapes))
	for _, shape := range shapes {
		names = append(names, shape.name)
	}
	mine := shapesOfThisPart(t, "TestAWriteCannotGrowADocumentPastWhatOneUploadMayHold", names, writeLimitParts())
	for _, shape := range shapes {
		if !mine[shape.name] {
			continue
		}
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			probe := func(format string, args ...any) {
				t.Logf("probe %7.3fs: %s", time.Since(began).Seconds(), fmt.Sprintf(format, args...))
			}
			accessLines := func(who string, output string) {
				for _, line := range strings.Split(output, "\n") {
					if strings.Contains(line, `"message":"dispatch: request"`) && !strings.Contains(line, "/healthz") {
						t.Logf("probe access %s: %.900s", who, line)
					}
				}
			}
			memory := newMemoryHarness(t)
			probe("harness cloned")
			insert := map[string]any{"op": "insert", "after": shape.after, "markdown": shape.chunk}
			server := memory.startIndexWokenWriter(t)
			probe("growth server ready, pid %d", server.pid)
			issue := server.createIssue(t, "Growth by "+shape.name, shape.spec)
			probe("issue created")
			before := server.text(t, issue.PrimaryArtifactID)
			probe("text read")
			refused, taken := false, 0
			var refusal []byte
			ctx := context.Background()
			tableCounts := func() map[string][3]int64 {
				counts := map[string][3]int64{}
				rows, err := memory.database.Pool.Query(ctx, `select relname, n_tup_ins, n_tup_upd, n_tup_del from pg_stat_user_tables`)
				if err != nil {
					t.Logf("probe: table stats: %v", err)
					return counts
				}
				defer rows.Close()
				for rows.Next() {
					var name string
					var inserted, updated, deleted int64
					if rows.Scan(&name, &inserted, &updated, &deleted) == nil {
						counts[name] = [3]int64{inserted, updated, deleted}
					}
				}
				return counts
			}
			countsBefore := tableCounts()
			var super bool
			if err := memory.database.Pool.QueryRow(ctx, `select rolsuper from pg_roles where rolname = current_user`).Scan(&super); err != nil {
				t.Logf("probe: role: %v", err)
			}
			if super {
				_, setErr := memory.database.Pool.Exec(ctx, `alter system set log_min_duration_statement = '15ms'`)
				_, reloadErr := memory.database.Pool.Exec(ctx, `select pg_reload_conf()`)
				t.Logf("probe: superuser; log_min_duration_statement 15ms: %v %v", setErr, reloadErr)
			} else {
				t.Logf("probe: not a superuser; no statement log")
			}
			loopStart := 0
			server.unindexed(t, func() {
				probe("lease held and the worker's skip seen")
				loopStart = server.output.Len()
				stopSampling := make(chan struct{})
				var sampling sync.WaitGroup
				samples, waits, ticks := map[string]int{}, map[string]int{}, 0
				sampling.Add(1)
				go func() {
					defer sampling.Done()
					for {
						select {
						case <-stopSampling:
							return
						default:
						}
						rows, err := memory.database.Pool.Query(ctx, `select coalesce(wait_event_type, '') || ':' || coalesce(wait_event, ''), left(regexp_replace(query, '\s+', ' ', 'g'), 220) from pg_stat_activity where datname = current_database() and state = 'active' and pid <> pg_backend_pid()`)
						if err != nil {
							t.Logf("probe: sample: %v", err)
							return
						}
						ticks++
						for rows.Next() {
							var wait, query string
							if rows.Scan(&wait, &query) == nil {
								samples[query]++
								waits[wait]++
							}
						}
						rows.Close()
						time.Sleep(2 * time.Millisecond)
					}
				}()
				defer func() {
					close(stopSampling)
					sampling.Wait()
					probe("db sampling done: %d ticks", ticks)
					type count struct {
						key string
						n   int
					}
					var top []count
					for key, n := range samples {
						top = append(top, count{key, n})
					}
					slices.SortFunc(top, func(a, b count) int { return b.n - a.n })
					for index, entry := range top {
						if index >= 40 {
							break
						}
						t.Logf("probe db sample %5d: %s", entry.n, entry.key)
					}
					for key, n := range waits {
						t.Logf("probe db wait %5d: %s", n, key)
					}
				}()
				for index := range shape.inserts {
					cpuBefore := readProcCPUSeconds(server.pid)
					sent := time.Now()
					answer := server.edit(t, issue.PrimaryArtifactID, insert)
					probe("insert %d answered %d in %s, server cpu %.3fs", index+1, answer.status, time.Since(sent).Round(time.Millisecond), readProcCPUSeconds(server.pid)-cpuBefore)
					t.Logf("insert %d: %d: %.200s", index+1, answer.status, answer.body)
					switch {
					case answer.status == http.StatusOK && !refused:
						var result struct {
							Changed bool `json:"changed"`
						}
						if err := json.Unmarshal(answer.body, &result); err != nil {
							t.Errorf("decode insert %d's success response: %v", index+1, err)
							continue
						}
						if !result.Changed {
							t.Errorf("insert %d answered 200 without changing the document: %.300s", index+1, answer.body)
							continue
						}
						taken++
					case refusedWithAdvice(answer):
						if !refused {
							refusal = answer.body
						}
						refused = true
					default:
						t.Errorf("insert %d answered %d %.300s, want 200 until one is refused with 413 CAP_EXCEEDED saying to shorten the change, and 413 after it", index+1, answer.status, answer.body)
					}
				}
			})
			probe("lease released; no block-index pass in the window")
			if super {
				_, setErr := memory.database.Pool.Exec(ctx, `alter system reset log_min_duration_statement`)
				_, reloadErr := memory.database.Pool.Exec(ctx, `select pg_reload_conf()`)
				t.Logf("probe: statement log reset: %v %v", setErr, reloadErr)
			}
			accessLines("growth", server.outputFrom(loopStart))
			if !refused {
				t.Errorf("all %d inserts were taken, want the document's growth refused", shape.inserts)
			}
			if taken == 0 {
				t.Errorf("no insert of %d bytes grew the document before the first refusal (%s), want the growth to reach the cap: a refusal of the first insert proves no growth", len(shape.chunk), refusal)
			}
			server.get(t, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks")
			probe("blocks read")
			text := server.text(t, issue.PrimaryArtifactID)
			probe("text read, %d bytes", len(text))
			if taken > 0 && len(text) <= len(before) {
				t.Errorf("after %d inserts reported a change, the stored document has %d bytes, want more than the original %d", taken, len(text), len(before))
			}
			t.Logf("%s: %d inserts of %d bytes left a %d-byte document; the first refused insert answered %s", shape.name, taken, len(shape.chunk), len(text), refusal)
			if shape.byBytes {
				if fill := documentCap - len(text) - 64; fill > 0 {
					if answer := server.edit(t, issue.PrimaryArtifactID, map[string]any{"op": "insert", "after": "end", "markdown": prose(fill)}); answer.status != http.StatusOK {
						t.Errorf("fill the document to the cap: %d %.300s, want 200", answer.status, answer.body)
					}
				}
				text = server.text(t, issue.PrimaryArtifactID)
			}
			server.stop(t)
			probe("growth server stopped")
			time.Sleep(1200 * time.Millisecond)
			countsAfter := tableCounts()
			type delta struct {
				name string
				d    [3]int64
			}
			var deltas []delta
			for name, after := range countsAfter {
				was := countsBefore[name]
				d := [3]int64{after[0] - was[0], after[1] - was[1], after[2] - was[2]}
				if d[0]+d[1]+d[2] > 0 {
					deltas = append(deltas, delta{name, d})
				}
			}
			slices.SortFunc(deltas, func(a, b delta) int {
				return int((b.d[0] + b.d[1] + b.d[2]) - (a.d[0] + a.d[1] + a.d[2]))
			})
			for _, entry := range deltas {
				t.Logf("probe rows over the growth: %-48s ins %7d upd %7d del %7d", entry.name, entry.d[0], entry.d[1], entry.d[2])
			}
			probe("table deltas read (after a 1.2 s pause)")
			for _, write := range []struct {
				name string
				op   map[string]any
				want func(response) bool
			}{
				{"a refused insert", insert, refusedWithAdvice},
				{"a one-word edit", map[string]any{"op": "replace", "find": "sentinel", "with": "marker"}, func(answer response) bool { return answer.status == http.StatusOK }},
			} {
				drained := time.Now()
				memory.drainBeforeStart(t, "0")
				probe("drain before the cold server for %s took %s", write.name, time.Since(drained).Round(time.Millisecond))
				cold := memory.start(t)
				probe("cold server ready for %s", write.name)
				var answer response
				peak := cold.peakAboveIdle(t, func() { answer = cold.edit(t, issue.PrimaryArtifactID, write.op) })
				probe("%s measured", write.name)
				cold.stop(t)
				probe("cold server stopped")
				accessLines("cold", cold.output.String())
				t.Logf("%s: %s of the %d-byte document answered %d, %d MiB above idle: %.200s", shape.name, write.name, len(text), answer.status, peak>>20, answer.body)
				if !write.want(answer) {
					t.Errorf("%s answered %d %.300s", write.name, answer.status, answer.body)
				}
				if peak > requestMemoryBound {
					t.Errorf("%s of the %d-byte document held %d MiB above idle, want at most %d MiB", write.name, len(text), peak>>20, requestMemoryBound>>20)
				}
			}
			drained := time.Now()
			memory.drainBeforeStart(t, "0")
			probe("drain before the reader took %s", time.Since(drained).Round(time.Millisecond))
			reader := memory.start(t)
			probe("reader ready")
			text = reader.text(t, issue.PrimaryArtifactID)
			probe("reader text read")
			upload, err := reader.tryUploadNamed("multipart", issue.Key, "spec.md", text)
			probe("upload answered")
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%s: an upload of its own %d-byte text answered %d %.200s", shape.name, len(text), upload.status, upload.body)
			if upload.status != http.StatusCreated {
				t.Errorf("an upload of the document's own %d-byte text answered %d %.300s, want 201", len(text), upload.status, upload.body)
			}
			memory.waitForSettlement(t, upload)
			probe("upload settled")
			accessLines("reader", reader.output.String())
			reader.kill(t)
			probe("reader killed")
		})
	}
}

func refusedWithAdvice(answer response) bool {
	return answer.status == http.StatusRequestEntityTooLarge && strings.Contains(string(answer.body), `"code":"CAP_EXCEEDED"`) &&
		strings.Contains(string(answer.body), "shorten the change, or split the document")
}

// If this test fails because it is brittle, delete it.
func TestAskEditsAndAnswersCannotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	const asks = 40
	var spec strings.Builder
	spec.WriteString("Before sentinel.\n")
	for index := range asks {
		fmt.Fprintf(&spec, "\n:::ask{#ask-%d urgency=\"med\" multiple=\"false\" state=\"open\"}\nQuestion %d?\n:::\n", index, index)
	}
	prose := strings.Repeat("word ", 6_300)
	for _, route := range []struct {
		name, method, path string
		body               map[string]any
		refuses            bool
	}{
		{"PATCH /api/v1/asks/{id}", http.MethodPatch, "", map[string]any{"options": []map[string]string{{"label": "A", "description": prose}}}, true},
		{"POST /api/v1/asks/{id}/answer", http.MethodPost, "/answer", map[string]any{"text": prose, "expected_edited_at": nil}, false},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			memory := newMemoryHarness(t)
			body, err := json.Marshal(route.body)
			if err != nil {
				t.Fatalf("encode the write: %v", err)
			}
			server := memory.start(t)
			issue := server.createIssue(t, "Ask growth by "+route.name, spec.String())
			refused := false
			for index, askID := range server.blockAsks(t, issue.Key, asks) {
				var answer response
				peak := server.peakAboveIdle(t, func() {
					answer = server.send(t, route.method, "/api/v1/asks/"+askID+route.path, "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
				})
				t.Logf("write %d: %d, %d MiB above idle with what earlier writes left: %.200s", index+1, answer.status, peak>>20, answer.body)
				switch {
				case answer.status == http.StatusOK && !refused:
				case route.refuses && refusedWithAdvice(answer):
					refused = true
				case route.refuses:
					t.Errorf("write %d answered %d %.300s, want 200 until one is refused with 413 CAP_EXCEEDED saying to shorten the change, and 413 after it", index+1, answer.status, answer.body)
				default:
					t.Errorf("answer %d answered %d %.300s, want 200", index+1, answer.status, answer.body)
				}
			}
			if route.refuses && !refused {
				t.Errorf("all %d writes were taken, want the document's growth refused", asks)
			}
			server.get(t, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks")
			text := server.text(t, issue.PrimaryArtifactID)
			server.stop(t)
			if len(text) > documentCap {
				t.Errorf("the document's markdown is %d bytes, past the %d-byte cap", len(text), documentCap)
			}
			cold := memory.start(t)
			var answer response
			peak := cold.peakAboveIdle(t, func() {
				answer = cold.edit(t, issue.PrimaryArtifactID, map[string]any{"op": "replace", "find": "sentinel", "with": "marker"})
			})
			cold.kill(t)
			t.Logf("%s: a one-word edit of the %d-byte document answered %d, %d MiB above idle: %.200s", route.name, len(text), answer.status, peak>>20, answer.body)
			if answer.status != http.StatusOK {
				t.Errorf("a one-word edit answered %d %.300s, want 200", answer.status, answer.body)
			}
			if peak > requestMemoryBound {
				t.Errorf("a one-word edit of the %d-byte document held %d MiB above idle, want at most %d MiB", len(text), peak>>20, requestMemoryBound>>20)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAsksTextIsWeighedBeforeItIsRendered(t *testing.T) {
	t.Parallel()
	memory := newMemoryHarness(t)
	server := memory.start(t)
	issue := server.createIssue(t, "Ask text", "Before.\n\n:::ask{#ask-0 urgency=\"med\" multiple=\"false\" state=\"open\"}\nQuestion 0?\n:::\n")
	askID := server.blockAsks(t, issue.Key, 1)[0]
	question := strings.Repeat("_\n", 12_999)
	for _, description := range []struct{ name, text string }{
		{"6,000 characters of )_", strings.Repeat(")_", 3_000)},
		{"3,000 lines", strings.Repeat("a\n", 3_000)},
	} {
		body, err := json.Marshal(map[string]any{
			"question": question,
			"options":  []map[string]string{{"label": "A", "description": description.text}},
		})
		if err != nil {
			t.Fatalf("encode the edit: %v", err)
		}
		var answer response
		started := time.Now()
		peak := server.peakAboveIdle(t, func() {
			answer = server.send(t, http.MethodPatch, "/api/v1/asks/"+askID, "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
		})
		elapsed := time.Since(started)
		t.Logf("an option description of %s: %d in %s, %d MiB above idle: %.200s", description.name, answer.status, elapsed, peak>>20, answer.body)
		if answer.status != http.StatusRequestEntityTooLarge || !strings.Contains(string(answer.body), "this write's text weighs at least") {
			t.Errorf("an option description of %s answered %d %.300s, want 413 CAP_EXCEEDED naming the text's weight", description.name, answer.status, answer.body)
		}
		if peak > requestMemoryBound {
			t.Errorf("refusing an option description of %s held %d MiB above idle, want at most %d MiB", description.name, peak>>20, requestMemoryBound>>20)
		}
		if elapsed > 10*time.Second {
			t.Errorf("refusing an option description of %s took %s, want at most 10s", description.name, elapsed)
		}
	}
	server.kill(t)
}

func TestReturnedAnswersCannotGrowADocumentPastWhatOneUploadMayHold(t *testing.T) {
	t.Parallel()
	requireMemoryLinux(t)
	run := memorySnapshotRunKey(t)
	writes := memorySnapshotFromSeed(t, "writes "+run, writeReturnedAnswers)
	coldPeaks(t, "returned answers", run, writes)
}

func writeReturnedAnswers(t *testing.T, memory *memoryHarness) createdIssue {
	t.Helper()
	const asks = 40
	var spec, blocks strings.Builder
	spec.WriteString("Before sentinel.\n")
	for index := range asks {
		block := fmt.Sprintf("\n:::ask{#ask-%d urgency=\"med\" multiple=\"false\"}\nQuestion %d?\n:::\n", index, index)
		spec.WriteString(block)
		blocks.WriteString(block)
	}
	body, err := json.Marshal(map[string]any{"text": strings.Repeat("word ", 6_400), "expected_edited_at": nil})
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	tooLong, err := json.Marshal(map[string]any{"text": strings.Repeat("word ", 180_000), "expected_edited_at": nil})
	if err != nil {
		t.Fatalf("encode the answer past the bound: %v", err)
	}
	server := memory.start(t)
	issue := server.createIssue(t, "Returned answers", spec.String())
	askIDs := server.blockAsks(t, issue.Key, asks)
	refusal := server.send(t, http.MethodPost, "/api/v1/asks/"+askIDs[0]+"/answer", "application/json", bytes.NewReader(tooLong), http.Header{"X-Dispatch-User": {"alice"}})
	t.Logf("a 900,000-character answer: %d %.200s", refusal.status, refusal.body)
	if refusal.status != http.StatusBadRequest || !strings.Contains(string(refusal.body), `"code":"CAP_EXCEEDED"`) || !strings.Contains(string(refusal.body), "(900000/32000)") {
		t.Errorf("a 900,000-character answer answered %d %.300s, want 400 CAP_EXCEEDED naming its length", refusal.status, refusal.body)
	}
	for index, askID := range askIDs {
		if answer := server.send(t, http.MethodPost, "/api/v1/asks/"+askID+"/answer", "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}}); answer.status != http.StatusOK {
			t.Fatalf("answer %d: %d %.300s, want 200", index+1, answer.status, answer.body)
		}
		if answer := server.edit(t, issue.PrimaryArtifactID, map[string]any{"op": "delete", "block": fmt.Sprintf("ask-%d", index)}); answer.status != http.StatusOK {
			t.Fatalf("delete block %d: %d %.300s, want 200", index+1, answer.status, answer.body)
		}
	}
	memory.waitForSettled(t, issue.PrimaryArtifactID)
	var answer response
	peak := server.peakAboveIdle(t, func() {
		answer = server.edit(t, issue.PrimaryArtifactID, map[string]any{"op": "insert", "after": "end", "markdown": blocks.String()})
		memory.waitForSettled(t, issue.PrimaryArtifactID)
	})
	text := server.text(t, issue.PrimaryArtifactID)
	server.stop(t)
	t.Logf("returning %d answered blocks in one %d-byte edit answered %d and left a %d-byte document, %d MiB above idle with its settlement", asks, blocks.Len(), answer.status, len(text), peak>>20)
	if answer.status != http.StatusOK {
		t.Fatalf("the edit returning the blocks answered %d %.300s, want 200", answer.status, answer.body)
	}
	if len(text) > documentCap {
		t.Errorf("returning the blocks left a %d-byte document, past the %d-byte cap", len(text), documentCap)
	}
	if peak > requestMemoryBound {
		t.Errorf("the edit returning the blocks and its settlement held %d MiB above idle, want at most %d MiB", peak>>20, requestMemoryBound>>20)
	}
	return issue
}

var sentinelEdit = map[string]any{"op": "replace", "find": "sentinel", "with": "marker"}

// If this test fails because it is brittle, delete it.
func TestTheMarginStaysWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireMemoryLinux(t)
	var spec strings.Builder
	spec.WriteString("Before sentinel.\n\n")
	for index := range 100 {
		fmt.Fprintf(&spec, "q%02dx ", index)
	}
	spec.WriteString("\n")
	suggestion := func(replacement string) func(index int, _ []string) map[string]any {
		return func(index int, _ []string) map[string]any {
			return map[string]any{
				"body":       "a suggestion",
				"anchor":     map[string]any{"artifact": "spec", "quote": fmt.Sprintf("q%02dx", index)},
				"suggestion": map[string]string{"replace_with": replacement},
			}
		}
	}
	sentence := strings.Repeat("A sentence of ordinary length. ", 16)
	ordinary := func(index int, roots []string) map[string]any {
		switch {
		case index%6 == 5:
			return map[string]any{"body": sentence, "reply_to": roots[len(roots)-1]}
		case index%3 == 0:
			return suggestion(sentence)(index, roots)
		default:
			return map[string]any{"body": sentence, "anchor": map[string]any{"artifact": "spec", "quote": fmt.Sprintf("q%02dx", index)}}
		}
	}
	for _, shape := range []struct {
		name     string
		comments int
		comment  func(index int, roots []string) map[string]any
		allTaken bool
	}{
		{"32 suggestions of 900 KB", 32, suggestion(strings.Repeat("a", 900_000)), false},
		{"96 suggestions of 900 KB", 96, suggestion(strings.Repeat("a", 900_000)), false},
		{"suggestions of 255,000 bytes to the margin's bound", 5, suggestion(strings.Repeat("a", 255_000)), false},
		{"an ordinary workload", 72, ordinary, true},
	} {
		t.Run(shape.name, func(t *testing.T) {
			t.Parallel()
			run := memorySnapshotRunKey(t)
			writes := memorySnapshotFromSeed(t, "writes "+run, func(t *testing.T, memory *memoryHarness) createdIssue {
				server := memory.start(t)
				issue := server.createIssue(t, "Margin of "+shape.name, spec.String())
				var roots []string
				taken, refused, heaviest := 0, 0, int64(0)
				for index := range shape.comments {
					request := shape.comment(index, roots)
					body, err := json.Marshal(request)
					if err != nil {
						t.Fatalf("encode comment %d: %v", index+1, err)
					}
					var answer response
					peak := server.peakAboveIdle(t, func() {
						answer = server.send(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", "application/json", bytes.NewReader(body), http.Header{"X-Dispatch-User": {"alice"}})
					})
					heaviest = max(heaviest, peak)
					switch {
					case answer.status == http.StatusCreated:
						taken++
						var created struct{ ID string }
						if err := json.Unmarshal(answer.body, &created); err != nil {
							t.Fatalf("decode comment %d: %v", index+1, err)
						}
						if _, reply := request["reply_to"]; !reply {
							roots = append(roots, created.ID)
						}
					case answer.status == http.StatusRequestEntityTooLarge && strings.Contains(string(answer.body), `"code":"CAP_EXCEEDED"`):
						refused++
					default:
						t.Fatalf("comment %d answered %d %.300s, want 201 or 413 CAP_EXCEEDED", index+1, answer.status, answer.body)
					}
				}
				server.stop(t)
				t.Logf("%s: %d taken, %d refused 413, the heaviest request %d MiB above idle", shape.name, taken, refused, heaviest>>20)
				if heaviest > requestMemoryBound {
					t.Errorf("%s: a comment held %d MiB above idle, want at most %d MiB", shape.name, heaviest>>20, requestMemoryBound>>20)
				}
				if shape.allTaken && refused > 0 {
					t.Errorf("%s: %d of %d comments refused, want every one taken", shape.name, refused, shape.comments)
				}
				return issue
			})
			coldPeaks(t, shape.name, run, writes)
		})
	}
}

type fullMarginPart string

const (
	fullMarginHeaviest           fullMarginPart = "heaviest"
	fullMarginEmptyFootnotes     fullMarginPart = "empty footnote definitions"
	fullMarginEmptyListItems     fullMarginPart = "empty list items"
	fullMarginParenUnderscores   fullMarginPart = ")_"
	fullMarginTwoColumnTables    fullMarginPart = "two-column tables"
	fullMarginHTMLSpans          fullMarginPart = "HTML spans"
	fullMarginHardBreaks         fullMarginPart = "hard breaks"
	fullMarginImages             fullMarginPart = "images"
	fullMarginOther              fullMarginPart = "other"
	fullMarginLast               fullMarginPart = "last"
	fullMarginDelimiters         fullMarginPart = "delimiters"
	fullMarginFourColumnTable    fullMarginPart = "four-column table"
	fullMarginAutolinks          fullMarginPart = "autolinks"
	fullMarginBreaksAndFootnotes fullMarginPart = "breaks and footnotes"
)

var fullMarginDocumentIndexSlot = sync.OnceValue(func() chan struct{} {
	slot := make(chan struct{}, 2)
	for range cap(slot) {
		slot <- struct{}{}
	}
	return slot
})

func fullMarginParts() map[fullMarginPart]shapePart {
	return map[fullMarginPart]shapePart{
		fullMarginHeaviest:           {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound, []string{"headings"}},
		fullMarginEmptyFootnotes:     {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForEmptyFootnoteDefinitions, []string{"empty footnote definitions"}},
		fullMarginEmptyListItems:     {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForEmptyListItems, []string{"empty list items"}},
		fullMarginParenUnderscores:   {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForParenUnderscores, []string{")_"}},
		fullMarginTwoColumnTables:    {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForTwoColumnTables, []string{"a two-column table"}},
		fullMarginHTMLSpans:          {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForHTMLSpans, []string{"HTML spans"}},
		fullMarginHardBreaks:         {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForHardBreaks, []string{"hard breaks of two spaces"}},
		fullMarginImages:             {TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBoundForImages, []string{"images", "linked images"}},
		fullMarginOther:              {TestTheOtherHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound, []string{"list items"}},
		fullMarginLast:               {TestTheLastHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound, []string{"empty quotes"}},
		fullMarginDelimiters:         {TestDelimiterRunsWithAFullMarginStayWithinTheMemoryBound, []string{"a_b*"}},
		fullMarginFourColumnTable:    {TestFourColumnTablesWithAFullMarginStayWithinTheMemoryBound, []string{"a four-column table"}},
		fullMarginAutolinks:          {TestAutolinksWithAFullMarginStayWithinTheMemoryBound, []string{"autolinks"}},
		fullMarginBreaksAndFootnotes: {TestBackslashHardBreaksAndFootnoteReferencesWithAFullMarginStayWithinTheMemoryBound, []string{"hard breaks of a backslash", "footnote references"}},
	}
}

func TestTheHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginHeaviest, 1)
}

func TestTheOtherHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginOther, 1)
}

func TestTheLastHeaviestDocumentsWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginLast, 1)
}

func TestDelimiterRunsWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginDelimiters, 1)
}

func TestFourColumnTablesWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginFourColumnTable, 1)
}

func TestAutolinksWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginAutolinks, 1)
}

func TestBackslashHardBreaksAndFootnoteReferencesWithAFullMarginStayWithinTheMemoryBound(t *testing.T) {
	t.Parallel()
	requireFullMarginMemoryBound(t, fullMarginBreaksAndFootnotes, 2)
}

func requireFullMarginMemoryBound(t *testing.T, part fullMarginPart, want int) {
	t.Helper()
	builds := heaviestAdmittedBuilds()
	names := make([]string, 0, len(builds))
	for _, build := range builds {
		names = append(names, build.name)
	}
	table := fullMarginParts()
	parts := make([]shapePart, 0, len(table))
	for _, name := range slices.Sorted(maps.Keys(table)) {
		parts = append(parts, table[name])
	}
	mine := shapesOfThisPart(t, "Test", names, parts)
	if own := table[part].shapes; len(own) != len(mine) || slices.ContainsFunc(own, func(shape string) bool { return !mine[shape] }) {
		t.Fatalf("%s runs the full-margin part %q, whose shapes %q are another test's", t.Name(), part, own)
	}
	selected := builds[:0]
	for _, build := range builds {
		if mine[build.name] {
			selected = append(selected, build)
		}
	}
	if len(selected) != want {
		t.Fatalf("full-margin part %q has %d of %d shapes, want %d", part, len(selected), len(builds), want)
	}
	var documentIndexSlot chan struct{}
	switch part {
	case fullMarginHeaviest, fullMarginEmptyFootnotes, fullMarginEmptyListItems, fullMarginParenUnderscores,
		fullMarginTwoColumnTables, fullMarginHTMLSpans, fullMarginHardBreaks, fullMarginImages:
		documentIndexSlot = fullMarginDocumentIndexSlot()
	}
	replacement := strings.Repeat("a", 255_000)
	edit := map[string]any{"op": "replace", "find": "word", "with": "wore", "occurrence": 0}
	for _, build := range selected {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			if part == fullMarginDelimiters {
				requireLiveUploadSettles(t)
			}
			markdown, units, err := heaviestAdmitted(build)
			if err != nil {
				t.Fatal(err)
			}
			if units != build.units {
				t.Logf("the heaviest %s the limit admits: its count %d is stale, the search found %d; update the count in memory_shapes_test.go", build.name, build.units, units)
			}
			shape := admittedShape{name: build.name, markdown: markdown}
			stored := fullMarginStoredCopy(t, shape, documentIndexSlot)
			noMarginDB, artifactID := stored.open(t)
			if documentIndexSlot == nil {
				dispatchSlots.reserve(t, 2)
			}

			group := atOnce(t)
			var noMarginAnswer, fullMarginAnswer response
			noMargin := &memoryWindow{
				name: "no-margin edit", harness: noMarginDB, kind: liveHeapWindow, kill: true,
				during: func(p *memoryServer) error {
					var err error
					noMarginAnswer, err = p.tryEdit(artifactID, edit)
					return err
				},
			}
			group.start(noMargin)

			run := memorySnapshotRunKey(t)
			margin := memorySnapshot(t, "margin "+shape.name+" "+run, &stored.built, func(t *testing.T, h *memoryHarness) int {
				taken := 0
				h.buildSnapshotFixture(t, documentIndexSlot, func(ctx context.Context, handler http.Handler) error {
					for {
						body, err := json.Marshal(map[string]any{
							"body":       "a suggestion",
							"anchor":     map[string]any{"artifact": artifactID, "quote": "word", "occurrence": taken},
							"suggestion": map[string]string{"replace_with": replacement},
						})
						if err != nil {
							return fmt.Errorf("encode the suggestion: %w", err)
						}
						answer := postMemoryFixture(ctx, handler, "/api/v1/issues/"+h.issue+"/comments", bytes.NewReader(body), "X-Dispatch-User", "alice")
						if taken < 4 {
							if answer.Code != http.StatusCreated {
								return fmt.Errorf("suggestion %d answered %d %.300s, want 201", taken+1, answer.Code, answer.Body.Bytes())
							}
							taken++
							continue
						}
						var refusal struct {
							Code  string `json:"code"`
							Error string `json:"error"`
						}
						const documentMarginLimit = "a document's margin holds at most 1 MiB (1048576 bytes)"
						if answer.Code != http.StatusRequestEntityTooLarge || json.Unmarshal(answer.Body.Bytes(), &refusal) != nil ||
							refusal.Code != "CAP_EXCEEDED" || !strings.Contains(refusal.Error, documentMarginLimit) {
							return fmt.Errorf("suggestion %d answered %d %.300s, want 413 CAP_EXCEEDED naming %q", taken+1, answer.Code, answer.Body.Bytes(), documentMarginLimit)
						}
						return nil
					}
				})
				return taken
			})
			textDB, taken := margin.open(t)
			group.waitFor(noMargin)
			if documentIndexSlot != nil {
				dispatchSlots.reserve(t, 2)
			}
			name := shape.name + " with a full margin"
			fullMargin := &memoryWindow{
				name: "full-margin edit", kind: liveHeapWindow, kill: true,
				during: func(p *memoryServer) error {
					var err error
					fullMarginAnswer, err = p.tryEdit(artifactID, edit)
					return err
				},
			}
			coldReadSchedule(t, group, name, shape.name+" "+run, &margin.built, textDB, artifactID, fullMargin)

			alone, full := noMargin.peak, fullMargin.peak
			recordColdLiveEdit(t, shape.name+" with no margin", noMarginAnswer, alone)
			t.Logf("%s: %d suggestions of %d bytes taken before the margin's bound", shape.name, taken, len(replacement))
			recordColdLiveEdit(t, name, fullMarginAnswer, full)
			if full-alone > marginEditAllowance {
				t.Errorf("%s: a cold one-word edit held %d MiB of live heap above idle, %d MiB more than with no margin, want at most %d MiB more", name, full>>20, (full-alone)>>20, marginEditAllowance>>20)
			}
		})
	}
}

func TestVersionsPastTheDecodeCapRebuildTheDocument(t *testing.T) {
	t.Parallel()
	const (
		name   = "item-cap.md"
		first  = "First saved version.\n"
		second = "Second saved version.\n"
		lead   = "Kept paragraph."
	)
	ctx := t.Context()
	memory := newMemoryHarness(t)
	server := memory.startWriter(t, "GOGC=200")
	upload := func(markdown string) uploadResult {
		t.Helper()
		answer, err := server.tryUploadNamed("multipart", memory.issue, name, markdown)
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	seed := upload(first)
	if seed.status != http.StatusCreated || seed.artifactID == "" {
		t.Fatalf("create the document: status %d body %.500s, want 201 and an artifact ID", seed.status, seed.body)
	}
	artifactID := seed.artifactID
	if answer := upload(second); answer.status != http.StatusCreated || answer.artifactID != artifactID {
		t.Fatalf("upload the second saved version: status %d body %.500s, want 201 for %s", answer.status, answer.body, artifactID)
	}
	server.stop(t)

	history := docstest.HistoryBelowDecodeCap(t, lead, uint64(docs.MaxUpdateItems()))
	if _, err := docs.NewPgVersioned(memory.database).AppendUpdate(ctx, artifactID, history); err != nil {
		t.Fatalf("append the compact history just below the decode cap: %v", err)
	}
	if _, err := memory.database.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("clear the fixture's settlement marker so it does not open the room: %v", err)
	}
	stored := func() (versions, updates []string) {
		t.Helper()
		if err := memory.database.Pool.QueryRow(ctx, `select
			array(select case when markdown is not null then markdown else artifact_version_text(artifact_id, number) end from artifact_versions where artifact_id = $1 order by number),
			array(select version::text || ':' || md5(update) from doc_updates where artifact_id = $1 order by version)
		`, artifactID).Scan(&versions, &updates); err != nil {
			t.Fatalf("read the document's saved versions and update fingerprints: %v", err)
		}
		return versions, updates
	}
	beforeVersions, beforeUpdates := stored()
	if !slices.Equal(beforeVersions, []string{first, second}) || len(beforeUpdates) < 2 {
		t.Fatalf("fixture has %d versions and %d updates, want both original versions and a history to replace", len(beforeVersions), len(beforeUpdates))
	}

	server = memory.startWriter(t, "GOGC=200")
	address := fmt.Sprintf("ws%s/ws/doc/%s?schema_version=%d", strings.TrimPrefix(server.base, "http"), artifactID, pmdoc.SchemaVersion())
	room, response, err := gws.DefaultDialer.DialContext(server.waitCtx, address, http.Header{"X-Dispatch-User": {"alice"}})
	if err != nil {
		t.Fatalf("open the document's room: response=%v error=%v", response, err)
	}
	defer room.Close()

	next := lead + "\n\n" + strings.Repeat("z\n\n", 8191) + "z\n"
	refused := upload(next)
	if refused.status != http.StatusRequestEntityTooLarge || !strings.Contains(string(refused.body), `"code":"CAP_EXCEEDED"`) ||
		!strings.Contains(string(refused.body), fmt.Sprintf("past the %d items ygo decodes in one update", docs.MaxUpdateItems())) ||
		!strings.Contains(string(refused.body), "Close it in every browser, then upload again after two minutes") {
		t.Fatalf("upload with the room open: status %d body %.500s, want 413 CAP_EXCEEDED advising the reader to close the room", refused.status, refused.body)
	}
	if versions, updates := stored(); !slices.Equal(versions, beforeVersions) || !slices.Equal(updates, beforeUpdates) {
		t.Fatalf("the refused upload changed the saved versions or stored updates (versions %d → %d, updates %d → %d)", len(beforeVersions), len(versions), len(beforeUpdates), len(updates))
	}
	if err := room.Close(); err != nil {
		t.Fatalf("close the document socket: %v", err)
	}
	server.stop(t)

	server = memory.startWriter(t, "GOGC=200")
	accepted := upload(next)
	if accepted.status != http.StatusCreated || accepted.artifactID != artifactID {
		t.Fatalf("upload with no room open: status %d body %.500s, want 201 for %s", accepted.status, accepted.body, artifactID)
	}
	var retired bool
	if err := memory.database.Pool.QueryRow(ctx, `select exists (
		select 1 from doc_retired_clients where artifact_id = $1 and client = $2
	)`, artifactID, int64(docstest.CapHistoryClient)).Scan(&retired); err != nil {
		t.Fatalf("read the compact history's retired client: %v", err)
	}
	if versions, updates := stored(); !retired || len(updates) != 1 || !slices.Equal(versions, []string{first, second, next}) {
		t.Fatalf("the accepted upload left %d versions and %d updates (history client retired: %t), want all three versions and only the rebuilt update", len(versions), len(updates), retired)
	}
	if text := server.text(t, artifactID); text != next {
		t.Fatalf("the rebuilt document reads %d bytes starting %.100q, want %d bytes of the accepted upload", len(text), text, len(next))
	}
}

func TestASpecOfFrontMatterAndTheMostHeadingsIsStored(t *testing.T) {
	t.Parallel()
	memory := newMemoryHarness(t)
	server := memory.start(t)
	issue := server.createIssue(t, "Front matter", "---\ntitle: a spec\n---\n\n"+strings.Repeat("# a\n", 16_384))
	if text := server.text(t, issue.PrimaryArtifactID); !strings.HasPrefix(text, "---\ntitle: a spec\n---\n") || strings.Count(text, "# a\n") != 16_384 {
		t.Fatalf("the spec reads back %d bytes opening %q, want its front matter and 16,384 headings", len(text), text[:min(len(text), 40)])
	}
	server.kill(t)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // a parallel test would add its allocations to this test process's TotalAlloc, which runtime.ReadMemStats reads.
func TestBlockPathsOfTheHeaviestTablesStayWithinTheMemoryBound(t *testing.T) {
	shapes := []admittedShape{{name: widestTableBuild.name, markdown: heaviestAdmittedNamed(t, widestTableBuild.name)}}
	for _, shape := range heaviestAdmittedShapes(t) {
		if strings.HasSuffix(shape.name, "table") {
			shapes = append(shapes, shape)
		}
	}
	if len(shapes) != 3 {
		t.Fatalf("found %d table shapes, want the widest table and the two- and four-column tables", len(shapes))
	}
	for _, shape := range shapes {
		t.Run(shape.name, func(t *testing.T) {
			tree, err := pmdoc.Parse(shape.markdown)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			started := time.Now()
			paths, rows, err := pmdoc.BlockPathsAndTableRows(tree)
			elapsed := time.Since(started)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("BlockPathsAndTableRows: %v", err)
			}
			allocated := int64(after.TotalAlloc - before.TotalAlloc)
			cells := 0
			for _, table := range rows {
				for _, row := range table {
					cells += len(row.Cells)
				}
			}
			t.Logf("%s: %d paths, %d cells listed, %d MiB allocated in %s", shape.name, len(paths), cells, allocated>>20, elapsed)
			if len(paths) < 3*pmdoc.MaxDocumentElements/16 {
				t.Errorf("%s: %d paths, want the table's every row, cell and paragraph", shape.name, len(paths))
			}
			if cells < pmdoc.MaxDocumentElements/16 {
				t.Errorf("%s: %d cells listed, want the table's every cell", shape.name, cells)
			}
			if allocated > requestMemoryBound {
				t.Errorf("BlockPathsAndTableRows of %s allocated %d MiB, want at most %d MiB", shape.name, allocated>>20, requestMemoryBound>>20)
			}
			runtime.GC()
			runtime.ReadMemStats(&before)
			started = time.Now()
			alone, err := pmdoc.TableRows(tree)
			elapsed = time.Since(started)
			runtime.ReadMemStats(&after)
			if err != nil {
				t.Fatalf("TableRows: %v", err)
			}
			allocated = int64(after.TotalAlloc - before.TotalAlloc)
			t.Logf("%s: TableRows alone, %d tables, %d MiB allocated in %s", shape.name, len(alone), allocated>>20, elapsed)
			if allocated > requestMemoryBound {
				t.Errorf("TableRows of %s allocated %d MiB, want at most %d MiB", shape.name, allocated>>20, requestMemoryBound>>20)
			}
		})
	}
}
