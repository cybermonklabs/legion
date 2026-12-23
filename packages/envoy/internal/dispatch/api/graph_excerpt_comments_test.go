package api

import (
	"bytes"
	"encoding/json"
	"log/slog"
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
			whole := pmdoc.ReadTaskFormComments(fixture.text)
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
				drawing := drawExcerptComments(cut, excerptWhole{text: fixture.text})
				if len(drawing.misses) > 0 {
					t.Errorf("the cut at %d, %q, misses %v with its whole text at hand", offset, cut, drawing.misses)
				}
				closed := map[int]bool{}
				for _, place := range pmdoc.ReadTaskFormComments(cut).Comments {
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
				if got := drawExcerptComments(fixture.text, excerptWhole{text: fixture.text}).hidden; !slices.Equal(got, wanted) {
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
			drawing := drawExcerptComments(cut, row.whole)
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
		drawing := drawExcerptComments(taskFormTask, excerptWhole{text: stopped})
		if !slices.Equal(drawing.hidden, []int{6}) || len(drawing.misses) != 0 {
			t.Errorf("the cut leaves out %v and misses %v, want the comment at 6 left out on the cut", drawing.hidden, drawing.misses)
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
	drawing := drawExcerptComments(edge.Excerpt.Text, excerptWhole{cause: graphExcerptMissNoProof})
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
