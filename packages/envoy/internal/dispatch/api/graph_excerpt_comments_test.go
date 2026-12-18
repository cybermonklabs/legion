package api

import (
	"bytes"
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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/logtest"
)

// taskFormTask is a checked task in the written form whose first paragraph is the comment alone,
// before a heading, and taskFormHead that task and a blank line: the head of every longer fixture
// below. Its comment starts at byte 6.
const (
	taskFormTask = "- [x] <!-- -->\n  # KEEP\n"
	taskFormHead = taskFormTask + "\n"
)

// markedTask is taskFormTask behind a byte order mark, and markedLater a paragraph and then that
// task, both behind the mark: a whole text drops the mark and reads each task, a piece reads the
// mark as its first character.
const (
	markedTask  = "\ufeff" + taskFormTask
	markedLater = "\ufeffWords.\n\n" + taskFormTask
)

// taskFormFixture is a text the tests below cut: its name and its text.
type taskFormFixture struct{ name, text string }

// taskFormCutFixtures are the texts the every-offset test cuts: the form before each of the nine
// kinds of block a task's form holds, checked and unchecked, as the corpus writes them
// (pmdoc/testdata/corpus/task-form-*.md); a comment with words after it on its line and with words
// on the next line; a comment followed by a `***`, a `---` and a `___` line with words, which a cut
// right after the marks would read as a closing line were the line's own line feed not asked for;
// a link reference definition of `[x]` and of `[ ]` after the task; a table in the task whose row
// is wider than its header; and a text whose complete parse the weighed element limit refuses.
func taskFormCutFixtures() []taskFormFixture {
	blocks := []taskFormFixture{
		{"heading", "  # Heading CHARLIE\n"},
		{"quote", "  > quoted CHARLIE\n"},
		{"bullet list", "  - nested CHARLIE\n"},
		{"ordered list", "  1. nested CHARLIE\n"},
		{"code block", "  ```\n  code CHARLIE\n  ```\n"},
		{"callout", "  :::callout{#c1 kind=\"note\" title=\"T\"}\n  CHARLIE\n  :::\n"},
		{"footnote definition", "  [^1]: note CHARLIE\n"},
		{"rule", "  ***\n"},
		{"table", "  | a | b |\n  | --- | --- |\n  | CHARLIE | d |\n"},
	}
	var fixtures []taskFormFixture
	for _, box := range []string{"[x]", "[ ]"} {
		for _, block := range blocks {
			fixtures = append(fixtures, taskFormFixture{box + " before a " + block.name, "- " + box + " <!-- -->\n" + block.text})
		}
	}
	return append(fixtures,
		taskFormFixture{"words after the comment on its line", "- [x] <!-- --> words\n  # KEEP\n"},
		taskFormFixture{"words on the next line", "- [x] <!-- -->\nwords\n  # KEEP\n"},
		taskFormFixture{"a *** line with words", "- [x] <!-- -->\n*** words\n"},
		taskFormFixture{"a --- line with words", "- [x] <!-- -->\n--- words\n"},
		taskFormFixture{"a ___ line with words", "- [x] <!-- -->\n___ words\n"},
		taskFormFixture{"a definition of [x] after the task", taskFormHead + "[x]: /url\n"},
		taskFormFixture{"a definition of [ ] after the task", "- [ ] <!-- -->\n  # KEEP\n\n[ ]: /url\n"},
		taskFormFixture{"a table row wider than its header", taskFormHead + "  | H |\n  | - |\n  | a | EXTRA |\n"},
		taskFormFixture{"the weighed element limit", taskFormHead + strings.Repeat("# a\n", pmdoc.MaxDocumentElements/4+1)},
	)
}

// cutReach is how far into a fixture the every-offset test cuts it: past the longest cut the
// server stores of a block (refs.BlockExcerptRunes runes, of these one-byte runes), so the weighed
// fixture, tens of thousands of bytes long, is cut wherever a stored cut of it can end.
const cutReach = 2 * refs.BlockExcerptRunes

// Each cut of a fixture text, at every offset, leaves out of its tree only comments that the
// reading of the whole text holds as a task's empty paragraph, each decided on the cut where a
// whole line of the cut closes its paragraph and on the whole text otherwise, and the whole text,
// cut nowhere, leaves out every such comment it holds. The cuts right after a comment with words
// after it, and right after a `***`, `---` or `___` with words after them, keep the comment: a
// reading of the cut alone, or one that took a line with no line feed of its own as closing the
// paragraph, would leave it out, and this fails. Each fixture logs how many cuts were decided
// each way. No cut misses: its whole text is at hand.
func TestEachCutOfATaskFormLeavesOutOnlyWhatItsWholeTextLeavesOut(t *testing.T) {
	t.Parallel()
	for _, fixture := range taskFormCutFixtures() {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			grammar := pmdoc.DisplayGrammarNow()
			whole := grammar.ReadTaskFormComments(fixture.text)
			if whole.Stopped || whole.Unread {
				t.Fatalf("the whole text's reading is %+v, want that of a complete parse", whole)
			}
			form := map[int]bool{}
			var wanted []int
			for _, place := range whole.Comments {
				form[place.Start] = place.Form
				if place.Form {
					wanted = append(wanted, place.Start)
				}
			}
			decided := map[string]int{}
			for offset := 0; offset <= min(len(fixture.text), cutReach); offset++ {
				cut := fixture.text[:offset]
				drawing := drawExcerptComments(cut, false, grammar, excerptWhole{text: fixture.text})
				if len(drawing.misses) > 0 {
					t.Errorf("the cut at %d, %q, misses %v with its whole text at hand", offset, cut, drawing.misses)
				}
				closed := map[int]bool{}
				for _, place := range grammar.Cut().ReadTaskFormComments(cut).Comments {
					closed[place.Start] = place.Closed
				}
				for _, start := range drawing.hidden {
					if !form[start] {
						t.Errorf("the cut at %d, %q, leaves out the comment at %d, which its whole text holds as no task's empty paragraph", offset, cut, start)
					}
					if closed[start] {
						decided["the cut"]++
					} else {
						decided["the whole text"]++
					}
				}
			}
			if len(fixture.text) <= cutReach {
				if got := drawExcerptComments(fixture.text, false, grammar, excerptWhole{text: fixture.text}).hidden; !slices.Equal(got, wanted) {
					t.Errorf("the whole text, cut nowhere, leaves out the comments at %v, want %v", got, wanted)
				}
			}
			t.Logf("cuts that leave a comment out: %d decided on the cut, %d on the whole text", decided["the cut"], decided["the whole text"])
		})
	}
}

// A comment whose paragraph runs to the end of its cut is decided only on a whole text the cut is
// proven to be cut from, and keeps its node, with the miss's cause, where none is at hand: a head
// of an item and a block's text with its sum leave it out, a text with words after the comment
// keeps it with no miss, a block's text without its sum and a text that does not hold the cut as
// its prefix are no proven whole text, a source with no text is a gone source, and a whole text
// whose parse the element guard stopped part-way is read no further. The cut of that last text at
// the end of its task's heading line leaves the comment out, decided on the cut alone.
func TestACommentRunningToTheCutsEndIsDecidedOnlyOnAProvenWholeText(t *testing.T) {
	t.Parallel()
	const cut = "- [x] <!-- -->"
	words := "- [x] <!-- --> words\n  # KEEP\n"
	stopped := taskFormHead + strings.Repeat("a\n", 70_000)
	for _, row := range []struct {
		name   string
		whole  excerptWhole
		hidden []int
		cause  string
	}{
		{"an item's head", excerptWhole{text: taskFormTask}, []int{6}, ""},
		{"a block's text with its sum", excerptWhole{text: taskFormTask, sum: refs.BlockTextSum(taskFormTask)}, []int{6}, ""},
		{"a block's text with words after the comment", excerptWhole{text: words, sum: refs.BlockTextSum(words)}, nil, ""},
		{"a block's text without its sum", excerptWhole{text: taskFormTask, sum: refs.BlockTextSum(words)}, nil, graphExcerptMissNoProof},
		{"a text that does not hold the cut", excerptWhole{text: "Other words.\n"}, nil, graphExcerptMissNoProof},
		{"a cut that carries no proof", excerptWhole{cause: graphExcerptMissNoProof}, nil, graphExcerptMissNoProof},
		{"a source with no text", excerptWhole{cause: graphExcerptMissGone}, nil, graphExcerptMissGone},
		{"a whole text the guard stopped", excerptWhole{text: stopped}, nil, graphExcerptMissGuard},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			drawing := drawExcerptComments(cut, false, pmdoc.DisplayGrammarNow(), row.whole)
			if !slices.Equal(drawing.hidden, row.hidden) {
				t.Errorf("the cut leaves out the comments at %v, want %v", drawing.hidden, row.hidden)
			}
			want := map[string]int{}
			if row.cause != "" {
				want[row.cause] = 1
			}
			if len(drawing.misses) != len(want) || drawing.misses[row.cause] != want[row.cause] {
				t.Errorf("the cut misses %v, want %v", drawing.misses, want)
			}
		})
	}
	t.Run("the guard's text cut where its heading closes the task", func(t *testing.T) {
		t.Parallel()
		drawing := drawExcerptComments(taskFormTask, false, pmdoc.DisplayGrammarNow(), excerptWhole{text: stopped})
		if !slices.Equal(drawing.hidden, []int{6}) || len(drawing.misses) != 0 {
			t.Errorf("the cut leaves out %v and misses %v, want the comment at 6 left out on the cut", drawing.hidden, drawing.misses)
		}
	})
}

// An excerpt's comments are decided in the grammar its tree is drawn in, the grammar of the text it
// was cut from, and on a build that creates math as on one that does not, so each comment the
// decision leaves out is the one the drawing holds as a task's empty paragraph, and the drawing
// holds no comment it leaves out. A task whose first block is a display formula is left out where
// the formula is math, a math-stamped cut, and kept where it is text that continues the comment's
// paragraph, a base-stamped cut and a block ask's flat text, even on a creating build, whose own
// grammar reads the formula as math. A task after a display formula written with CR LF, decided on
// the whole text the cut ends in, is found at the bytes the math read keeps in the formula's body,
// and so is one after a formula its list item ends, whose CR LF the cut's reading writes as a line
// feed and the whole text's keeps: the two are matched by their bytes of the markdown. A comment
// whose paragraph runs to the cut's end before a formula its list item ends is the task form's,
// since the whole text, read whole as its document draws it, reads the formula as math, where a cut
// reading would leave it open and read its dollar line on into the comment's paragraph. A cut
// behind a byte order mark is a piece, decided and drawn on its spelled reading, which keeps the
// mark as text: that reading opens no formula in the quote before the task, reads a fence behind
// the mark as words a list interrupts, and reads a formula the task's list interrupts as words too,
// and in each the comment is the task form's; its whole text, proven by its sum over its bytes as
// stored, is spelled the same way where the comment's paragraph runs to the cut's end. A head that
// is a whole text, not a piece, drops its mark in the cut's reading and in its whole text's alike.
// A decision read in this build's grammar, with every CR LF written as a line feed, matched by its
// place in each reading, reading the whole text cut, reading a piece with its mark dropped,
// spelling a whole text that is no piece, or summing a piece's spelling, fails a row.
func TestAnExcerptDecidesItsCommentsInTheGrammarItsTreeIsDrawnIn(t *testing.T) {
	// Not parallel: rows call pmdoc.CreateStagedForTest, which changes the process-wide creation policy.
	const formula = "- [x] <!-- -->\n  $$\n  x^2\n  $$\n"
	const before = "$$\r\nx\r\n$$\r\n\r\n- [x] <!-- -->"
	const ended = "- $$\n  x\r\n- [x] <!-- -->"
	const quoted = "\ufeff> $$\r\n> x\r\n> $$\r\n\r\n- [x] <!-- -->\r\n  # K\r\n"
	const fenced = "\ufeff```\n- [x] <!-- -->\n  # K\n"
	const opened = "\ufeffW\n$$\n- [x] <!-- -->\n  # K\n"
	const marked = "\ufeffWords.\n\n- [x] <!-- -->"
	math := pmdoc.RenderingRead{Rendered: true, Math: true}
	for _, row := range []struct {
		name       string
		read       pmdoc.RenderingRead
		creating   bool
		cut, whole string
		left       bool
		piece      bool
	}{
		{"a math-stamped task before a formula", math, false, formula, formula, true, false},
		{"a math-stamped task before a formula, creating", math, true, formula, formula, true, false},
		{"a base-stamped task before a formula", pmdoc.RenderingRead{Rendered: true}, false, formula, formula, false, false},
		{"a base-stamped task before a formula, creating", pmdoc.RenderingRead{Rendered: true}, true, formula, formula, false, false},
		{"a block ask's flat task before a formula, creating", pmdoc.FlatTextRead(), true, formula, formula, false, false},
		{"a math-stamped task after a CR LF formula", math, false, before, before + "\r\n  # KEEP\r\n", true, false},
		{"a math-stamped task after a CR LF formula, creating", math, true, before, before + "\r\n  # KEEP\r\n", true, false},
		{"an input task after a CR LF formula its item ends, creating", pmdoc.RenderingRead{}, true, ended, ended + "\n  # KEEP\n", true, false},
		{"a math-stamped task before a formula its item ends", math, false, "- [x] <!-- -->", "- [x] <!-- -->\n  $$\n  x\n- next\n", true, false},
		{"a math-stamped task before a formula its item ends, creating", math, true, "- [x] <!-- -->", "- [x] <!-- -->\n  $$\n  x\n- next\n", true, false},
		{"a math-stamped piece behind a mark, after a CR LF formula in a quote", math, false, quoted, quoted, true, true},
		{"a base-stamped piece behind a mark that opens a fence when dropped", pmdoc.RenderingRead{Rendered: true}, false, fenced, fenced, true, true},
		{"a math-stamped piece behind a mark, after a formula the task's list interrupts", math, false, opened, opened, true, true},
		{"a math-stamped piece behind a mark whose whole text decides the task", math, false, marked, marked + "\n  # K\n", true, true},
		{"an input head behind a mark whose whole text decides the task", pmdoc.RenderingRead{}, false, marked, marked + "\n  # K\n", true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.creating {
				defer pmdoc.CreateStagedForTest()()
			}
			text := pmdoc.InputText(row.cut)
			if row.read.Rendered {
				text = pmdoc.RenderedText(row.cut, row.read.Math)
			}
			source := blockTreeSource{text: text, piece: row.piece}
			whole := excerptWhole{text: row.whole}
			if row.piece {
				// A piece is a document block's cut, whose whole text carries its sum as stored.
				whole.sum = refs.BlockTextSum(row.whole)
			}
			drawing := drawExcerptComments(row.cut, row.piece, source.text.Grammar(), whole)
			if len(drawing.misses) > 0 || (len(drawing.hidden) > 0) != row.left {
				t.Fatalf("the cut %q leaves out %v and misses %v, want a comment left out: %t", row.cut, drawing.hidden, drawing.misses, row.left)
			}
			tree := excerptTreeWithout(pmdoc.DisplayLatest, source, drawing.hidden)
			var drawn drawnNode
			if err := json.Unmarshal(tree, &drawn); err != nil {
				t.Fatalf("decode the excerpt's tree: %v", err)
			}
			if _, html := drawnTask(drawn); html == row.left {
				t.Fatalf("the excerpt's tree %s holds an html node: %t, want %t", tree, html, !row.left)
			}
		})
	}
}

// A document block's stored cut that holds a task form before a display formula, cited from a
// comment, is decided by the references read in the grammar of the renderer stamp of the version
// it was cut from, the grammar its tree is drawn in: where a math renderer stamped the version the
// formula ends the comment's paragraph and the comment draws as nothing, and where a base renderer
// did the comment is a paragraph's words and draws, on a build that creates math and on one that
// does not. A cut behind a byte order mark is a piece of its block's text, whose leading U+FEFF is
// text, so it is decided and drawn on its spelled reading, in that grammar too.
func TestAGraphReadDecidesAnExcerptsTaskFormInTheGrammarOfItsVersion(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process's creation policy.
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	createReferenceAPIProject(t, handler, "FORMS")
	issue := createReferenceAPIIssue(t, handler, "FORMS")
	document := createProjectDocument(t, handler, "FORMS", "Forms", "Row 1.\n\nRow 2.\n")
	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
	const task = "- [x] <!-- -->\n  $$\n  x^2\n  $$\n"
	cuts := []string{task, "\ufeffWords.\n\n" + task}
	if len(blocks) != len(cuts) {
		t.Fatalf("the document's blocks are %+v, want one for each of the %d cuts", blocks, len(cuts))
	}
	var cited []string
	for index, cut := range cuts {
		body := map[string]any{"block_id": blocks[index].ID, "excerpt": cut, "text": cut}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/_test/block-cut", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the block cut %q: status=%d body=%s", cut, response.Code, response.Body.String())
		}
		cited = append(cited, "dispatch://FORMS/artifact/"+document.Slug+"#b-"+blocks[index].ID)
	}
	eachBuildAndStamp(t, database, document.ID, 1, func(t *testing.T, formula bool) {
		comment := createReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(cited, " and "))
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
		excerpts := map[string]*graphExcerptRead{}
		for _, edge := range answer.Edges {
			excerpts[edge.Node.ID] = edge.Excerpt
		}
		for index, cut := range cuts {
			node := document.RefKey + "#" + blocks[index].ID
			excerpt := excerpts[node]
			if excerpt == nil || excerpt.Text != cut {
				t.Fatalf("the read shows the excerpt %+v of %s, want the stored cut %q", excerpt, node, cut)
			}
			var tree drawnNode
			if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
				t.Fatalf("decode the excerpt's tree: %v", err)
			}
			if _, html := drawnTask(tree); html == formula {
				t.Fatalf("the tree %s of the cut %q holds an html node: %t, want %t", excerpt.TextTree, cut, html, !formula)
			}
		}
	})
}

// An excerpt logs one event for its cut, which holds the comment, and one miss event for each
// cause by which comments of it kept their node, however many did: a cut of two tasks, the second
// on a line its cut ends on, holds two comments whose paragraphs both run past a whole line of the
// cut, and with no proven whole text both miss, logged as one event of that cause naming two.
func TestAnExcerptLogsOneEventAndOneMissEventForEachCause(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	edge := model.GraphEdge{
		Node:    model.GraphNode{Kind: "block", ID: "example-document#b1"},
		Excerpt: &model.GraphExcerpt{BlockID: "b1", Text: "- [x] <!-- -->\n- [ ] <!-- -->"},
	}
	drawing := drawExcerptComments(edge.Excerpt.Text, false, pmdoc.DisplayGrammarNow(), excerptWhole{cause: graphExcerptMissNoProof})
	if drawing.comments != 2 || len(drawing.hidden) != 0 || drawing.misses[graphExcerptMissNoProof] != 2 {
		t.Fatalf("the cut's drawing is %+v, want two comments, both missing for no proven whole text", drawing)
	}
	logExcerptComments(slog.New(records), edge, drawing)
	events := excerptEventsOf(records.Records(), edge.Node.ID)
	if events.excerpts != 1 || len(events.misses) != 1 || !slices.Equal(events.misses[graphExcerptMissNoProof], []int64{2}) {
		t.Fatalf("the excerpt logged %+v, want one excerpt event and one miss event of %q naming two comments", events, graphExcerptMissNoProof)
	}
}

// The read of whole texts asks for a block's text only where the block's cut holds the comment on
// its last line: with no line feed after it, with one and nothing after that, or with the line
// after it cut short, each line ending read as the display read reads it; a second comment there,
// after a whole line, counts too. A cut whose every comment has a whole line after its line, and
// a cut with no comment of that value, ask for none.
func TestOnlyACutWithTheCommentOnItsLastLineAsksForAWholeText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		cut  string
		want bool
	}{
		{"- [x] <!-- -->", true},
		{"- [x] <!-- -->\n", true},
		{"- [x] <!-- -->\n  # KE", true},
		{"- [x] <!-- -->\r\n  # KE", true},
		{"- [x] <!-- -->\n- [ ] <!-- -->", true},
		{taskFormTask + "- [ ] <!-- -->", true},
		{taskFormTask, false},
		{"- [x] <!-- -->\n\n", false},
		{"- [x] <!-- -->\r\n  # KEEP\r\n", false},
		{taskFormTask + "- [ ] <!-- -->\n  > K\n", false},
		{"- [x] <!-- c -->", false},
		{"words", false},
	} {
		if got := commentEndsTheCut(row.cut); got != row.want {
			t.Errorf("commentEndsTheCut(%q) = %v, want %v", row.cut, got, row.want)
		}
	}
}

// excerptEvents is what a read logged of one graph excerpt: its excerpt events, and the comments
// each of its miss events names, by cause.
type excerptEvents struct {
	excerpts int
	misses   map[string][]int64
}

// excerptEventsOf is what records hold of the excerpt of the node whose id is node.
func excerptEventsOf(records []slog.Record, node string) excerptEvents {
	events := excerptEvents{misses: map[string][]int64{}}
	for _, record := range records {
		attrs := map[string]slog.Value{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value
			return true
		})
		if held, ok := attrs["node"]; !ok || held.String() != node {
			continue
		}
		switch record.Message {
		case graphExcerptCommentEvent:
			events.excerpts++
		case graphExcerptMissEvent:
			cause := attrs["cause"].String()
			events.misses[cause] = append(events.misses[cause], attrs["comments"].Int64())
		}
	}
	return events
}

// drawnNode is one node of a display tree, as far as the tests below read it.
type drawnNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs"`
	Content []drawnNode    `json:"content"`
}

// drawnTask is the first list item of node with a box, nil where it holds none, and whether node
// holds an html node anywhere.
func drawnTask(node drawnNode) (*drawnNode, bool) {
	var task *drawnNode
	html := node.Type == "html"
	if _, boxed := node.Attrs["checked"].(bool); node.Type == "list_item" && boxed {
		task = &node
	}
	for _, child := range node.Content {
		held, holds := drawnTask(child)
		if task == nil {
			task = held
		}
		html = html || holds
	}
	return task, html
}

// requireExcerptDrawing requires of excerpt that its text is text byte for byte and that its tree
// is the display tree of text with the comments at hidden left out (pmdoc.DisplayJSONWithout),
// which with none left out is the tree the cut alone draws, the comment's html node in it. A piece,
// a document block's cut, is read as a piece is (pmdoc.PieceMarkdown), and hidden is in that
// spelling. A tree that leaves comments out holds no html node, and its task keeps its box, its
// checked state and its empty first paragraph, and blocks blocks after it.
func requireExcerptDrawing(t *testing.T, name string, excerpt graphExcerptRead, text string, piece bool, hidden []int, blocks int) {
	t.Helper()
	if excerpt.Text != text {
		t.Fatalf("%s: the excerpt is %q, want the stored cut %q byte for byte", name, excerpt.Text, text)
	}
	read := text
	if piece {
		read = pmdoc.PieceMarkdown(text)
	}
	want := sameShape(t, pmdoc.DisplayJSONWithout(read, pmdoc.DisplayLatest, hidden))
	if got := sameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
		t.Fatalf("%s: the excerpt's tree is\n\t%s\nwant\n\t%s", name, got, want)
	}
	var tree drawnNode
	if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
		t.Fatalf("%s: decode the excerpt's tree: %v", name, err)
	}
	task, html := drawnTask(tree)
	switch {
	case len(hidden) == 0 && !html:
		t.Fatalf("%s: the excerpt's tree %s holds no html node, want the comment drawn as the cut alone draws it", name, excerpt.TextTree)
	case len(hidden) == 0:
	case html || task == nil || len(task.Content) != 1+blocks || task.Content[0].Type != "paragraph" || len(task.Content[0].Content) != 0:
		t.Fatalf("%s: the excerpt's tree %s, want a task with its box, an empty first paragraph and %d blocks after it, and no html node", name, excerpt.TextTree, blocks)
	}
}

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

func TestBodyGraphExcerptsLogOncePerReadWithoutWholeTexts(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	sent := &jitStatements{}
	handler, _, _ := newTestServer(t, testServerOptions{tracer: sent, graphExcerptLogs: slog.New(records)})
	createReferenceAPIProject(t, handler, "BODY")
	issue := createReferenceAPIIssue(t, handler, "BODY")
	body := taskFormHead + "- [ ] <!-- -->\n  > STAY\n\n  `<!-- -->`"
	comment := createReferenceAPIComment(t, handler, issue.Key, body)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	for _, source := range []struct{ kind, id string }{
		{"comment", comment.ID},
		{"message", message.ID},
	} {
		t.Run(source.kind, func(t *testing.T) {
			ref := "dispatch://" + issue.Key + "/" + source.kind + "/" + source.id
			citing := createReferenceAPIComment(t, handler, issue.Key, "See "+ref)
			for _, mode := range []struct {
				name, kind, node string
				query            url.Values
				piece            bool
			}{
				{"head", source.kind, source.id, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + citing.ID}, "kind": {"mentions"}}, false},
				{"block", "block", source.kind + "/" + source.id + "#b1", url.Values{"to": {ref}, "kind": {"part_of"}}, true},
			} {
				t.Run(mode.name, func(t *testing.T) {
					for read := 1; read <= 2; read++ {
						statements, logged := len(sent.all()), len(records.Records())
						target := "/api/v1/references?" + mode.query.Encode()
						var answer struct {
							Edges []struct {
								Node    model.GraphNode   `json:"node"`
								Excerpt *graphExcerptRead `json:"excerpt"`
							} `json:"edges"`
						}
						response := treesRequest(t, handler, target, true)
						if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
							t.Fatalf("decode GET %s: %v", target, err)
						}
						if len(answer.Edges) != 1 || answer.Edges[0].Node.ID != mode.node || answer.Edges[0].Node.Kind != mode.kind || answer.Edges[0].Excerpt == nil {
							t.Fatalf("read %d lists %+v, want one excerpt of %s %s", read, answer.Edges, mode.kind, mode.node)
						}
						excerpt := answer.Edges[0].Excerpt
						cut := body
						if excerpt.Text != cut {
							t.Fatalf("read %d: excerpt is %q, want %q byte for byte", read, excerpt.Text, cut)
						}
						markdown := cut
						if mode.piece {
							markdown = pmdoc.PieceMarkdown(markdown)
						}
						want := sameShape(t, pmdoc.DisplayJSON(markdown, pmdoc.DisplayBody))
						if got := sameShape(t, json.RawMessage(excerpt.TextTree)); !bytes.Equal(got, want) {
							t.Fatalf("read %d: body tree is %s, want its unchanged drawing %s", read, got, want)
						}
						var tree drawnNode
						if err := json.Unmarshal(excerpt.TextTree, &tree); err != nil {
							t.Fatal(err)
						}
						task, html := drawnTask(tree)
						if html || task == nil || task.Attrs["checked"] != true || len(task.Content) != 2 || task.Content[0].Type != "paragraph" || len(task.Content[0].Content) != 0 || task.Content[1].Type != "heading" {
							t.Fatalf("read %d: the body tree %s must keep the checked task and its heading, with an empty first paragraph and no HTML node", read, excerpt.TextTree)
						}
						for _, statement := range sent.all()[statements:] {
							if strings.Contains(statement.sql, "document_block_texts") && strings.Contains(statement.sql, "held.text is not null") {
								t.Fatalf("read %d sent a whole-text statement: %s", read, statement.sql)
							}
						}
						events := records.Records()[logged:]
						counted := excerptEventsOf(events, mode.node)
						if counted.excerpts != 1 || len(counted.misses) != 0 {
							t.Fatalf("read %d logged %+v, want one excerpt event and no miss", read, counted)
						}
						for _, event := range events {
							attrs := map[string]slog.Value{}
							event.Attrs(func(attr slog.Attr) bool {
								attrs[attr.Key] = attr.Value
								return true
							})
							if attrs["node"].String() == mode.node && event.Message == graphExcerptCommentEvent {
								if attrs["node_kind"].String() != mode.kind || attrs["comments"].Int64() != 3 || attrs["hidden"].Int64() != 0 {
									t.Fatalf("read %d logged %v, want node_kind=%s comments=3 hidden=0", read, attrs, mode.kind)
								}
							}
						}
					}
				})
			}
		})
	}
}
