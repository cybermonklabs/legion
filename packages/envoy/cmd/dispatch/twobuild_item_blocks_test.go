//go:build twobuild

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

var markBodies = []struct {
	name string
	body string
	cut  bool
}{
	{name: "a heading line behind the mark, then a line of text", body: "\ufeff# Heading\nA line of text under it."},
	{name: "a list item behind the mark, then another", body: "\ufeff- a\n- b"},
	{
		name: "a first block past the excerpt's bound that opens with a reference",
		body: "\ufeffdispatch://CORE-1/artifact/plan-md" + strings.Repeat(" The roll keeps one block index.", 19),
		cut:  true,
	},
}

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

type markItem struct {
	kind      blockItemKind
	stored    blockItemKind
	twin      bool
	body      int
	writer    *dispatchProcess
	id        string
	writtenAt time.Time
}

func (item markItem) label(builds *twoBuilds) string {
	return fmt.Sprintf("the %s %s holding %s, written through the %s",
		item.kind.name, item.id, markBodies[item.body].name, builds.buildName(item.writer))
}

// blockIndexServedSpan outlasts the row's case cap, so every block-index period the row lives
// through reads as served.
const blockIndexServedSpan = 5 * time.Minute

// serveBlockIndexPeriods records every block-index period until until as served, under both
// records a pass reads (the lease's own and its period's), as a process that came first in each
// period leaves them, so no process of either build runs a block-index pass before until.
func serveBlockIndexPeriods(t *testing.T, database *store.Store, until time.Time) {
	t.Helper()
	period := docs.BlockIndexReconcileInterval.Nanoseconds()
	leases := []string{docs.BlockIndexLease, fmt.Sprintf("%s/%d", docs.BlockIndexLease, period)}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into duty_passes (lease, boundary, period_ns)
		select lease, $2, $3 from unnest($1::text[]) as lease
		on conflict (lease) do update set boundary = excluded.boundary, period_ns = excluded.period_ns`,
		leases, until, period); err != nil {
		t.Fatalf("record every block-index period until %s as served: %v", until.Format(time.RFC3339), err)
	}
}

// requireIndexedByItsWrite fails t unless item's block state holds the index its write made: not
// owed, at its stored body's sum. No block-index pass runs in the row, so no later pass makes it.
func requireIndexedByItsWrite(t *testing.T, builds *twoBuilds, item markItem) {
	t.Helper()
	var body string
	var owed bool
	var sum *string
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select i.body, st.owed_at is not null, st.body_sha256
		from `+item.stored.items+` i
		left join `+item.stored.state+` st on st.`+item.stored.column+` = i.id
		where i.id = $1`, item.id).Scan(&body, &owed, &sum); err != nil {
		t.Fatalf("%s: read its block state: %v", item.label(builds), err)
	}
	if want := itemblocks.BodySHA256(body); owed || sum == nil || *sum != want {
		indexedAt := "none"
		if sum != nil {
			indexedAt = *sum
		}
		t.Fatalf("%s: right after its write its block state is owed %t, indexed at body_sha256 %s, want the index its write makes, at the stored body's %s",
			item.label(builds), owed, indexedAt, want)
	}
}

// twinTextsLeft counts the revisions of item's comment twin still queued for release 1's texts
// arm, and the twin's current blocks with no text recorded at the revision that last changed them:
// the carried index queues each revision, and only the arm records its texts.
func twinTextsLeft(t *testing.T, builds *twoBuilds, item markItem) (queued, unrecorded int) {
	t.Helper()
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comment_block_texts_owed where comment_id = $1),
		       (select count(*) from comment_blocks b
		        where b.comment_id = $1 and b.position is not null
		          and not exists (select 1 from comment_block_texts x
		                          where x.comment_id = b.comment_id and x.block_id = b.block_id
		                            and x.revision = b.changed_revision and x.text is not null))`,
		item.id).Scan(&queued, &unrecorded); err != nil {
		t.Fatalf("%s: read its comment twin's queued and recorded block texts: %v", item.label(builds), err)
	}
	return queued, unrecorded
}

// leaseLines are each build's lines of the block-index and moved-posts leases and of their ticks.
func leaseLines(builds *twoBuilds) string {
	var out strings.Builder
	for _, build := range []*dispatchProcess{builds.previous(), builds.current()} {
		fmt.Fprintf(&out, "the %s:\n%s\n", builds.buildName(build), strings.Join(slices.Concat(
			build.logLines("lease=block-index"), build.logLines(`msg="dispatch: block index"`),
			build.logLines("lease=moved-posts"), build.logLines(`msg="dispatch: moved posts"`)), "\n"))
	}
	return out.String()
}

// requireTwinTextsRecordedWithin waits for release 1 to record the block texts of item's comment
// twin (twinTextsLeft), and fails t, naming the drain and logging both builds' lease lines, once
// bound has passed since item's write with any of them left.
func requireTwinTextsRecordedWithin(t *testing.T, builds *twoBuilds, item markItem, bound time.Duration) {
	t.Helper()
	testwait.Until(t, item.label(builds)+": release 1 to record its comment twin's block texts", func() (string, bool) {
		queued, unrecorded := twinTextsLeft(t, builds, item)
		left := fmt.Sprintf("%d revisions queued, %d current blocks with no text recorded", queued, unrecorded)
		if since := time.Since(item.writtenAt); (queued > 0 || unrecorded > 0) && since > bound {
			t.Fatalf("%s: %s after its write its comment twin's block texts are not recorded (%s), with every block-index period served: release 1's moved posts' tick, under a lease only release 1 takes, records them within one interval (%s) and %s of slack\n%s",
				item.label(builds), since.Round(time.Millisecond), left, docs.BlockIndexReconcileInterval, bound-docs.BlockIndexReconcileInterval, leaseLines(builds))
		}
		return left, queued == 0 && unrecorded == 0
	})
}

func waitForTwinTextsRecorded(t *testing.T, builds *twoBuilds, item markItem) {
	t.Helper()
	testwait.Until(t, item.label(builds)+": release 1 to record its comment twin's block texts", func() (withOutput[string], bool) {
		queued, unrecorded := twinTextsLeft(t, builds, item)
		if queued == 0 && unrecorded == 0 {
			return withOutput[string]{}, true
		}
		return readWith(fmt.Sprintf("%d revisions queued, %d current blocks with no text recorded", queued, unrecorded),
			processOutputs{builds.previous(), builds.current()}), false
	})
}

type storedBlockRow struct {
	Position   int
	BlockID    string
	Type       string
	TextSHA256 string
	Excerpt    string
}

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

func asTreeReader(login string) http.Header {
	header := asUser(login)
	header.Set("Dispatch-Trees", "1")
	return header
}

type drawnCard struct {
	text, tree string
}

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

type namedTarget struct {
	Ref  string `json:"ref"`
	Name string `json:"name"`
	Gone bool   `json:"gone"`
}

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

func TestTwoBuildsWriteTheSameBlockRowsForABodyThatStartsWithAByteOrderMark(t *testing.T) {
	t.Parallel()
	resumed := time.Now()
	builds := newTwoBuilds(t)
	previousWritesComments := builds.previousWritesComments(t)
	dispatchSlots.reserve(t, 2)
	t.Logf("phase=slots reserved elapsed=%s", time.Since(resumed))
	// Served before either build starts, so no block-index pass is in flight at the writes: each
	// item's index is the one its write made, and only release 1's moved posts' tick, under a lease
	// only release 1 takes, can record a carried twin's block texts.
	serveBlockIndexPeriods(t, builds.database, time.Now().Add(blockIndexServedSpan))
	previous := builds.startPrevious(t, referenceEnv())
	current := builds.startCurrent(t, referenceEnv())
	t.Logf("phase=both builds started elapsed=%s", time.Since(resumed))
	project := uniqueProjectKey(t, "MARK")
	current.createProject(t, project, "Byte order marks")
	issue, _ := current.createIssueIn(t, project, "Comments and messages that start with a byte order mark", "A spec.")

	writers := []*dispatchProcess{previous, current}
	writesComments := map[*dispatchProcess]bool{previous: previousWritesComments, current: true}
	written := make([][]markItem, len(writers))
	var twins []markItem
	for w, writer := range writers {
		for _, kind := range blockItemKinds {
			for index, body := range markBodies {
				item := markItem{kind: kind, stored: kind, body: index, writer: writer, id: kind.write(t, writer, issue, body.body), writtenAt: time.Now()}
				if kind == messageItems {
					if writesComments[writer] {
						item.stored = commentItems
					} else {
						item.twin = true
						twins = append(twins, item)
					}
				}
				written[w] = append(written[w], item)
			}
		}
	}
	t.Logf("phase=items written elapsed=%s", time.Since(resumed))
	for _, items := range written {
		for _, item := range items {
			requireIndexedByItsWrite(t, builds, item)
		}
	}
	for index, twin := range twins {
		if index == 0 {
			requireTwinTextsRecordedWithin(t, builds, twin, docs.BlockIndexReconcileInterval+15*time.Second)
		} else {
			waitForTwinTextsRecorded(t, builds, twin)
		}
		t.Logf("phase=twin texts drained item=%s elapsed=%s", twin.label(builds), time.Since(resumed))
	}
	t.Logf("lease lines:\n%s", leaseLines(builds))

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
