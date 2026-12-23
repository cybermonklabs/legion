//go:build testhooks

package api

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The reference graph's read draws each graph excerpt's task-form comment as its cut or the proven
// text it was cut from decides, over a real database. A project document's blocks hold stored cuts
// the block-cut hook writes, each with the text it was cut from; two asks' questions are cut at the
// read, 240 runes into each, right after a comment, and two more start with a byte order mark. A
// comment cites every block and every ask, and a second comment cites the blocks decided on their
// cuts and the asks, and each is read from with the trees.
//
// Decided on their cuts, an unchecked task before a quote, a task before a heading over a table row
// wider than its header, and the same before a text the weighed element limit refuses are each
// drawn with the comment left out, the box, the checked state and the block kept. Taking the
// whole-text way, a cut of the task alone over a text that holds its heading, and over the
// weighed text, leaves the comment out, and over a text with words after the comment keeps it; a
// cut whose text is gone, a cut of two tasks that its block's text no longer holds as its prefix,
// and a cut over a text the element guard stops in keep their comments, as the cut alone draws
// them, and each logs one miss event of its cause, the two tasks' one event naming two comments.
// An ask's head is decided on the question the read holds: right after the comment, before the
// heading, it is left out, and before words it is kept. Every excerpt whose cut holds the comment
// logs one excerpt event in each read. The first read reads every block's text it needs in one
// statement, and the second, whose every excerpt is decided on its cut or is an ask's head, sends
// none.
//
// A byte order mark is dropped where the display read drops it. An ask's question is a whole text,
// so a task on its first line after the mark, and a later task after it, are left out; a document
// block's cut is a piece, whose leading U+FEFF is text, so a task on that line is a plain paragraph
// whose comment is kept, and a later task after it is left out.
func TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	sent := &jitStatements{}
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, tracer: sent, graphExcerptLogs: slog.New(records)})
	createReferenceAPIProject(t, handler, "CUTS")
	issue := createReferenceAPIIssue(t, handler, "CUTS")
	weighed := taskFormHead + strings.Repeat("# a\n", pmdoc.MaxDocumentElements/4+1)
	text := func(text string) *string { return &text }
	rows := []struct {
		name, excerpt string
		text          *string
		gone, onCut   bool
		hidden        []int
		blocks        int
		misses        map[string][]int64
	}{
		{name: "an unchecked task before a quote, on its cut", excerpt: "- [ ] <!-- -->\n  > KEEP\n", text: text("- [ ] <!-- -->\n  > KEEP\n"), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "a piece's byte order mark before the task, on its cut", excerpt: markedTask, text: text(markedTask), onCut: true},
		{name: "a later task after a piece's byte order mark, on its cut", excerpt: markedLater, text: text(markedLater), onCut: true, hidden: []int{len("\n\ufeffWords.\n\n- [x] ")}, blocks: 1},
		{name: "a table row wider than its header, on its cut", excerpt: taskFormTask, text: text(taskFormHead + "  | H |\n  | - |\n  | a | EXTRA |\n"), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "the weighed element limit, on its cut", excerpt: taskFormTask, text: text(weighed), onCut: true, hidden: []int{6}, blocks: 1},
		{name: "on its proven whole text", excerpt: "- [x] <!-- -->", text: text(taskFormTask), hidden: []int{6}},
		{name: "the weighed element limit, on its proven whole text", excerpt: "- [x] <!-- -->", text: text(weighed), hidden: []int{6}},
		{name: "words after the comment in its whole text", excerpt: "- [x] <!-- -->", text: text("- [x] <!-- --> words\n  # KEEP\n")},
		{name: "a gone source", excerpt: "- [x] <!-- -->", gone: true, misses: map[string][]int64{graphExcerptMissGone: {1}}},
		{name: "a text that no longer holds its two tasks", excerpt: "- [x] <!-- -->\n- [ ] <!-- -->", misses: map[string][]int64{graphExcerptMissNoProof: {2}}},
		{name: "a whole text the guard stopped", excerpt: "- [x] <!-- -->", text: text(taskFormHead + strings.Repeat("a\n", 70_000)), misses: map[string][]int64{graphExcerptMissGuard: {1}}},
	}
	var markdown strings.Builder
	for index := range rows {
		fmt.Fprintf(&markdown, "Row %d.\n\n", index+1)
	}
	document := createProjectDocument(t, handler, "CUTS", "Cuts", markdown.String())
	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
	if len(blocks) != len(rows) {
		t.Fatalf("the document's blocks are %+v, want one for each of the %d rows", blocks, len(rows))
	}
	var every, onCut []string
	for index, row := range rows {
		body := map[string]any{"block_id": blocks[index].ID, "excerpt": row.excerpt}
		if row.text != nil {
			body["text"] = *row.text
		}
		if row.gone {
			body["text_gone"] = true
		}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/block-cut", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the block cut of %s: status=%d body=%s", row.name, response.Code, response.Body.String())
		}
		cited := "dispatch://CUTS/artifact/" + document.Slug + "#b-" + blocks[index].ID
		every = append(every, cited)
		if row.onCut {
			onCut = append(onCut, cited)
		}
	}
	padding := strings.Repeat("a", 240-len("\n\n- [x] <!-- -->"))
	asks := []struct {
		name, excerpt string
		ask           model.Ask
		hidden        []int
		blocks        int
	}{
		{"an ask's head before a heading", padding + "\n\n- [x] <!-- -->", createReferenceAPIAsk(t, handler, issue.Key, padding+"\n\n"+taskFormTask), []int{len(padding + "\n\n- [x] ")}, 0},
		{"an ask's head before words", padding + "\n\n- [x] <!-- -->", createReferenceAPIAsk(t, handler, issue.Key, padding+"\n\n- [x] <!-- --> words\n"), nil, 0},
		{"an ask's byte order mark before the task", markedTask, createReferenceAPIAsk(t, handler, issue.Key, markedTask), []int{len("- [x] ")}, 1},
		{"a later task after an ask's byte order mark", markedLater, createReferenceAPIAsk(t, handler, issue.Key, markedLater), []int{len("Words.\n\n- [x] ")}, 1},
	}
	for _, ask := range asks {
		cited := "dispatch://" + issue.Key + "/ask/" + ask.ask.ID
		every, onCut = append(every, cited), append(onCut, cited)
	}

	// read reads the references from comment with the trees: each excerpt by the id of its node,
	// how many statements of whole texts the read sent, and what the read logged.
	read := func(t *testing.T, comment model.Comment) (map[string]graphExcerptRead, int, []slog.Record) {
		t.Helper()
		statements, logged := len(sent.all()), len(records.Records())
		target := "/api/v1/references?" + url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + comment.ID}}.Encode()
		var answer struct {
			Edges []struct {
				Node    model.GraphNode   `json:"node"`
				Excerpt *graphExcerptRead `json:"excerpt"`
			} `json:"edges"`
		}
		if err := json.Unmarshal(treesRequest(t, handler, target, true).Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode GET %s: %v", target, err)
		}
		excerpts := map[string]graphExcerptRead{}
		for _, edge := range answer.Edges {
			if edge.Excerpt != nil {
				excerpts[edge.Node.ID] = *edge.Excerpt
			}
		}
		texts := 0
		for _, statement := range sent.all()[statements:] {
			if strings.Contains(statement.sql, "document_block_texts") && strings.Contains(statement.sql, "held.text is not null") {
				texts++
			}
		}
		return excerpts, texts, records.Records()[logged:]
	}
	requireAsks := func(t *testing.T, excerpts map[string]graphExcerptRead, logged []slog.Record) {
		t.Helper()
		for _, ask := range asks {
			excerpt, found := excerpts[ask.ask.ID]
			if !found {
				t.Fatalf("%s: the read lists no excerpt of the ask: %+v", ask.name, excerpts)
			}
			requireExcerptDrawing(t, ask.name, excerpt, ask.excerpt, false, ask.hidden, ask.blocks)
			if events := excerptEventsOf(logged, ask.ask.ID); events.excerpts != 1 || len(events.misses) != 0 {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and no miss", ask.name, events)
			}
		}
	}

	t.Run("every excerpt", func(t *testing.T) {
		excerpts, texts, logged := read(t, createReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(every, " and ")))
		t.Logf("observed: the Referenced by read of %d excerpts sent %d statements of whole texts", len(excerpts), texts)
		if texts != 1 {
			t.Errorf("the read sent %d statements of whole texts, want one for every excerpt that needs a whole text", texts)
		}
		requireAsks(t, excerpts, logged)
		for index, row := range rows {
			node := document.RefKey + "#" + blocks[index].ID
			excerpt, found := excerpts[node]
			if !found {
				t.Fatalf("%s: the read lists no excerpt of %s: %+v", row.name, node, excerpts)
			}
			requireExcerptDrawing(t, row.name, excerpt, row.excerpt, true, row.hidden, row.blocks)
			events := excerptEventsOf(logged, node)
			t.Logf("observed: %s logged %d excerpt events and the misses %v", row.name, events.excerpts, events.misses)
			if events.excerpts != 1 || len(events.misses) != len(row.misses) {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and the misses %v", row.name, events, row.misses)
			}
			for cause, comments := range row.misses {
				if !slices.Equal(events.misses[cause], comments) {
					t.Fatalf("%s: the read logged the misses %v, want %v", row.name, events.misses, row.misses)
				}
			}
		}
	})
	t.Run("excerpts decided on their cuts and asks' heads", func(t *testing.T) {
		excerpts, texts, logged := read(t, createReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(onCut, " and ")))
		t.Logf("observed: the Referenced by read of %d excerpts sent %d statements of whole texts", len(excerpts), texts)
		if texts != 0 {
			t.Errorf("the read sent %d statements of whole texts, want none", texts)
		}
		requireAsks(t, excerpts, logged)
		for index, row := range rows {
			if !row.onCut {
				continue
			}
			node := document.RefKey + "#" + blocks[index].ID
			requireExcerptDrawing(t, row.name, excerpts[node], row.excerpt, true, row.hidden, row.blocks)
			if events := excerptEventsOf(logged, node); events.excerpts != 1 || len(events.misses) != 0 {
				t.Fatalf("%s: the read logged %+v, want one excerpt event and no miss", row.name, events)
			}
		}
	})
}
