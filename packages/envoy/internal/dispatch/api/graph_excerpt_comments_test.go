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

const (
	taskFormTask = "- [x] <!-- -->\n  # KEEP\n"
	taskFormHead = taskFormTask + "\n"
)

const (
	markedTask  = "\ufeff" + taskFormTask
	markedLater = "\ufeffWords.\n\n" + taskFormTask
)

type taskFormFixture struct{ name, text string }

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

const cutReach = 2 * refs.BlockExcerptRunes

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

type excerptEvents struct {
	excerpts int
	misses   map[string][]int64
}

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

type drawnNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs"`
	Content []drawnNode    `json:"content"`
}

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

func TestTheGraphReadLeavesOutEachTaskFormCommentItsCutOrProvenTextDecides(t *testing.T) {
	t.Parallel()
	records := &logtest.Recorder{}
	handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, graphExcerptLogs: slog.New(records)})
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

	read := func(t *testing.T, comment model.Comment) (map[string]graphExcerptRead, []slog.Record) {
		t.Helper()
		logged := len(records.Records())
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
		return excerpts, records.Records()[logged:]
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
		excerpts, logged := read(t, createReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(every, " and ")))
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
		excerpts, logged := read(t, createReferenceAPIComment(t, handler, issue.Key, "See "+strings.Join(onCut, " and ")))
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
	handler, _, _ := newTestServer(t, testServerOptions{graphExcerptLogs: slog.New(records)})
	createReferenceAPIProject(t, handler, "BODY")
	issue := createReferenceAPIIssue(t, handler, "BODY")
	body := taskFormHead + "- [ ] <!-- -->\n  > STAY\n\n  `<!-- -->`"
	comment := createReferenceAPIComment(t, handler, issue.Key, body)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	// A message's address names the comment with its id, so a read of the message, cited by that
	// address, lists the comment and its block.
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
				{"head", "comment", source.id, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + citing.ID}, "kind": {"mentions"}}, false},
				{"block", "block", "comment/" + source.id + "#b1", url.Values{"to": {ref}, "kind": {"part_of"}}, true},
			} {
				t.Run(mode.name, func(t *testing.T) {
					for read := 1; read <= 2; read++ {
						logged := len(records.Records())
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
