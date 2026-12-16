package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func apiMathReadingCorpus(t *testing.T) (string, []string) {
	t.Helper()
	raw, err := os.ReadFile("../pmdoc/testdata/corpus/math-reading-walk.md")
	if err != nil {
		t.Fatal(err)
	}
	whole := string(raw)
	blocks := strings.Split(strings.TrimSuffix(whole, "\n"), "\n\n")
	if len(blocks) != 4 {
		t.Fatalf("math reading corpus has %d blocks, want four", len(blocks))
	}
	return whole, blocks
}

func mathCutTreeSources(t *testing.T, tree displaymodel.DisplayTree) []string {
	t.Helper()
	var root footnotedTreeNode
	if err := json.Unmarshal(tree, &root); err != nil {
		t.Fatal(err)
	}
	var sources []string
	var visit func(footnotedTreeNode)
	visit = func(node footnotedTreeNode) {
		if node.Type == "math_inline" || node.Type == "math_block" {
			if len(node.Content) != 1 || node.Content[0].Type != "text" || len(node.Content[0].Marks) != 0 {
				t.Fatalf("formula has no single unmarked source: %s", tree)
			}
			sources = append(sources, node.Content[0].Text)
			return
		}
		for _, child := range node.Content {
			visit(child)
		}
	}
	visit(root)
	return sources
}

func TestMathFirstLineTreesNeverDrawAnOpenBlock(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	whole, blocks := apiMathReadingCorpus(t)
	for _, creating := range []bool{false, true} {
		func() {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			handler, _, _, _, _ := directConversationFrom(t, "alice")
			issue := createInteractionIssue(t, handler, "MATHLINE", "Math first lines", "A spec.")
			for _, fixture := range []struct{ name, body, line string }{
				{"display opener", blocks[1], strings.Split(blocks[1], "\n")[0]},
				{"equation opener", blocks[2], strings.Split(blocks[2], "\n")[0]},
				{"math fence opener", blocks[3], strings.Split(blocks[3], "\n")[0]},
				{"intact inline", whole, blocks[0]},
			} {
				root := createThreadComment(t, handler, issue.Key, map[string]any{"body": fixture.body}, "alice")
				createThreadComment(t, handler, issue.Key, map[string]any{"body": "A reply.", "reply_to": root.ID}, "bob")
				agent, _ := agentThread(t, handler, "btw", fixture.body, "An agent reply.")
				requireLine := func(t *testing.T, line string, tree displaymodel.DisplayTree) {
					t.Helper()
					if line != fixture.line {
						t.Fatalf("line = %q, want %q", line, fixture.line)
					}
					want := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(line, pmdoc.DisplayBody)
					if creating && fixture.name == "math fence opener" {
						want = unlabelledMathCodeJSON(t, want)
					}
					if creating && fixture.name == "intact inline" {
						sources := mathCutTreeSources(t, tree)
						source := line[strings.IndexByte(line, '$')+1 : strings.LastIndexByte(line, '$')]
						if !slices.Equal(sources, []string{source}) {
							t.Fatalf("first line formulas = %q, want %q", sources, source)
						}
						return
					}
					if !bytes.Equal(sameShape(t, json.RawMessage(tree)), sameShape(t, want)) {
						t.Fatalf("creating=%t: tree = %s, want %s", creating, tree, want)
					}
				}
				page := decodeBody[displaymodel.MyRepliesResponse](t, treesRequest(t, handler, "/api/v1/me/replies?kind=reply,agent", true))
				for _, id := range []string{root.ID, agent.ID} {
					for _, row := range []string{"my-reply-subject", "inbox-thread-title"} {
						t.Run(row+": "+fixture.name, func(t *testing.T) {
							thread := replyRow(t, page, id)
							requireLine(t, thread.Subject, thread.SubjectTree)
						})
					}
				}
				t.Run("person-node-title: "+fixture.name, func(t *testing.T) {
					nodes := decodeBody[struct {
						Rows []personNode `json:"rows"`
					}](t, treesRequest(t, handler, "/api/v1/people/alice/nodes", true))
					for _, node := range nodes.Rows {
						if node.ID == root.ID {
							requireLine(t, node.Title, node.TitleTree)
							return
						}
					}
					t.Fatalf("the person page holds no row for %s", root.ID)
				})
				t.Run("item-match-first-line: "+fixture.name, func(t *testing.T) {
					line, piece := refs.FirstLine(root.Body, text.Origins{})
					candidate := refs.Candidate{Kind: "comment", ID: root.ID, FirstLine: line, FirstLinePiece: piece}
					candidates := []refs.Candidate{candidate, candidate}
					if fixture.name != "intact inline" {
						candidates[1] = refs.Candidate{Kind: "block", ID: "b1", FirstLine: line, FirstLinePiece: true, FirstLineMath: true}
					}
					request := httptest.NewRequest(http.MethodGet, "/api/v1/comments/abcd1234", nil)
					request.Header.Set("Dispatch-Trees", "1")
					answer := httptest.NewRecorder()
					writeAmbiguousID(answer, request, &refs.ErrPrefixAmbiguous{Prefix: "abcd1234", Candidates: candidates})
					if answer.Code != http.StatusConflict {
						t.Fatalf("ambiguous answer = %d: %s", answer.Code, answer.Body.String())
					}
					for _, got := range decodeBody[ambiguousIDAnswer](t, answer).Candidates {
						requireLine(t, got.FirstLine, got.FirstLineTree)
					}
				})
			}
		}()
	}
}

func TestMathExcerptTreesNeverDrawAPartialBlock(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	_, blocks := apiMathReadingCorpus(t)
	padded := func(block string) string {
		lines := strings.Split(block, "\n")
		keep := len(lines[0]) + 1 + len(lines[1])/2
		return strings.Repeat("z", refs.BlockExcerptRunes-keep-2) + "\n\n" + block
	}
	for _, fixture := range []struct {
		name, body string
		whole      bool
	}{
		{"display opener", blocks[1][:strings.IndexByte(blocks[1], '\n')], false},
		{"equation opener", blocks[2][:strings.IndexByte(blocks[2], '\n')], false},
		{"math fence opener", blocks[3][:strings.IndexByte(blocks[3], '\n')], false},
		{"display source", padded(blocks[1]), false},
		{"equation source", padded(blocks[2]), false},
		{"fence source", padded(blocks[3]), false},
		{"whole display", blocks[1] + "\n\n" + strings.Repeat("z", refs.BlockExcerptRunes), true},
		{"whole equation", blocks[2] + "\n\n" + strings.Repeat("z", refs.BlockExcerptRunes), true},
	} {
		cut := refs.BlockExcerpt(fixture.body, text.Origins{})
		for _, host := range []struct {
			row  string
			read func() displaymodel.DisplayTree
		}{
			{"referenced-by-excerpt", func() displaymodel.DisplayTree {
				var edges []graphEdgeRead
				shapeBuilt(true, func(reader *displayTreeReader) {
					edges = graphEdgeReads([]refs.Edge{{GraphEdge: model.GraphEdge{Node: model.GraphNode{Kind: "comment"}, Excerpt: &model.GraphExcerpt{Text: cut}}}}, reader, nil, nil)
				})
				return edges[0].Excerpt.TextTree
			}},
			{"referenced-by-excerpt", func() displaymodel.DisplayTree {
				node := model.GraphNode{Kind: "block", BlockID: "b1", Parent: &model.NodeParent{Kind: "artifact", ID: "document"}}
				var edges []graphEdgeRead
				shapeBuilt(true, func(reader *displayTreeReader) {
					edges = graphEdgeReads([]refs.Edge{{GraphEdge: model.GraphEdge{Node: node, Excerpt: &model.GraphExcerpt{BlockID: "b1", Text: cut, TextMath: true}}}}, reader, nil, nil)
				})
				return edges[0].Excerpt.TextTree
			}},
			{"artifacts-reference-name", func() displaymodel.DisplayTree {
				var read issueReferencesRead
				shapeBuilt(true, func(reader *displayTreeReader) {
					read = newIssueReferencesRead(model.IssueReferences{Links: []model.ReferenceLink{{Node: model.GraphNode{Kind: "comment"}, Name: cut}}}, reader)
				})
				return read.Links[0].NameTree
			}},
			{"referenced-by-excerpt", func() displaymodel.DisplayTree {
				reader := builtDisplayTrees(true)
				read := newReplyBlockRead(&model.ReplyBlock{Node: "comment/c1#b1", Text: cut}, reader)
				if err := reader.resolve(); err != nil {
					t.Fatal(err)
				}
				return read.TextTree
			}},
			{"referenced-by-excerpt", func() displaymodel.DisplayTree {
				reader := builtDisplayTrees(true)
				var tree displaymodel.DisplayTree
				registerBlockTree(reader, pmdoc.DisplayVersion, &tree, blockTreeSource{text: pmdoc.RenderedText(cut, true), piece: true})
				if err := reader.resolve(); err != nil {
					t.Fatal(err)
				}
				return tree
			}},
			{"referenced-by-excerpt", func() displaymodel.DisplayTree {
				reader := builtDisplayTrees(true)
				read := graphNodeRead{GraphNode: model.GraphNode{Kind: "comment", Text: cut}}
				read.shape(reader, graphFootnotes{}, graphPrefixes{})
				if err := reader.resolve(); err != nil {
					t.Fatal(err)
				}
				return read.TextTree
			}},
		} {
			t.Run(host.row+": "+fixture.name, func(t *testing.T) {
				got := json.RawMessage(host.read())
				base := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(cut, pmdoc.DisplayBody)
				if fixture.name == "math fence opener" || fixture.name == "fence source" {
					base = unlabelledMathCodeJSON(t, base)
				}
				if !fixture.whole {
					if !bytes.Equal(sameShape(t, got), sameShape(t, base)) {
						t.Fatalf("open excerpt = %s, want ordinary tree %s", got, base)
					}
					return
				}
				sources := mathCutTreeSources(t, displaymodel.DisplayTree(got))
				source := strings.Split(fixture.body, "\n")[1]
				if !slices.Equal(sources, []string{source}) || bytes.Equal(sameShape(t, got), sameShape(t, base)) {
					t.Fatalf("whole excerpt sources = %q, tree = %s; want the intact display formula %q", sources, got, source)
				}
			})
		}
	}
}

// unlabelledMathCodeJSON is raw, an ordinary display tree, with the language taken off each code
// block whose language is math, as a cut read on a build that creates math answers a
// math-language fence it leaves open.
func unlabelledMathCodeJSON(t *testing.T, raw json.RawMessage) json.RawMessage {
	t.Helper()
	label := []byte(`"language":"math"`)
	if !bytes.Contains(raw, label) {
		t.Fatalf("ordinary tree holds no math-language code: %s", raw)
	}
	return bytes.ReplaceAll(raw, label, []byte(`"language":null`))
}

// TestMathStoredFenceBacklinkCutsKeepOrdinaryBuildsUnchanged reads a document block's stored
// backlink excerpt (refs.BlockExcerpt) of the walk's math fence, in a base-stamped and a
// math-stamped version, cut inside the fence's source and holding it whole: a build that creates
// math answers the open fence as code with no language, which its dashboard cannot draw as a
// formula, and the whole fence with its language; an ordinary build answers both as before, the
// ordinary tree. The ordinary build runs before and after the creating one, so a reading cached by
// one build is never answered on the other.
func TestMathStoredFenceBacklinkCutsKeepOrdinaryBuildsUnchanged(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	_, blocks := apiMathReadingCorpus(t)
	fence := blocks[len(blocks)-1]
	at := strings.IndexByte(fence, '\n') + 1
	for _, creating := range []bool{false, true, false} {
		func() {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			for _, stamped := range []bool{false, true} {
				for _, complete := range []bool{false, true} {
					t.Run(fmt.Sprintf("referenced-by-excerpt: stored math fence creating=%t stamped=%t whole=%t", creating, stamped, complete), func(t *testing.T) {
						markdown := fence + strings.Repeat("\n\nAfter.", 80)
						if !complete {
							keep := at + 3
							markdown = strings.Repeat("z", refs.BlockExcerptRunes-keep-2) + "\n\n" + markdown
						}
						cut := refs.BlockExcerpt(markdown, text.Origins{})
						node := model.GraphNode{Kind: "block", BlockID: "b1", Parent: &model.NodeParent{Kind: "artifact", ID: "document"}}
						var edges []graphEdgeRead
						shapeBuilt(true, func(reader *displayTreeReader) {
							edges = graphEdgeReads([]refs.Edge{{GraphEdge: model.GraphEdge{Node: node, Excerpt: &model.GraphExcerpt{BlockID: "b1", Text: cut, TextMath: stamped}}}}, reader, nil, nil)
						})
						got := edges[0].Excerpt.TextTree
						want := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(cut, pmdoc.DisplayBody)
						if creating && !complete {
							want = unlabelledMathCodeJSON(t, want)
						}
						if !bytes.Equal(sameShape(t, json.RawMessage(got)), sameShape(t, want)) {
							t.Fatalf("backlink excerpt tree = %s, want %s", got, want)
						}
					})
				}
			}
		}()
	}
}

// TestMathFirstLineReaderNeverDrawsFromInsideInlineSource cuts a first line, by firstLineRunes and
// by the person page's 240, inside the corpus's first one-line formula whose source holds other
// dollars, before the closing brace of its text group and before its closing dollar, and reads it
// as every first line is read (a cut, pmdoc.Text.Cut): the tree is the ordinary tree on both builds.
func TestMathFirstLineReaderNeverDrawsFromInsideInlineSource(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	raw, err := os.ReadFile("../pmdoc/testdata/corpus/math-dollar-tries.md")
	if err != nil {
		t.Fatal(err)
	}
	var line string
	func() {
		defer pmdoc.CreateStagedForTest()()
		for _, block := range strings.Split(string(raw), "\n\n") {
			source := block[1 : len(block)-1]
			if !strings.Contains(block, "\n") && strings.Contains(source, "$") && slices.Equal(mathCutTreeSources(t, displaymodel.DisplayTree(pmdoc.DisplayJSON(block, pmdoc.DisplayBody))), []string{source}) {
				line = block
				return
			}
		}
		t.Fatal("the corpus holds no line that is one formula whose source holds dollars")
	}()
	for _, creating := range []bool{false, true} {
		func() {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			for _, bound := range []int{160, 240} {
				for _, kept := range []int{len(line) - 2, len(line) - 1} {
					t.Run(fmt.Sprintf("inbox-thread-title: %d-rune first line keeping %d bytes creating=%t", bound, kept, creating), func(t *testing.T) {
						body := strings.Repeat("z", bound-1-kept) + line + " after."
						first, piece := refs.FirstLineWithin(body, text.Origins{}, bound)
						if !strings.HasSuffix(first, line[:kept]+"…") {
							t.Fatalf("first line %q does not end after %q", first, line[:kept])
						}
						reader := builtDisplayTrees(true)
						var tree displaymodel.DisplayTree
						firstLine := pmdoc.InputText(first)
						if piece {
							firstLine = firstLine.Piece()
						}
						reader.textIn(pmdoc.DisplayBody, &tree, firstLine.Cut())
						if err := reader.resolve(); err != nil {
							t.Fatal(err)
						}
						want := pmdoc.DisplayRenderingGrammar(false).DisplayJSON(first, pmdoc.DisplayBody)
						if !bytes.Equal(sameShape(t, json.RawMessage(tree)), sameShape(t, want)) {
							t.Fatalf("first-line tree = %s, want the ordinary tree %s", tree, want)
						}
					})
				}
			}
		}()
	}
}
