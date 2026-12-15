//go:build twobuild

// The item block half of the two-build suite: the rows each build writes for a comment's or a
// message's body that starts with U+FEFF (comment_blocks, message_blocks), what each build answers
// for the items the other wrote, and what each answers a reply that quotes a part of an ask whose
// text starts with the mark, on the database both share (twobuild_harness_test.go holds the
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
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var blockItemKinds = []blockItemKind{
	{name: "comment", route: "comments", items: "comments", state: "comment_block_state", blocks: "comment_blocks", column: "comment_id"},
	{name: "message", route: "messages", items: "messages", state: "message_block_state", blocks: "message_blocks", column: "message_id"},
}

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

// markItem is one item the row wrote: its kind, the index in markBodies of the body it holds, the
// process of the build that wrote it, and its id.
type markItem struct {
	kind   blockItemKind
	body   int
	writer *dispatchProcess
	id     string
}

func (item markItem) label(builds *twoBuilds) string {
	return fmt.Sprintf("the %s %s holding %s, written through the %s",
		item.kind.name, item.id, markBodies[item.body].name, builds.buildName(item.writer))
}

// waitForItemIndexed waits until the block index of the item id of kind, which failures call
// label, has settled at the body the item stores: its state row is owed nothing and holds that
// body's hash (itemblocks.BodySHA256), which is what a blocks read takes for an indexed item (api's
// indexedBlocks). Each build indexes a comment or a message in the transaction that writes it, and
// the block-index reconciliation indexes one a build left owed, so the wait reads the state row
// both builds share rather than sleeping.
func waitForItemIndexed(t *testing.T, builds *twoBuilds, kind blockItemKind, id, label string) {
	t.Helper()
	query := `select i.body, st.owed_at is not null, st.body_sha256
		from ` + kind.items + ` i
		left join ` + kind.state + ` st on st.` + kind.column + ` = i.id
		where i.id = $1`
	testwait.Until(t, label+": its block index to settle at its stored body", func() (withOutput[string], bool) {
		var body string
		var owed bool
		var sum *string
		if err := builds.database.Pool.QueryRow(context.Background(), query, id).Scan(&body, &owed, &sum); err != nil {
			t.Fatalf("%s: read its block state: %v", label, err)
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

// storedBlockRow is one current row of an item's block index, as the database both builds write
// holds it.
type storedBlockRow struct {
	Position   int
	BlockID    string
	Type       string
	TextSHA256 string
	Excerpt    string
}

// readStoredBlockRows reads the current block rows of the item id of kind from database, in body
// order.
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

func servedBlocks(answer model.ItemBlocks) []servedBlock {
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
	path := "/api/v1/" + item.kind.route + "/" + item.id + "/blocks"
	readers := []*dispatchProcess{builds.previous(), builds.current()}
	answers := make([]model.ItemBlocks, len(readers))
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
// /api/v1/issues/{key}/comments) and as an issue message (POST /api/v1/issues/{key}/messages),
// and waits until the block index of each item has settled at the body it stores
// (waitForItemIndexed). Then:
//   - the rows the two builds wrote for one body, read once from the database both write
//     (comment_blocks, message_blocks: position, block id, type, text hash and excerpt), are equal;
//   - each build answers GET /api/v1/comments/{id}/blocks or GET /api/v1/messages/{id}/blocks
//     for every item, whichever build wrote it, with indexed true and the same blocks, each with
//     its id, position, type, text, from and to: the stored rows' ids, positions and types, the
//     first block's text starting with the mark at offset 0;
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
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	// One origin for both builds, so a reference each reads in a body and the excerpt each cuts
	// around it are read against the same server.
	previous := builds.startPrevious(t, referenceEnv())
	current := builds.startCurrent(t, referenceEnv())
	project := uniqueProjectKey(t, "MARK")
	current.createProject(t, project, "Byte order marks")
	issue, _ := current.createIssueIn(t, project, "Comments and messages that start with a byte order mark", "A spec.")

	writers := []*dispatchProcess{previous, current}
	written := make([][]markItem, len(writers))
	for w, writer := range writers {
		for _, kind := range blockItemKinds {
			for index, body := range markBodies {
				written[w] = append(written[w], markItem{kind: kind, body: index, writer: writer, id: kind.write(t, writer, issue, body.body)})
			}
		}
	}
	for _, items := range written {
		for _, item := range items {
			waitForItemIndexed(t, builds, item.kind, item.id, item.label(builds))
		}
	}

	// written[0] and written[1] hold the same kinds and bodies in the same order, one through each
	// build.
	for index, ofPrevious := range written[0] {
		ofCurrent := written[1][index]
		previousRows := readStoredBlockRows(t, builds.database, ofPrevious.kind, ofPrevious.id)
		currentRows := readStoredBlockRows(t, builds.database, ofCurrent.kind, ofCurrent.id)
		if !slices.Equal(previousRows, currentRows) {
			t.Errorf("the %s holding %s: the %s wrote the block rows\n%+v\nfor %s %s, and the %s wrote\n%+v\nfor %s %s: want the same rows for one body, each with its position, block id, type, text hash and excerpt",
				ofPrevious.kind.name, markBodies[ofPrevious.body].name,
				builds.previousName(), previousRows, ofPrevious.kind.name, ofPrevious.id,
				builds.currentName(), currentRows, ofCurrent.kind.name, ofCurrent.id)
		}
		requireBothBuildsReadTheBlocks(t, builds, ofPrevious, previousRows)
		requireBothBuildsReadTheBlocks(t, builds, ofCurrent, currentRows)
	}
}

// markedAskQuestion and markedAskOption are the question and the first option of the ask the quote
// row writes through each build. Each starts with U+FEFF, so the ask's question part, b1, and its
// first option's part, b2, are texts that start with the mark (refs.AskParts), and an agent that
// copies either from the ask's read copies the mark with it. Its second option, plainAskOption,
// part b3, starts with no mark.
const (
	markedAskQuestion = "\ufeffWhich one ships?"
	markedAskOption   = "\ufeffShip it"
	plainAskOption    = "Hold it"
)

// askPartQuote is one reply the quote row sends through each build to a part of the marked ask:
// the part it names (reply_to_block), the words it quotes, the status both builds answer it with,
// and, for a reply they take, unmarked, the words without the one mark the quote may start with,
// which this tree matches and stores (namedBlock.setQuote).
type askPartQuote struct {
	name, block, quote string
	status             int
	code               string
	unmarked           string
}

var askPartQuotes = []askPartQuote{
	{name: "the question's words from the mark it starts with", block: "b1", quote: "\ufeffWhich one",
		status: http.StatusCreated, unmarked: "Which one"},
	{name: "the first option's whole text, the mark first", block: "b2", quote: markedAskOption,
		status: http.StatusCreated, unmarked: "Ship it"},
	{name: "the question's words without the mark", block: "b1", quote: "Which one",
		status: http.StatusCreated, unmarked: "Which one"},
	{name: "words the question does not hold, behind the mark", block: "b1", quote: "\ufeffWhich two",
		status: http.StatusNotFound, code: "TARGET_NOT_FOUND"},
	{name: "the question's words behind two marks", block: "b1", quote: "\ufeff\ufeffWhich one",
		status: http.StatusNotFound, code: "TARGET_NOT_FOUND"},
	{name: "the unmarked option's words behind the mark", block: "b3", quote: "\ufeffHold it",
		status: http.StatusNotFound, code: "TARGET_NOT_FOUND"},
}

// markedQuoteSpelling is how a build stores a quote it took that starts with the mark its part
// starts with: as sent, the mark first, by a build that reads the part with the mark as its first
// character, or unmarked, by a build that reads the part without it and matches the words after it.
type markedQuoteSpelling string

const (
	storedAsSent     markedQuoteSpelling = "as sent, the mark first"
	storedUnmarked   markedQuoteSpelling = "without the mark"
	spellingUnstated markedQuoteSpelling = ""
)

// spellingOf is which spelling stored is of reply's quote, or spellingUnstated where it is neither.
func (reply askPartQuote) spellingOf(stored string) markedQuoteSpelling {
	switch stored {
	case reply.quote:
		return storedAsSent
	case reply.unmarked:
		return storedUnmarked
	}
	return spellingUnstated
}

// TestTwoBuildsTakeAReplyQuoteThatCopiesTheMarkAnAskPartStartsWith proves that a reply quoting a
// part of an ask from the U+FEFF the part's text starts with is taken by both builds while a
// release rolls and after a rollback. Both builds store an ask's question and options as written,
// mark and all, and both serve them so (GET /api/v1/asks/{id}), so an agent that copies a part's
// words from that read copies the mark, and sends the same reply to whichever build serves it.
// A build may read the part's text with the mark as its first character, so the quote matches as
// sent; this tree reads a part as the whole text it is and drops the mark as a byte order mark
// (pmdoc.Parse), so it tries such a quote again with that one mark dropped (namedBlock.setQuote)
// and stores the words it matched.
//
// Through each build the row writes an ask whose question and first option start with the mark,
// requires both builds to serve both texts with it, and then sends each reply of askPartQuotes to
// each build: both builds answer each with the same status, and a reply they take is stored at
// occurrence 0. This tree stores the words without the mark. The previous build's spelling is read
// from what it stores, not from its commit: its first reply that quotes from the mark states it,
// as sent or without the mark, and each later one must be stored the same way; any other spelling
// fails. A release that reads the mark as text stores the quote as sent; this tree paired with
// itself stores it without the mark.
//
// Controls, in the same run: a quote without the mark is taken by both builds and stored as sent;
// words the question does not hold, behind the mark, are refused 404 by both; a quote behind two
// marks is refused by both, since only the one mark the part starts with is dropped; and a quote
// behind the mark of an option that starts with none is refused by both, since that mark is no
// part of what the option holds for either build. Without the retry, this tree answers the first
// two rows 404 TARGET_NOT_FOUND, where a previous build that reads the mark as text answers 201.
//
// This tree's side runs beside every previous build: the asks it writes and serves, and the replies
// it takes to every ask, whichever build wrote it. The previous build writes an ask only where it
// takes reply quotes (namedBlock.setQuote in its binary), and serves and takes replies only where
// its binary says it takes such a quote: it reads an ask part's leading mark as text, holding no
// pmdoc.PieceMarkdown, which came with the release that drops that mark, or it holds this tree's
// retry (unmarkedPartQuote). A release that drops the mark without the retry answers such a quote
// 404, and beside it this tree's answers are judged alone.
func TestTwoBuildsTakeAReplyQuoteThatCopiesTheMarkAnAskPartStartsWith(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	project := uniqueProjectKey(t, "MQT")
	current.createProject(t, project, "Quotes of marked asks")
	issue, _ := current.createIssueIn(t, project, "Asks whose parts start with a byte order mark", "A spec.")
	writers := []*dispatchProcess{current}
	repliers := []*dispatchProcess{current}
	quotes := builds.judgesPrevious(t, builds.build.holds(t, "envoy-dispatch", "namedBlock).setQuote"),
		"reply quotes: its envoy-dispatch holds no namedBlock.setQuote")
	if quotes {
		writers = []*dispatchProcess{previous, current}
	}
	if quotes && builds.judgesPrevious(t, !builds.build.holds(t, "envoy-dispatch", "pmdoc.PieceMarkdown") ||
		builds.build.holds(t, "envoy-dispatch", "api.unmarkedPartQuote"),
		"a reading that takes a quote copying the mark an ask part starts with: its envoy-dispatch holds pmdoc.PieceMarkdown, which drops that mark, and no unmarkedPartQuote") {
		repliers = []*dispatchProcess{previous, current}
	}
	// previousSpelling is how the previous build stores a quote from the mark, stated by the first
	// such reply it takes.
	previousSpelling := spellingUnstated

	for _, writer := range writers {
		created := writer.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", jsonBody(t, map[string]any{
			"question": markedAskQuestion,
			"options":  []map[string]string{{"label": markedAskOption}, {"label": plainAskOption}},
		}), http.StatusCreated)
		var ask struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(created, &ask); err != nil || ask.ID == "" {
			t.Fatalf("decode the ask the %s wrote: %v: %s", builds.buildName(writer), err, created)
		}
		written := fmt.Sprintf("the ask %s the %s wrote", ask.ID, builds.buildName(writer))
		for _, reader := range repliers {
			var read struct {
				Ask struct {
					Question string `json:"question"`
					Options  []struct {
						Label string `json:"label"`
					} `json:"options"`
				} `json:"ask"`
			}
			getJSON(t, reader, "/api/v1/asks/"+ask.ID, &read)
			if read.Ask.Question != markedAskQuestion || len(read.Ask.Options) != 2 || read.Ask.Options[0].Label != markedAskOption {
				t.Fatalf("the %s serves %s as %+v, want the question %q and the first option %q, each with its mark",
					builds.buildName(reader), written, read.Ask, markedAskQuestion, markedAskOption)
			}
		}
		for index, reply := range askPartQuotes {
			for _, replier := range repliers {
				body := fmt.Sprintf("Reply %d of the %s on %s.", index, builds.buildName(replier), written)
				answer := replier.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", jsonBody(t, map[string]any{
					"body": body, "ask_id": ask.ID, "reply_to_block": reply.block, "quote": reply.quote,
				}), asUser(dispatchTestLogin))
				label := fmt.Sprintf("%s: the %s's answer to a reply on part %s quoting %s (%q)",
					written, builds.buildName(replier), reply.block, reply.name, reply.quote)
				if answer.status != reply.status {
					t.Errorf("%s is %s, want %d", label, answer, reply.status)
					continue
				}
				if reply.status != http.StatusCreated {
					var refused struct {
						Code string `json:"code"`
					}
					if err := json.Unmarshal(answer.body, &refused); err != nil || refused.Code != reply.code {
						t.Errorf("%s is %s, want the code %s", label, answer, reply.code)
					}
					continue
				}
				var taken struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(answer.body, &taken); err != nil || taken.ID == "" {
					t.Fatalf("%s: decode its reply: %v: %s", label, err, answer.body)
				}
				var quote *string
				var occurrence *int
				if err := builds.database.Pool.QueryRow(context.Background(),
					`select replies_to_quote, replies_to_occurrence from comments where id = $1`, taken.ID).Scan(&quote, &occurrence); err != nil {
					t.Fatalf("%s: read the stored reply %s: %v", label, taken.ID, err)
				}
				if occurrence == nil || *occurrence != 0 {
					t.Errorf("%s stored the quote %s at occurrence %s, want occurrence 0", label, describeStored(quote), describeStored(occurrence))
				}
				spelling := spellingUnstated
				if quote != nil {
					spelling = reply.spellingOf(*quote)
				}
				switch {
				case spelling == spellingUnstated:
					t.Errorf("%s stored the quote %s, want %q or %q", label, describeStored(quote), reply.quote, reply.unmarked)
				case reply.quote == reply.unmarked:
					// A quote without the mark has one spelling, which every build stores.
				case replier == current && spelling != storedUnmarked:
					t.Errorf("%s stored the quote %s, want %q, its words without the mark", label, describeStored(quote), reply.unmarked)
				case replier == previous && previousSpelling == spellingUnstated:
					previousSpelling = spelling
					t.Logf("the %s stores a quote from the mark a part starts with %s", builds.buildName(previous), spelling)
				case replier == previous && spelling != previousSpelling:
					t.Errorf("%s stored the quote %s %s, where it stored its first quote from the mark %s",
						label, describeStored(quote), spelling, previousSpelling)
				}
			}
		}
	}
}

// describeStored is a nullable stored column as a failure names it: its value quoted, or null.
func describeStored[T any](value *T) string {
	if value == nil {
		return "null"
	}
	return fmt.Sprintf("%q", fmt.Sprint(*value))
}
