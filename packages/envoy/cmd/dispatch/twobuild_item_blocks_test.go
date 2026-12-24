//go:build twobuild

// The comment and message block index half of the two-build suite: the rows each build writes for
// a body that starts with U+FEFF (comment_blocks, message_blocks), and what each build answers for
// the items the other wrote, on the database both share (twobuild_harness_test.go holds the
// harness both builds start with).

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// markBodies are the bodies the row writes as a comment and as a message through each build. Each
// starts with U+FEFF, which a reader of the whole body drops and which the block index keeps as
// the first character of the first block (itemblocks.Split). The first two have block syntax on
// their first line behind the mark, so a split that dropped the mark would read other blocks
// there; the third opens with a reference behind the mark, in a first block longer than a block's
// excerpt.
var markBodies = []struct {
	name string
	body string
	// cut says the first block runs past refs.BlockExcerptRunes, so its stored excerpt is a cut
	// of its text (refs.BlockExcerpt), counted from the mark.
	cut bool
}{
	{name: "a heading line behind the mark, then a line of text", body: "\ufeff# Heading\nA line of text under it."},
	{name: "a list item behind the mark, then another", body: "\ufeff- a\n- b"},
	{
		name: "a first block past the excerpt's bound that opens with a reference",
		body: "\ufeffdispatch://CORE-1/artifact/plan-md" + strings.Repeat(" The roll keeps one block index.", 19),
		cut:  true,
	},
}

// blockItemKind is a kind of item whose body the block index splits: the issue's collection a row
// writes one to and reads its blocks from, and the tables its body and its index are stored in,
// each keyed by column.
type blockItemKind struct {
	name   string
	route  string
	items  string
	state  string
	blocks string
	column string
}

var (
	commentItems = blockItemKind{name: "comment", route: "comments", items: "comments", state: "comment_block_state", blocks: "comment_blocks", column: "comment_id"}
	messageItems = blockItemKind{name: "message", route: "messages", items: "messages", state: "message_block_state", blocks: "message_blocks", column: "message_id"}
)

var blockItemKinds = []blockItemKind{commentItems, messageItems}

// write posts body as an item of kind k on issue through p, POST /api/v1/issues/{key}/comments or
// /messages, and returns the item's id.
func (k blockItemKind) write(t *testing.T, p *dispatchProcess, issue, body string) string {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/" + k.route
	answer := p.call(t, http.MethodPost, path, jsonBody(t, map[string]string{"body": body}), http.StatusCreated)
	var written struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &written); err != nil || written.ID == "" {
		t.Fatalf("decode POST %s: %v: %s", path, err, answer)
	}
	return written.ID
}

// markItem is one item the row wrote: the kind it was written as, the index in markBodies of the
// body it holds, the process of the build that wrote it, and its id. stored is the kind its writer
// stored it as, whose tables hold its index and whose route both builds read its blocks at: a build
// of release 1 stores a message as an issue comment with no message side, and a build before it
// stores a message, beside which the migration's mirror writes the comment of the same id (twin).
type markItem struct {
	kind   blockItemKind
	stored blockItemKind
	twin   bool
	body   int
	writer *dispatchProcess
	id     string
}

func (item markItem) label(builds *twoBuilds) string {
	return fmt.Sprintf("the %s %s holding %s, written through the %s",
		item.kind.name, item.id, markBodies[item.body].name, builds.buildName(item.writer))
}

// waitForItemIndexed waits until the block index of item has settled at the body the item stores:
// its state row is owed nothing and holds that body's hash (itemblocks.BodySHA256), which is what
// a blocks read takes for an indexed item (api's indexedBlocks). Each build indexes a comment or a
// message in the transaction that writes it, and the block-index reconciliation indexes one a
// build left owed, so the wait reads the state row both builds share rather than sleeping.
func waitForItemIndexed(t *testing.T, builds *twoBuilds, item markItem) {
	t.Helper()
	query := `select i.body, st.owed_at is not null, st.body_sha256
		from ` + item.stored.items + ` i
		left join ` + item.stored.state + ` st on st.` + item.stored.column + ` = i.id
		where i.id = $1`
	testwait.Until(t, item.label(builds)+": its block index to settle at its stored body", func() (withOutput[string], bool) {
		var body string
		var owed bool
		var sum *string
		if err := builds.database.Pool.QueryRow(context.Background(), query, item.id).Scan(&body, &owed, &sum); err != nil {
			t.Fatalf("%s: read its block state: %v", item.label(builds), err)
		}
		want := itemblocks.BodySHA256(body)
		if !owed && sum != nil && *sum == want {
			return withOutput[string]{}, true
		}
		indexedAt := "none"
		if sum != nil {
			indexedAt = *sum
		}
		return readWith(fmt.Sprintf("owed %t, indexed at body_sha256 %s, want the stored body's %s", owed, indexedAt, want),
			processOutputs{builds.previous(), builds.current()}), false
	})
}

// waitForTwinTextsRecorded waits until release 1's texts arm has recorded the block texts of the
// comment twin of item, a message a build before release 1 wrote: no comment_block_texts_owed row
// of the twin is left. The mirror only queues those texts, since SQL cannot split a body, and a
// build before release 1 reads a comment block's text from comment_block_texts alone, so its block
// card of the twin holds no text until the arm has run (docs' drainMovedBlockTexts).
func waitForTwinTextsRecorded(t *testing.T, builds *twoBuilds, item markItem) {
	t.Helper()
	testwait.Until(t, item.label(builds)+": release 1 to record its comment twin's block texts", func() (withOutput[string], bool) {
		var queued int
		if err := builds.database.Pool.QueryRow(context.Background(),
			`select count(*) from comment_block_texts_owed where comment_id = $1`, item.id).Scan(&queued); err != nil {
			t.Fatalf("%s: read its comment twin's queued block texts: %v", item.label(builds), err)
		}
		if queued == 0 {
			return withOutput[string]{}, true
		}
		return readWith(fmt.Sprintf("%d revisions of its comment twin's block texts still queued", queued),
			processOutputs{builds.previous(), builds.current()}), false
	})
}

// storedBlockRow is one current row of an item's block index, as the database both builds write
// holds it.
type storedBlockRow struct {
	Position   int
	BlockID    string
	Type       string
	TextSHA256 string
	Excerpt    string
}

// readStoredBlockRows reads the current block rows of the item id stored as kind from database, in
// body order.
func readStoredBlockRows(t *testing.T, database *store.Store, kind blockItemKind, id string) []storedBlockRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select position, block_id, type, text_sha256, excerpt from `+kind.blocks+`
		where `+kind.column+` = $1 and position is not null
		order by position`, id)
	if err != nil {
		t.Fatalf("read the block rows of %s %s: %v", kind.name, id, err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedBlockRow])
	if err != nil {
		t.Fatalf("read the block rows of %s %s: %v", kind.name, id, err)
	}
	return stored
}

// servedBlock is one block of a blocks route's answer, as the row compares it across builds: its
// position in the answer, its id, its type, its text and where it stands in the stored body.
type servedBlock struct {
	Position       int
	ID, Type, Text string
	From, To       int
}

func servedBlocks(answer displaymodel.ItemBlocks) []servedBlock {
	blocks := make([]servedBlock, len(answer.Blocks))
	for index, block := range answer.Blocks {
		blocks[index] = servedBlock{Position: index, ID: block.ID, Type: block.Type, Text: block.Text, From: block.From, To: block.To}
	}
	return blocks
}

// asTreeReader is login's header for a read as the dashboard sends every read: with
// `Dispatch-Trees: 1` (api's displayTreesHeader; packages/dispatch/web/src/api/client.ts sends it
// on each request), which is answered the display tree of each stored text beside it.
func asTreeReader(login string) http.Header {
	header := asUser(login)
	header.Set("Dispatch-Trees", "1")
	return header
}

// drawnCard is what the dashboard's block card draws for a block reference: the text of the node
// GET /api/v1/references?to= answers, and the tree of that text, written canonically
// (canonicalTree) so two builds' trees compare by what they hold.
type drawnCard struct {
	text, tree string
}

// readBlockCard reads, through p, the block card of the block ref names as the dashboard's
// RefPreview reads it (blockQuery in packages/dispatch/web/src/features/refs/reference-target.ts):
// GET /api/v1/references?to=<ref> with Dispatch-Trees: 1.
func readBlockCard(t *testing.T, p *dispatchProcess, ref string) drawnCard {
	t.Helper()
	path := "/api/v1/references?" + url.Values{"to": {ref}}.Encode()
	answer := p.send(t, http.MethodGet, path, "", asTreeReader(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: %s, want 200", path, answer)
	}
	var read struct {
		Node struct {
			Text     string          `json:"text"`
			TextTree json.RawMessage `json:"text_tree"`
		} `json:"node"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode GET %s: %v: %s", path, err, answer.body)
	}
	return drawnCard{text: read.Node.Text, tree: canonicalTree(t, read.Node.TextTree)}
}

// canonicalTree is tree decoded and encoded again, its objects' members in key order, so two
// trees compare equal where they hold the same nodes whatever order a build wrote the members in;
// "" for no tree.
func canonicalTree(t *testing.T, tree json.RawMessage) string {
	t.Helper()
	if len(tree) == 0 || string(tree) == "null" {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(tree))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("decode the display tree %s: %v", tree, err)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode the display tree %s: %v", tree, err)
	}
	return string(encoded)
}

// namedTarget is one member of GET /api/v1/reference-targets as the row reads it: the words a
// reader is shown for a block reference, which are the block's stored excerpt (refs.TargetNames).
type namedTarget struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Gone bool   `json:"gone"`
}

// readTargetNames reads, through p, what GET /api/v1/reference-targets names each of blockRefs,
// with Dispatch-Trees: 1 as the dashboard sends it, one member per reference in their order.
func readTargetNames(t *testing.T, p *dispatchProcess, blockRefs []string) []namedTarget {
	t.Helper()
	path := "/api/v1/reference-targets?" + url.Values{"ref": blockRefs}.Encode()
	answer := p.send(t, http.MethodGet, path, "", asTreeReader(dispatchTestLogin))
	if answer.status != http.StatusOK {
		t.Fatalf("GET %s: %s, want 200", path, answer)
	}
	var read struct {
		Targets []namedTarget `json:"targets"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || len(read.Targets) != len(blockRefs) {
		t.Fatalf("decode GET %s: %v, want %d members: %s", path, err, len(blockRefs), answer.body)
	}
	return read.Targets
}

// requireBothBuildsReadTheBlocks reads item's blocks through each build and requires both to
// answer them indexed, alike and as rows, the item's stored block rows, hold them, with the body's
// U+FEFF as the first character of the first block. Then, for each block, it requires both builds
// to draw its block card alike and to name its reference with its stored excerpt.
func requireBothBuildsReadTheBlocks(t *testing.T, builds *twoBuilds, item markItem, rows []storedBlockRow) {
	t.Helper()
	label := item.label(builds)
	path := "/api/v1/" + item.stored.route + "/" + item.id + "/blocks"
	readers := []*dispatchProcess{builds.previous(), builds.current()}
	answers := make([]displaymodel.ItemBlocks, len(readers))
	indexed := true
	for index, reader := range readers {
		getJSON(t, reader, path, &answers[index])
		if !answers[index].Indexed {
			t.Errorf("%s: the %s answers GET %s with indexed false, want true: a build reads an item as indexed only where its own split of the stored body holds the item's block rows by position and text hash",
				label, builds.buildName(reader), path)
			indexed = false
		}
	}
	if !indexed {
		return
	}
	previous, current := servedBlocks(answers[0]), servedBlocks(answers[1])
	if !slices.Equal(previous, current) {
		t.Errorf("%s: GET %s answers the blocks\n%+v\nthrough the %s, and\n%+v\nthrough the %s: want the same id, position, type, text, from and to for each block",
			label, path, previous, builds.previousName(), current, builds.currentName())
		return
	}
	if len(current) == 0 || len(current) != len(rows) {
		t.Errorf("%s: GET %s answers %d blocks, and its block index holds %d rows %+v: want the same blocks, at least one",
			label, path, len(current), len(rows), rows)
		return
	}
	for index, block := range current {
		if row := rows[index]; row.Position != block.Position || row.BlockID != block.ID || row.Type != block.Type {
			t.Errorf("%s: GET %s answers the block %+v where its block index holds the row %+v: want the row's position, id and type",
				label, path, block, row)
		}
	}
	first := current[0]
	if first.From != 0 || !strings.HasPrefix(first.Text, "\ufeff") {
		t.Errorf("%s: its first block %+v does not start with the body's U+FEFF at offset 0: the mark is the first character of the first block",
			label, first)
	}
	if markBodies[item.body].cut {
		if runes := utf8.RuneCountInString(first.Text); runes <= refs.BlockExcerptRunes || rows[0].Excerpt == first.Text {
			t.Errorf("%s: its first block holds %d runes and stores the excerpt %q: want a block past refs.BlockExcerptRunes (%d), whose stored excerpt is a cut of its text (refs.BlockExcerpt)",
				label, runes, rows[0].Excerpt, refs.BlockExcerptRunes)
		}
	}

	blockRefs := make([]string, len(answers[1].Blocks))
	for index, block := range answers[1].Blocks {
		if block.Ref == "" {
			t.Fatalf("%s: the %s answers its block %s with no ref: an issue's %s's block has an address", label, builds.currentName(), block.ID, item.kind.name)
		}
		blockRefs[index] = block.Ref
	}
	for _, reader := range readers {
		for index, target := range readTargetNames(t, reader, blockRefs) {
			if target.Gone || target.Name != rows[index].Excerpt {
				t.Errorf("%s: the %s names the reference %s %q (gone %t) in GET /api/v1/reference-targets, want its stored excerpt %q",
					label, builds.buildName(reader), blockRefs[index], target.Name, target.Gone, rows[index].Excerpt)
			}
		}
	}
	for index, ref := range blockRefs {
		drawn := make([]drawnCard, len(readers))
		for r, reader := range readers {
			drawn[r] = readBlockCard(t, reader, ref)
		}
		if drawn[1].tree == "" {
			t.Errorf("%s: the %s answers the block card of %s with no text_tree, though the read sent Dispatch-Trees: 1", label, builds.currentName(), ref)
		}
		if drawn[0] != drawn[1] {
			t.Errorf("%s: the block card of %s (GET /api/v1/references?to= with Dispatch-Trees: 1) holds the text %q and the tree\n%s\nthrough the %s, and the text %q and the tree\n%s\nthrough the %s: want the same text and tree",
				label, ref, drawn[0].text, drawn[0].tree, builds.previousName(), drawn[1].text, drawn[1].tree, builds.currentName())
		}
		if drawn[1].text != current[index].Text {
			t.Errorf("%s: the block card of %s holds the text %q, and GET %s answers the block's text %q: want the block's text",
				label, ref, drawn[1].text, path, current[index].Text)
		}
	}
}

// TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark proves that the previous
// build and this tree, serving one database, cut a comment's or a message's body that starts with
// U+FEFF into the same blocks, the mark the first character of the first block
// (itemblocks.Split), and so write the same rows of the block index for one body. The two builds
// share one block index while a release rolls and again after a rollback, and no stored field
// says which build's cut wrote a row: a build reads an item as indexed only where its own split of
// the stored body holds the item's rows by position and text hash (api's indexedBlocks). A build
// that cut such a body otherwise would read each such item the other build wrote as not indexed,
// answer none of its blocks, and leave the dashboard's editor to edit it without its block ids.
//
// Through each build's process the row writes each body of markBodies as a comment (POST
// /api/v1/issues/{key}/comments) and as an issue message (POST /api/v1/issues/{key}/messages). A
// build of release 1 stores the message as an issue comment with no message side; a build before
// it stores a message, and the migration's mirror writes the comment of the same id beside it in
// the same transaction. The row waits until the block index of each item has settled at the body
// it stores, where its writer stored it (waitForItemIndexed), and, for such a message, until
// release 1 has recorded its comment twin's block texts (waitForTwinTextsRecorded), from which a
// build before release 1 reads a comment block's text. Then:
//   - the rows the two builds wrote for one body, each read once from where its writer stored it
//     (comment_blocks, or message_blocks for a message of a build before release 1: position,
//     block id, type, text hash and excerpt), are equal, and the comment twin of such a message
//     holds the message's rows;
//   - each build answers GET /api/v1/comments/{id}/blocks for every item stored as a comment and
//     GET /api/v1/messages/{id}/blocks for every message, whichever build wrote it, with indexed
//     true and the same blocks, each with its id, position, type, text, from and to: the stored
//     rows' ids, positions and types, the first block's text starting with the mark at offset 0;
//   - for each block, both builds name its reference with its stored excerpt, the words GET
//     /api/v1/reference-targets answers for a block; the third body's first block runs past
//     refs.BlockExcerptRunes, so that excerpt is a cut (refs.BlockExcerpt) counted from the mark;
//   - for each block, both builds answer its block card alike. The dashboard's block card,
//     RefPreview's BlockPreview, reads a block reference through blockQuery
//     (packages/dispatch/web/src/features/refs/reference-target.ts): GET
//     /api/v1/references?to=<the block's reference>, with Dispatch-Trees: 1 as the page sends every
//     read, and draws the node's text_tree. The node's text is the block's text, and the tree of
//     it is the same from both builds.
//
// Negative control: were this tree's itemblocks.Split to give the mark to no block, its blocks of
// each body would differ from the previous build's in their text and hash, and for the heading
// body in their count too (a heading and a paragraph, where the previous build reads one paragraph
// that starts with the mark). The rows of the first body's comment, `\ufeff# Heading`, would
// differ first; and each build would answer GET /api/v1/{comments,messages}/{id}/blocks of every
// item the other build wrote with indexed false, the first such answer this tree's for the comment
// the previous build wrote of that body.
func TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark(t *testing.T) {
	t.Parallel()
	resumed := time.Now()
	builds := newTwoBuilds(t)
	previousWritesComments := builds.previousWritesComments(t)
	dispatchSlots.reserve(t, 2)
	t.Logf("phase=slots reserved elapsed=%s", time.Since(resumed))
	// One origin for both builds, so a reference each reads in a body and the excerpt each cuts
	// around it are read against the same server.
	previous := builds.startPrevious(t, referenceEnv())
	current := builds.startCurrent(t, referenceEnv())
	t.Logf("phase=both builds started elapsed=%s", time.Since(resumed))
	project := uniqueProjectKey(t, "MARK")
	current.createProject(t, project, "Byte order marks")
	issue, _ := current.createIssueIn(t, project, "Comments and messages that start with a byte order mark", "A spec.")

	writers := []*dispatchProcess{previous, current}
	writesComments := map[*dispatchProcess]bool{previous: previousWritesComments, current: true}
	written := make([][]markItem, len(writers))
	for w, writer := range writers {
		for _, kind := range blockItemKinds {
			for index, body := range markBodies {
				item := markItem{kind: kind, stored: kind, body: index, writer: writer, id: kind.write(t, writer, issue, body.body)}
				if kind == messageItems {
					if writesComments[writer] {
						item.stored = commentItems
					} else {
						item.twin = true
					}
				}
				written[w] = append(written[w], item)
			}
		}
	}
	t.Logf("phase=items written elapsed=%s", time.Since(resumed))
	// Release 1's moved posts' tick records a carried twin's block texts under a lease only release
	// 1 takes, so the twins written above drain within one of its intervals, whichever build's
	// block-index pass serves each period.
	writtenAt := time.Now()
	drainBound := docs.BlockIndexReconcileInterval + 15*time.Second
	for _, items := range written {
		for _, item := range items {
			waitForItemIndexed(t, builds, item)
			t.Logf("phase=indexed item=%s elapsed=%s", item.label(builds), time.Since(resumed))
			if item.twin {
				waitForTwinTextsRecorded(t, builds, item)
				drained := time.Since(writtenAt)
				t.Logf("phase=twin texts drained item=%s elapsed=%s", item.label(builds), time.Since(resumed))
				if drained > drainBound {
					t.Errorf("%s: release 1 recorded its comment twin's block texts %s after the writes, past one moved posts' tick interval (%s) and %s of slack",
						item.label(builds), drained, docs.BlockIndexReconcileInterval, drainBound-docs.BlockIndexReconcileInterval)
				}
			}
		}
	}
	for _, build := range []*dispatchProcess{previous, current} {
		t.Logf("diag %s lease lines:\n%s", builds.buildName(build), strings.Join(slices.Concat(
			build.logLines("lease=block-index"), build.logLines(`msg="dispatch: block index"`),
			build.logLines("lease=moved-posts"), build.logLines(`msg="dispatch: moved posts"`)), "\n"))
	}

	// written[0] and written[1] hold the same kinds and bodies in the same order, one through each
	// build.
	for index, ofPrevious := range written[0] {
		ofCurrent := written[1][index]
		previousRows := readStoredBlockRows(t, builds.database, ofPrevious.stored, ofPrevious.id)
		currentRows := readStoredBlockRows(t, builds.database, ofCurrent.stored, ofCurrent.id)
		if !slices.Equal(previousRows, currentRows) {
			t.Errorf("the %s holding %s: the %s wrote the block rows\n%+v\nfor %s %s, and the %s wrote\n%+v\nfor %s %s: want the same rows for one body, each with its position, block id, type, text hash and excerpt",
				ofPrevious.kind.name, markBodies[ofPrevious.body].name,
				builds.previousName(), previousRows, ofPrevious.stored.name, ofPrevious.id,
				builds.currentName(), currentRows, ofCurrent.stored.name, ofCurrent.id)
		}
		for _, of := range []struct {
			item markItem
			rows []storedBlockRow
		}{{ofPrevious, previousRows}, {ofCurrent, currentRows}} {
			if !of.item.twin {
				continue
			}
			if twin := readStoredBlockRows(t, builds.database, commentItems, of.item.id); !slices.Equal(twin, of.rows) {
				t.Errorf("%s: its comment twin holds the block rows\n%+v\nand the message the rows\n%+v: want the mirror to carry each row, with its position, block id, type, text hash and excerpt",
					of.item.label(builds), twin, of.rows)
			}
		}
		requireBothBuildsReadTheBlocks(t, builds, ofPrevious, previousRows)
		requireBothBuildsReadTheBlocks(t, builds, ofCurrent, currentRows)
	}
	t.Logf("phase=both builds' reads compared elapsed=%s", time.Since(resumed))
}
