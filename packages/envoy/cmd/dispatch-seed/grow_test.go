package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// editingRoomSpan is the versions a grown document's editing-room updates were stored at, the
// first and the last, as its shape-seed-document line names them from the store's answers.
type editingRoomSpan struct{ first, last int64 }

// TestCountsGrowsADocumentPastTheNewDocumentLimit grows the smallest copy document heavier than
// a new document may be
// by the seed's own writer (writeLiveSpec, growLiveDocument) twice, each time on a database of its
// own, one after the other. Each time it reads back from the database what the grow stored - the
// blocks, the rendering and its weight, the structs of the stored state - finds that the same
// markdown sent as one new document is refused as too large, and holds the grow's one
// shape-seed-document line to what it read. The two grows then compare equal in every value of
// every table (assertSameShapeRows), leftOut's aside, and in the editing-room updates struct by
// struct: their client id, clocks, origins, parents, keys and text, each read from the stored
// updates. What the comparison leaves out of an editing-room update is the one value of it the
// seed does not choose, the client id of the document's creation, which SeedText's CRDT document
// draws at random (crdt.New in docs' encodeDocumentTree) and which an origin of the first update
// names, since its first paragraph follows the last one the creation wrote. The rows the service
// writes itself, the creation and the settlement's stamp of the ids the updates' blocks lack, are
// compared in their decoded content, as the repeat row compares every document's (leftOut's
// doc_updates entry), since the service draws their client ids and mints those ids.
//
// Last, the seed's compaction step (compactOwedDocuments, which a --counts seed runs after its
// start's settlement) folds each grow's stored history into its newest row, as the compaction
// sweep's start tick of a server would: doc_compaction_owed then holds no row, the grown document
// reads back whole from its one row, and the two grows compare equal again in every value of every
// table. The editing-room updates are compared before the compaction, which folds them into a
// state that keeps no update apart.
func TestCountsGrowsADocumentPastTheNewDocumentLimit(t *testing.T) {
	ctx := context.Background()
	const number = 1037
	// Each paragraph weighs at least one element, so a run of one more paragraph than the limit's
	// elements is heavier than a new document may be, and the smallest such run is past the
	// longest that a new document holds.
	blocks := newDocumentBlocks(number, pmdoc.MaxDocumentElements+1) + 1
	markdown := copyDocumentMarkdown(number, blocks)
	if heavierThanNew(copyDocumentMarkdown(number, blocks-1)) || !heavierThanNew(markdown) {
		t.Fatalf("%d blocks are not the smallest copy document heavier than a new document may be", blocks)
	}
	t.Logf("the smallest copy document heavier than a new document may be holds %d blocks (%d bytes)", blocks, len(markdown))

	type grown struct {
		database *store.Store
		run      *seedRun
		document documentPlan
		line     documentLine
	}
	var grows [2]grown
	for attempt := range grows {
		f := newSeedLockFixture(t)
		f.withDocumentService(t)
		var out bytes.Buffer
		f.run.out = &out
		refused := f.nextCopyDocument(number, blocks)
		index := f.nextCopyDocument(number, blocks)
		document := f.run.plan.documents[index]

		// The same markdown sent as one new document is refused as too large, and leaves no row.
		err := f.run.createLiveDocument(ctx, refused, markdown)
		if !errors.Is(err, pmdoc.ErrTooManyElements) {
			t.Fatalf("grow %d: the %d-block markdown sent as one new document: %v, want pmdoc.ErrTooManyElements", attempt+1, blocks, err)
		}
		if artifacts := countArtifact(t, f.database, f.run.plan.documents[refused].ID); artifacts != 0 {
			t.Errorf("grow %d: the refused new document left %d artifacts", attempt+1, artifacts)
		}
		t.Logf("grow %d: the %d-block markdown sent as one new document is refused: %v", attempt+1, blocks, err)

		if err := f.run.writeLiveSpec(ctx, index); err != nil {
			t.Fatalf("grow %d of %s: %v", attempt+1, document.RefKey, err)
		}
		// The block index tick drains what the settlement left owed, as it does after the seed's
		// documents (writeLiveDocuments): the grown document's whole index among it.
		if err := f.run.drainBlockIndex(ctx, settleBound(blocks)); err != nil {
			t.Fatalf("grow %d: drain the block index: %v", attempt+1, err)
		}
		line := requireDocumentLine(t, attempt+1, out.String(), document)
		requireGrownDocumentStored(t, attempt+1, f.database, document, line)
		grows[attempt] = grown{database: f.database, run: f.run, document: document, line: line}
	}

	spans := [2]map[string]editingRoomSpan{}
	updates := [2][]string{}
	for attempt, each := range grows {
		span := editingRoomSpan{each.line.EditingRoom.FirstVersion, each.line.EditingRoom.LastVersion}
		spans[attempt] = map[string]editingRoomSpan{each.document.ID: span}
		updates[attempt] = storedEditingRoomUpdates(t, each.database, each.document.ID, span)
	}
	if !slices.Equal(updates[0], updates[1]) {
		t.Errorf("the two grows of %s stored different editing-room updates (client id, clocks, origins, parents, keys or text):\nfirst:\n%s\nsecond:\n%s",
			grows[0].document.RefKey, strings.Join(updates[0], "\n"), strings.Join(updates[1], "\n"))
	}
	assertSameShapeRows(t, grows[0].database, grows[1].database, spans[0], spans[1])
	if !t.Failed() {
		first := strings.Split(updates[0][0], "\n")
		t.Logf("the two grows stored the same %d editing-room updates and the same rows of every table; the first update holds %d structs, beginning:\n%s",
			len(updates[0]), len(first)-1, strings.Join(first[:min(len(first), 5)], "\n"))
	}

	for attempt, each := range grows {
		compacted, err := each.run.compactOwedDocuments(ctx)
		if err != nil {
			t.Fatalf("grow %d: compact the documents doc_compaction_owed names: %v", attempt+1, err)
		}
		if compacted == 0 {
			t.Errorf("grow %d: the compaction compacted no document, and the grown one owed one", attempt+1)
		}
		requireGrownDocumentCompacted(t, attempt+1, each.database, each.document)
	}
	assertSameShapeRows(t, grows[0].database, grows[1].database, nil, nil)
}

// TestTheSeedAloneSettlesTheRemovableDocumentItGrows holds the settlement of a removable document
// the seed grows (growAndSettle) to the seed's own step. The upload's shared steps
// (docs.QueueNewArtifact, docs.WriteDocumentText, api.QueueArtifactEvent) arm no settlement of the
// document they create: the upload route schedules one once it has committed, and the seed settles
// the document once every editing-room update it plans for it is stored (settleShapeDocuments), so
// no settlement reads the document half grown, however long its updates take to store.
//
// The row runs growAndSettle's three steps on the seed's own writers, over the real document
// service and the test's Postgres, the service's timers on a fake clock at production's settle
// delay (docs.DefaultSettle, since Deps.Settle is left zero). It makes copy document 1 new with
// its first paragraph (createLiveDocument), stores the other two as an editing-room update
// (appendEditingRoomUpdates), and moves the fake past the settle delay, which fires every
// settlement a write armed for then and returns once each has run. The document must still hold
// its one version and owe its settlement. The seed's settlement must then write version 2, the
// whole planned text. A shared writer that armed the settlement itself fails the row at the move:
// that settlement writes version 2 before the seed settles.
func TestTheSeedAloneSettlesTheRemovableDocumentItGrows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newSeedLockFixture(t)
	settles := clocktest.New(time.Now())
	f.run.broker = events.NewBroker()
	f.run.documents = docs.New(docs.Deps{Store: f.database, Events: f.run.broker, Origins: seedOrigins, Clock: settles})
	f.run.editingRoom = docs.NewPgVersioned(f.database)
	// Shutdown's drain budget runs on the fake, which nothing moves at the cleanup, so the shared
	// wait is its one bound there.
	t.Cleanup(func() {
		if err := docstest.Shutdown(t, testwait.Context(t), f.run.documents); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	const number, blocks, made = 1, 3, 1
	index := f.nextCopyDocument(number, blocks)
	document := f.run.plan.documents[index]
	stored := func(t *testing.T) (newest int, markdown string, owed bool) {
		t.Helper()
		if err := f.database.Pool.QueryRow(ctx, `
			select coalesce(max(number), 0),
			       coalesce((select markdown from artifact_versions where artifact_id = $1::uuid order by number desc limit 1), ''),
			       exists (select 1 from doc_settlements_pending where artifact_id = $1::uuid)
			from artifact_versions where artifact_id = $1::uuid
		`, document.ID).Scan(&newest, &markdown, &owed); err != nil {
			t.Fatalf("read the newest version of %s and whether it owes a settlement: %v", document.RefKey, err)
		}
		return newest, markdown, owed
	}

	if err := f.run.createLiveDocument(ctx, index, copyDocumentMarkdown(number, made)); err != nil {
		t.Fatalf("make %s new with %d of its %d paragraphs: %v", document.RefKey, made, blocks, err)
	}
	grown, err := f.run.appendEditingRoomUpdates(ctx, index, made)
	if err != nil {
		t.Fatalf("store the rest of %s as editing-room updates: %v", document.RefKey, err)
	}
	if grown.Updates == 0 {
		t.Fatalf("%s stored no editing-room update of its paragraphs %d to %d", document.RefKey, made+1, blocks)
	}
	t.Logf("the fake holds %v armed before it moves past the settle delay, %s", settles.Armed(), docs.DefaultSettle)
	settles.Advance(docs.DefaultSettle + time.Nanosecond)
	if newest, _, owed := stored(t); newest != 1 || !owed {
		t.Fatalf("once the fake moved past the settle delay (%s), before the seed settled it, %s stands at version %d and owes a settlement: %v; want version 1, owing the settlement only the seed runs once every update is stored",
			docs.DefaultSettle, document.RefKey, newest, owed)
	}

	if err := f.run.settleShapeDocuments(ctx, settleBound(blocks), document.ID); err != nil {
		t.Fatalf("the seed's settlement of %s: %v", document.RefKey, err)
	}
	if newest, markdown, owed := stored(t); newest != 2 || markdown != document.LiveSpec.Markdown || owed {
		t.Errorf("the seed's settlement left %s at version %d holding %q, owing a settlement: %v; want version 2 holding its whole planned text %q, owing none",
			document.RefKey, newest, markdown, owed, document.LiveSpec.Markdown)
	}
}

// requireGrownDocumentCompacted holds database, once its compaction ran, to no row of
// doc_compaction_owed, and the grown document of attempt to one row of stored history, whose state
// reads back as the service decodes it (PgVersioned.LoadDocument) with the plan's blocks, each with
// an id, and the document's markdown as its rendering.
func requireGrownDocumentCompacted(t *testing.T, attempt int, database *store.Store, document documentPlan) {
	t.Helper()
	ctx := context.Background()
	var owed, rows int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from doc_compaction_owed), (select count(*) from doc_updates where artifact_id = $1::uuid)
	`, document.ID).Scan(&owed, &rows); err != nil {
		t.Fatalf("grow %d: count doc_compaction_owed and the stored history of %s: %v", attempt, document.RefKey, err)
	}
	if owed != 0 {
		t.Errorf("grow %d: doc_compaction_owed holds %d rows after the compaction, want 0", attempt, owed)
	}
	if rows != 1 {
		t.Errorf("grow %d: %s stores %d rows of history after the compaction, want 1", attempt, document.RefKey, rows)
	}
	loaded, err := docs.NewPgVersioned(database).LoadDocument(ctx, document.ID)
	if err != nil {
		t.Fatalf("grow %d: load %s after the compaction: %v", attempt, document.RefKey, err)
	}
	tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment(liveFragment))
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case len(tree.Children) != document.LiveSpec.Blocks:
		t.Errorf("grow %d: %s reads back %d blocks after the compaction, not the %d it wrote", attempt, document.RefKey, len(tree.Children), document.LiveSpec.Blocks)
	case rendering != document.LiveSpec.Markdown:
		t.Errorf("grow %d: %s's compacted state renders %d bytes, not its %d-byte markdown", attempt, document.RefKey, len(rendering), len(document.LiveSpec.Markdown))
	case pmdoc.BlockIDRepairCount(tree) != 0:
		t.Errorf("grow %d: %s's compacted state holds %d blocks with no id or a repeated one", attempt, document.RefKey, pmdoc.BlockIDRepairCount(tree))
	}
}

// nextCopyDocument plans one more document of the fixture's issue that writeLiveSpec writes: copy
// document number of blocks paragraphs, as a copy's documents are planned (newShapePlan). It
// answers the document's index in the plan.
func (f *seedLockFixture) nextCopyDocument(number, blocks int) int {
	f.batches++
	slug := fmt.Sprintf("seed-lock-copy-%d", f.batches)
	f.run.plan.documents = append(f.run.plan.documents, documentPlan{
		ID:   fmt.Sprintf("5eed0000-0000-4000-c000-%012d", f.batches),
		Slug: slug, RefKey: seedLockIssue + "/" + slug, Issue: 0, Project: 0, Versions: 1, Chain: -1,
		CreatedAt: f.run.plan.rowTime(len(f.run.plan.documents), len(f.run.plan.documents)+1),
		LiveSpec: &liveSpecPlan{
			Actor: seedAuthor, Markdown: copyDocumentMarkdown(number, blocks), Name: slug + ".md",
			Blocks: blocks, CopyNumber: number,
		},
	})
	return len(f.run.plan.documents) - 1
}

// countArtifact is how many artifacts rows hold id.
func countArtifact(t *testing.T, database *store.Store, id string) int {
	t.Helper()
	var artifacts int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where id = $1::uuid`, id).Scan(&artifacts); err != nil {
		t.Fatal(err)
	}
	return artifacts
}

// requireDocumentLine is the one shape-seed-document line of out, the output of grow attempt, which
// must name document, with each field of documentLine. It fails the test, naming the document, where out
// holds no such line, or another number of them.
func requireDocumentLine(t *testing.T, attempt int, out string, document documentPlan) documentLine {
	t.Helper()
	var lines []documentLine
	var printed string
	for text := range strings.Lines(out) {
		raw, ok := strings.CutPrefix(strings.TrimSuffix(text, "\n"), documentLinePrefix)
		if !ok {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		var line documentLine
		if err := decoder.Decode(&line); err != nil {
			t.Fatalf("grow %d of %s printed a shape-seed-document line that does not decode: %v: %s", attempt, document.RefKey, err, raw)
		}
		lines = append(lines, line)
		printed = raw
	}
	if len(lines) != 1 || lines[0].Document != document.RefKey {
		t.Fatalf("grow %d of %s printed %d shape-seed-document lines, want one naming %s; it printed:\n%s", attempt, document.RefKey, len(lines), document.RefKey, out)
	}
	line := lines[0]
	t.Logf("grow %d: %s%s", attempt, documentLinePrefix, printed)
	wrong := func(field string, found, want any) {
		t.Errorf("grow %d: the shape-seed-document line of %s holds %s %v, want %v", attempt, document.RefKey, field, found, want)
	}
	live := document.LiveSpec
	// The smallest copy document heavier than a new document may be is made new with one block
	// fewer, and its one block more goes in as editing-room updates of growBlocksPerUpdate each.
	made := live.Blocks - 1
	updates := (live.Blocks - made + growBlocksPerUpdate - 1) / growBlocksPerUpdate
	switch {
	case line.Shape != unnamedShape:
		wrong("shape", line.Shape, unnamedShape)
	case line.ArtifactID != document.ID:
		wrong("artifact_id", line.ArtifactID, document.ID)
	case line.Blocks != live.Blocks:
		wrong("blocks", line.Blocks, live.Blocks)
	case line.NewDocumentBlocks != made:
		wrong("new_document_blocks", line.NewDocumentBlocks, made)
	case line.EditingRoom.Updates != updates || line.EditingRoom.FirstVersion != 2 ||
		line.EditingRoom.LastVersion != line.EditingRoom.FirstVersion+int64(updates)-1 || line.EditingRoom.Client == 0:
		wrong("editing_room_updates", fmt.Sprintf("%+v", line.EditingRoom), fmt.Sprintf("%d updates from version 2, by a client of the seed's", updates))
	case !(line.Seconds > 0):
		wrong("seconds", line.Seconds, "more than 0")
	case line.PeakRSSBytes <= 0 || line.PeakRSSRead == "":
		wrong("peak_rss_bytes and peak_rss_read", fmt.Sprintf("%d (%q)", line.PeakRSSBytes, line.PeakRSSRead), "the resident bytes read in the step, and how")
	case line.StructCount <= 0:
		wrong("struct_count", line.StructCount, "more than 0")
	case line.RenderingBytes != len(live.Markdown):
		wrong("rendering_bytes", line.RenderingBytes, len(live.Markdown))
	case !heavierElements(line.RenderingElements):
		wrong("rendering_elements", line.RenderingElements, fmt.Sprintf("more than %d, counted or not", pmdoc.MaxDocumentElements))
	case line.ElementLimit != pmdoc.MaxDocumentElements || line.ByteLimit != pmdoc.MaxDocumentBytes:
		wrong("element_limit and byte_limit", fmt.Sprintf("%d, %d", line.ElementLimit, line.ByteLimit), fmt.Sprintf("%d, %d", pmdoc.MaxDocumentElements, pmdoc.MaxDocumentBytes))
	}
	return line
}

// heavierElements is whether a shape-seed-document line's rendering_elements, as JSON decodes it,
// weighs more than a new document may: a count past pmdoc.MaxDocumentElements, or the line's words
// for a weight the upload's parse stopped counting past it.
func heavierElements(elements any) bool {
	switch elements := elements.(type) {
	case float64:
		return elements > pmdoc.MaxDocumentElements
	case string:
		return elements == fmt.Sprintf("more than %d", pmdoc.MaxDocumentElements)
	}
	return false
}

// requireGrownDocumentStored reads back from database what grow attempt stored of document, apart
// from the seed's own read: its stored history's rows, the first the creation's and those of the
// line's editing-room updates next, each written by the line's client alone; the stored state as
// the service decodes it (PgVersioned.LoadDocument), its blocks the plan's, its rendering the
// document's markdown and heavier than a new document may be, each block with an id; and the
// structs of that state, which the line's struct_count must be, both as the decoded document counts
// them and as the stored state's update declares them (updateStructs).
func requireGrownDocumentStored(t *testing.T, attempt int, database *store.Store, document documentPlan, line documentLine) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `select version, update from doc_updates where artifact_id = $1::uuid order by version`, document.ID)
	if err != nil {
		t.Fatal(err)
	}
	type stored struct {
		version int64
		update  []byte
	}
	var history []stored
	var version int64
	var update []byte
	if _, err := pgx.ForEachRow(rows, []any{&version, &update}, func() error {
		history = append(history, stored{version, slices.Clone(update)})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	span := editingRoomSpan{line.EditingRoom.FirstVersion, line.EditingRoom.LastVersion}
	if len(history) < 3 || history[0].version != 1 || history[len(history)-1].version <= span.last {
		t.Fatalf("grow %d stored %d rows of %s, want its creation at version 1, its editing-room updates at %d to %d, and its settlement's after them", attempt, len(history), document.RefKey, span.first, span.last)
	}
	creation := updateClients(t, history[0].update)
	for _, row := range history {
		if row.version < span.first || row.version > span.last {
			continue
		}
		clients := updateClients(t, row.update)
		if len(clients) != 1 || !clients[line.EditingRoom.Client] || creation[line.EditingRoom.Client] {
			t.Errorf("grow %d: the editing-room update of %s at version %d is written by the clients %v, want the line's client %d alone, which is not the creation's %v",
				attempt, document.RefKey, row.version, slices.Sorted(maps.Keys(clients)), line.EditingRoom.Client, slices.Sorted(maps.Keys(creation)))
		}
	}

	persist := docs.NewPgVersioned(database)
	loaded, err := persist.LoadDocument(ctx, document.ID)
	if err != nil {
		t.Fatalf("grow %d: load %s as the service decodes it: %v", attempt, document.RefKey, err)
	}
	tree, err := pmdoc.Read(loaded.Doc.GetXmlFragment(liveFragment))
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	state, err := persist.Load(ctx, document.ID)
	if err != nil {
		t.Fatal(err)
	}
	declared := len(updateStructs(t, state.Update))
	size := pmdoc.MeasureDocument(rendering)
	t.Logf("grow %d: %s stores %d rows; read back %d blocks, %d bytes of rendering (too heavy for a new document: %v), %d structs decoded and %d declared by its stored state's update of %d bytes",
		attempt, document.RefKey, len(history), len(tree.Children), len(rendering), size.TooHeavy(), loaded.Doc.StructCount(), declared, len(state.Update))
	switch {
	case len(tree.Children) != document.LiveSpec.Blocks:
		t.Errorf("grow %d: %s reads back %d blocks from the database, not the %d it wrote", attempt, document.RefKey, len(tree.Children), document.LiveSpec.Blocks)
	case rendering != document.LiveSpec.Markdown:
		t.Errorf("grow %d: %s's stored state renders %d bytes, not its %d-byte markdown", attempt, document.RefKey, len(rendering), len(document.LiveSpec.Markdown))
	case !size.TooHeavy():
		t.Errorf("grow %d: %s's rendering weighs %d elements, which a new document may hold", attempt, document.RefKey, size.Elements)
	case pmdoc.BlockIDRepairCount(tree) != 0:
		t.Errorf("grow %d: %s's settlement left %d blocks with no id or a repeated one", attempt, document.RefKey, pmdoc.BlockIDRepairCount(tree))
	case loaded.Doc.StructCount() != line.StructCount || declared != line.StructCount:
		t.Errorf("grow %d: %s's stored state decodes into %d structs and declares %d, and its line says %d", attempt, document.RefKey, loaded.Doc.StructCount(), declared, line.StructCount)
	case size.Counted && line.RenderingElements != float64(size.Elements):
		t.Errorf("grow %d: %s's rendering weighs %d elements, and its line says %v", attempt, document.RefKey, size.Elements, line.RenderingElements)
	}
}

// storedEditingRoomUpdates is each editing-room update of document artifactID in database, the rows
// of doc_updates at span's versions, as editingRoomUpdate writes it, the client of the document's
// creation (its first row) named as such.
func storedEditingRoomUpdates(t *testing.T, database *store.Store, artifactID string, span editingRoomSpan) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select version, update from doc_updates where artifact_id = $1::uuid and (version = 1 or version between $2 and $3) order by version
	`, artifactID, span.first, span.last)
	if err != nil {
		t.Fatal(err)
	}
	var version int64
	var update []byte
	var creation map[uint64]bool
	var updates []string
	if _, err := pgx.ForEachRow(rows, []any{&version, &update}, func() error {
		if version == 1 {
			creation = updateClients(t, update)
			return nil
		}
		updates = append(updates, fmt.Sprintf("version %d:\n%s", version, editingRoomUpdate(t, update, creation)))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := int(span.last - span.first + 1); len(updates) != want {
		t.Fatalf("read %d editing-room updates of %s at versions %d to %d, want %d", len(updates), artifactID, span.first, span.last, want)
	}
	return updates
}

// updateStruct is one struct of a V1 update as its bytes write it: the client and clock it is at,
// the clocks it spans, what it holds (its kind and content), and where it goes: the struct it
// follows (origin) and precedes (right), or, where it names neither, its parent, a root type by
// name or a nested one by the struct holding it, and its key in a map type.
type updateStruct struct {
	client, clock, length uint64
	kind, content         string
	origin, right         *[2]uint64
	root, key             string
	parent                *[2]uint64
}

// updateStructs reads every struct of a V1 update, in the layout ygo writes (crdt/update.go's
// encodeItem and decodeContent, at the pinned v1.55.1-legion.7): the client count; for each client
// its struct count, client and first clock, then each struct; then the delete set. It fails the
// test where the update holds a byte past its delete set, so a walk that misread a struct cannot
// pass for a count.
func updateStructs(t *testing.T, update []byte) []updateStruct {
	t.Helper()
	dec := encoding.NewDecoder(update)
	read := func() uint64 {
		value, err := dec.ReadVarUint()
		if err != nil {
			t.Fatalf("read a V1 update: %v", err)
		}
		return value
	}
	readString := func() string {
		value, err := dec.ReadVarString()
		if err != nil {
			t.Fatalf("read a V1 update: %v", err)
		}
		return value
	}
	readByte := func() byte {
		value, err := dec.ReadUint8()
		if err != nil {
			t.Fatalf("read a V1 update: %v", err)
		}
		return value
	}
	readID := func() *[2]uint64 { return &[2]uint64{read(), read()} }
	var structs []updateStruct
	clients := read()
	for range clients {
		count, client, clock := read(), read(), read()
		for range count {
			info := readByte()
			each := updateStruct{client: client, clock: clock, length: 1}
			switch tag := info & 0x1f; tag {
			case 0, 10:
				each.kind, each.length = map[byte]string{0: "gc", 10: "skip"}[tag], read()
			default:
				if info&0x80 != 0 {
					each.origin = readID()
				}
				if info&0x40 != 0 {
					each.right = readID()
				}
				if each.origin == nil && each.right == nil {
					if readByte() == 1 {
						each.root = readString()
					} else {
						each.parent = readID()
					}
					if info&0x20 != 0 {
						each.key = readString()
					}
				}
				each.kind, each.content, each.length = readContent(t, dec, tag)
			}
			structs = append(structs, each)
			clock += each.length
		}
	}
	for range read() {
		read()
		for range 2 * read() {
			read()
		}
	}
	if dec.Remaining() != 0 {
		t.Fatalf("a V1 update holds %d bytes past its delete set", dec.Remaining())
	}
	return structs
}

// readContent reads the content of a struct of the V1 kind tag, and answers its kind, its content
// as text and the clocks it spans.
func readContent(t *testing.T, dec *encoding.Decoder, tag byte) (string, string, uint64) {
	t.Helper()
	fail := func(err error) {
		if err != nil {
			t.Fatalf("read a V1 struct of kind %d: %v", tag, err)
		}
	}
	readStrings := func(count uint64) string {
		texts := make([]string, count)
		for index := range texts {
			var err error
			texts[index], err = dec.ReadVarString()
			fail(err)
		}
		return strings.Join(texts, " ")
	}
	switch tag {
	case 1:
		length, err := dec.ReadVarUint()
		fail(err)
		return "deleted", "", length
	case 2:
		count, err := dec.ReadVarUint()
		fail(err)
		return "json", readStrings(count), count
	case 3:
		data, err := dec.ReadVarBytes()
		fail(err)
		return "binary", fmt.Sprintf("%x", data), 1
	case 4:
		text, err := dec.ReadVarString()
		fail(err)
		return "string", strconv.Quote(text), uint64(len(utf16.Encode([]rune(text))))
	case 5:
		return "embed", readStrings(1), 1
	case 6:
		return "format", readStrings(2), 1
	case 7:
		ref, err := dec.ReadUint8()
		fail(err)
		name := ""
		if ref == 3 || ref == 5 {
			name, err = dec.ReadVarString()
			fail(err)
		}
		return fmt.Sprintf("type %d", ref), name, 1
	case 8:
		count, err := dec.ReadVarUint()
		fail(err)
		values := make([]any, count)
		for index := range values {
			values[index], err = dec.ReadAny()
			fail(err)
		}
		encoded, err := json.Marshal(values)
		fail(err)
		return "any", string(encoded), count
	case 9:
		guid := readStrings(1)
		options, err := dec.ReadAny()
		fail(err)
		return "doc", fmt.Sprintf("%s %v", guid, options), 1
	case 11:
		target := make([]string, 3)
		for index := range target {
			value, err := dec.ReadVarUint()
			fail(err)
			target[index] = strconv.FormatUint(value, 10)
		}
		return "move", strings.Join(target, ":"), 1
	}
	t.Fatalf("a V1 struct of kind %d, which ygo does not write", tag)
	return "", "", 0
}

// updateClients is the clients whose structs a V1 update holds.
func updateClients(t *testing.T, update []byte) map[uint64]bool {
	t.Helper()
	clients := map[uint64]bool{}
	for _, each := range updateStructs(t, update) {
		clients[each.client] = true
	}
	return clients
}

// editingRoomUpdate is a V1 update as the grow row compares it: one line for each of its structs,
// with its client and clock, its span, its kind and content, its origins or its parent and key, and
// each client of creation named as the document's creation, whose id the service drew.
func editingRoomUpdate(t *testing.T, update []byte, creation map[uint64]bool) string {
	t.Helper()
	name := func(client uint64) string {
		if creation[client] {
			return "<creation client>"
		}
		return strconv.FormatUint(client, 10)
	}
	id := func(at *[2]uint64) string {
		if at == nil {
			return "-"
		}
		return name(at[0]) + ":" + strconv.FormatUint(at[1], 10)
	}
	var lines []string
	for _, each := range updateStructs(t, update) {
		lines = append(lines, fmt.Sprintf("%s:%d+%d %s %s origin=%s right=%s root=%q parent=%s key=%q",
			name(each.client), each.clock, each.length, each.kind, each.content, id(each.origin), id(each.right), each.root, id(each.parent), each.key))
	}
	return strings.Join(lines, "\n")
}
