from ed import *
f='waiting_openers_test.go'
setfunc(f,'TestHoldsWaitingOpenerFindsAnOpenerWhereverTheRendererWritesOne','''type waitingRow struct {
	name, markdown string
	holdsWaiting   bool
}

const waitingPlan = ":::plan_task{#t1}\\nRead the version.\\n:::\\n"

func waitingPlacements(typeName string) []waitingRow {
	block := ":::" + typeName + "{#a1}\\nShip it?\\n:::\\n"
	return []waitingRow{
		{name: "a " + typeName + " block at the top", markdown: block, holdsWaiting: true},
		{name: "a " + typeName + " block in a list item", markdown: "- Context\\n\\n  :::" + typeName + "{#a1}\\n  Ship it?\\n  :::\\n", holdsWaiting: true},
		{name: "a " + typeName + " block in a blockquote", markdown: "> :::" + typeName + "{#a1}\\n> Ship it?\\n> :::\\n", holdsWaiting: true},
		{name: "a " + typeName + " block in a callout", markdown: "::::callout{#c1 kind=\\"note\\" title=\\"T\\"}\\nA note.\\n\\n" + block + "::::\\n", holdsWaiting: true},
	}
}

func forEachWaitingSchema(t *testing.T, check func(t *testing.T, rows []waitingRow)) {
	t.Run("shipped", func(t *testing.T) {
		check(t, append(
			waitingPlacements("ask"),
			waitingRow{name: "a plan document", markdown: waitingPlan},
			waitingRow{name: "a plan task beside an ask block", markdown: waitingPlan + "\\n:::ask{#a1}\\nShip it?\\n:::\\n", holdsWaiting: true},
		))
	})
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, append(
			waitingPlacements("poll"),
			waitingRow{name: "an ask block alone", markdown: ":::ask{#a1}\\nShip it?\\n:::\\n"},
			waitingRow{name: "a plan document", markdown: waitingPlan},
			waitingRow{name: "a plan task beside a poll block", markdown: waitingPlan + "\\n:::poll{#a1}\\nShip it?\\n:::\\n", holdsWaiting: true},
		))
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, append(append(waitingPlacements("ask"), waitingPlacements("poll")...), waitingRow{name: "a plan document", markdown: waitingPlan}))
	})
}

func recordedPoll(t *testing.T, markdown string) *Node {
	t.Helper()
	asking := strings.ReplaceAll(markdown, ":::poll{", ":::ask{")
	tree := recorded(t, asking)
	if asking != markdown {
		Walk(tree, func(node *Node) bool {
			if node.Type == "ask" {
				node.Type = "poll"
			}
			return true
		})
	}
	return tree
}

func TestHoldsWaitingOpenerFindsAnOpenerWhereverTheRendererWritesOne(t *testing.T) {
	forEachWaitingSchema(t, func(t *testing.T, rows []waitingRow) {
		for _, test := range rows {
			if held := HoldsAskBlock(recordedPoll(t, test.markdown)); held != test.holdsWaiting {
				t.Fatalf("%s: the tree of %q holds a block that waits on a person: %t, want %t", test.name, test.markdown, held, test.holdsWaiting)
			}
			if found := HoldsWaitingOpener(test.markdown); found != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of %q = %t, want %t, as its tree holds a block that waits on a person or not", test.name, test.markdown, found, test.holdsWaiting)
			}
		}
	})
}
''')
s=func(f,'TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered')
s=s.replace('''	holds := func(t *testing.T, markdown, id, fence string) (inWritten, inRendered bool) {
		t.Helper()
		tree := recorded(t, markdown)
		rendered, err := Render(tree)
		if err != nil {
			t.Fatalf("render %q: %v", markdown, err)
		}
		for _, opener := range WaitingOpeners(id) {
			inWritten = inWritten || strings.Contains(markdown, fence+opener)
			inRendered = inRendered || strings.Contains(rendered, fence+opener)
		}
		return inWritten, inRendered
	}
''','''	holds := func(markdown, id, fence string) bool {
		return slices.ContainsFunc(WaitingOpeners(id), func(opener string) bool { return strings.Contains(markdown, fence+opener) })
	}
''')
s=s.replace('''				if inWritten, inRendered := holds(t, markdown, id, "::"); !inWritten || !inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want both", id, markdown, inWritten, inRendered)
				}
''','''				markdown := as(t, markdown)
				if !holds(markdown, id, "::") {
					t.Errorf("no opener of %q stands in %q", id, markdown)
				}
''').replace('''				if inWritten, inRendered := holds(t, markdown, id, ""); inWritten || inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want neither", id, markdown, inWritten, inRendered)
				}
''','''				markdown := as(t, markdown)
				if holds(markdown, id, "") {
					t.Errorf("an opener of %q stands in %q", id, markdown)
				}
''').replace('''func TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered(t *testing.T) {
''','''func TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered(t *testing.T) {
	requireWaitingOpenersFindTheBlock(t, func(_ *testing.T, markdown string) string { return markdown })
}

func requireWaitingOpenersFindTheBlock(t *testing.T, as func(t *testing.T, markdown string) string) {
''')
setfunc(f,'TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered',s)
# tasks: TestTaskBoxQuotesAgree
ed('task_form_test.go',('''				doc, err := Parse(fx.Markdown)
				if set.near && taskFormNearRefusesHTML(fx.Name) {
					if !errors.Is(err, ErrBlockHTML) {
						t.Fatalf("Parse = %v, want the near fixture's ErrBlockHTML", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				fromTree := CountTasks(doc)
				if got, err := CountTasksMarkdown(fx.Markdown); err != nil || got != fromTree {
					t.Errorf("CountTasksMarkdown = %+v, %v; CountTasks = %+v", got, err, fromTree)
				}
''','''				if set.near && taskFormNearRefusesHTML(fx.Name) {
					return
				}
				doc := recorded(t, fx.Markdown)
'''),
('''							if want {
								rendered, err := Render(&Node{Type: "doc", Children: []*Node{first}})
								if err != nil {
									t.Fatalf("render first paragraph for a quote: %v", err)
								}
								canonical := prefix + state.box + " " + strings.TrimSuffix(rendered, "\\n")
								t.Logf("canonical quote candidate %q selects this item: %t", canonical, itemSelectedByQuote(t, finder, canonical, paragraph))
							}
''',''),
('''						own, err := Render(&Node{Type: "doc", Children: []*Node{first}})
						if err != nil {
							t.Fatalf("render first paragraph for a quote: %v", err)
						}
						quotes := []string{prefix + box, prefix + box + " "}
						for _, words := range []string{strings.TrimSpace(own), textAfter(doc, pos+1+Size(first))} {
''','''						own := writtenInTextlessTask(t, first)
						quotes := []string{prefix + box, prefix + box + " "}
						for _, words := range []string{own, textAfter(doc, pos+1+Size(first))} {
'''),
('''func itemSelectedByQuote(''','''func writtenInTextlessTask(t *testing.T, paragraph *Node) string {
	t.Helper()
	var written strings.Builder
	for _, child := range paragraph.Children {
		switch child.Type {
		default:
			blocks, _ := child.JSON()
			t.Fatalf("a textless task holds %s, which this test writes as no Markdown", blocks)
		}
	}
	return written.String()
}

func itemSelectedByQuote('''))
# manifest hooks
ed('manifest_hooks_test.go',('''	plain, err := Parse("Question?\\n")
	if err != nil {
		t.Fatalf("parse a paragraph: %v", err)
	}
	future, err := Parse("Question?\\n\\n:::future{#future-1}\\nBody.\\n:::\\n")
	if err != nil {
		t.Fatalf("parse a document holding future: %v", err)
	}
''','''	plain := synthDoc(paragraph("Question?"))
	future := synthDoc(paragraph("Question?"), &Node{Type: "future", Attrs: Attrs{BlockID: Some("future-1")}, Children: []*Node{paragraph("Body.")}})
'''))
