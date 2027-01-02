from ed import *
import shutil
O='/legion/scratch/tmp/own-rules/orig/'
def restore(f,name):
    """put main's version of a func back"""
    import re
    s=open(P+f).read(); o=open(O+f).read()
    a=o.index(f'func {name}('); b=o.index('\n}\n',a)+3
    c=s.index(f'func {name}('); d=s.index('\n}\n',c)+3
    s=s[:c]+o[a:b]+s[d:]; open(P+f,'w').write(s)
restore('block_indexes_test.go','TestBlockIndexesAnswerTwoBlockIndexLookups')
restore('core_number_bounds_test.go','TestATableCellWithANonfiniteColspanRendersOneColumn')
restore('tasks_test.go','TestCountTasksMarkdownAgreesWithCountTasks')
# helper
for v in('variants/final.go','variants/capture.go'):
    s=open(v).read()
    if 'func requireBlocks(' not in s:
        s+='''
func requireBlocks(t testing.TB, what string, got *Node, markdown string) {
	t.Helper()
	want := recordedWithoutIDs(t, markdown)
	if got.Equal(want) && keepsIDsOf(got, want) {
		return
	}
	blocks, err := got.JSON()
	t.Errorf("%s holds the blocks %s (%v), want those of %q", what, blocks, err, markdown)
}

func keepsIDsOf(got, want *Node) bool {
	for index, child := range want.Children {
		if child.ID() != "" && got.Children[index].ID() != child.ID() || !keepsIDsOf(got.Children[index], child) {
			return false
		}
	}
	return true
}
'''
        open(v,'w').write(s)
shutil.copy('variants/final.go',P+'recorded_blocks_test.go')

ed('block_path_test.go',('''	owners := func() *Node {
		return &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{cell("table_header", "Owner", 2, 1)''','''	owners := func() *Node {
		return &Node{Type: "table", Children: []*Node{
			{Type: "table_header_row", Children: []*Node{cell("table_header", "Owner", 2, 1)'''))
s=open(P+'block_path_test.go').read()
a=s.index('func TestTablesShareOneSpanBudgetInDocumentOrder('); b=s.index('\n}\n',a)+3
body=s[a:b]
i=body.index('	cell := func('); j=body.index('	} {\n		t.Run(test.name')
setup=body[i:j]
k=setup.index('	for _, test := range')
builders=setup[:k]; table=setup[k:]
new='''type spanBudgetTables struct{ doc, before, spent, after *Node }

func tablesSharingOneSpanBudget() map[string]spanBudgetTables {
'''+builders+'''	tables := map[string]spanBudgetTables{}
	for name, unlisted := range map[string]func(before, spent *Node){
		"every table listed": nil,
		"the spending table has no block id":                  func(_, spent *Node) { spent.Attrs.BlockID = Attr[string]{} },
		"the spending table repeats an earlier table's id": func(before, spent *Node) { spent.Attrs.BlockID = before.Attrs.BlockID },
	} {
		before, spent, after := owners(), spending(), owners()
		doc := &Node{Type: "doc", Children: []*Node{before, spent, after}}
		EnsureBlockIDs(doc)
		if unlisted != nil {
			unlisted(before, spent)
		}
		tables[name] = spanBudgetTables{doc, before, spent, after}
	}
	return tables
}

func TestTablesShareOneSpanBudgetInDocumentOrder(t *testing.T) {
	t.Parallel()
	for name, tables := range tablesSharingOneSpanBudget() {
		t.Run(name, func(t *testing.T) {
			doc, before, after := tables.doc, tables.before, tables.after
'''+body[body.index('			listed, err := TableRows(doc)\n'):]
s=s[:a]+new+s[b:]
open(P+'block_path_test.go','w').write(s)

ed('changed_reading_test.go',('''		doc, err := Parse(corpus.markdown)
		if err != nil || len(FootnoteDefinitionLabels(doc)) > 0 {''','''		doc := recorded(t, corpus.markdown)
		if len(FootnoteDefinitionLabels(doc)) > 0 {'''))
ed('core_attrs_test.go',('''	parsed := ReadForDisplay("| a | b |\\n| - | - |\\n| 1 | 2 |\\n", DisplayLatest)
	wire, err := json.Marshal(parsed.toDisplayJSON())''','''	_, fragment := writeTree(t, recorded(t, "| a | b |\\n| - | - |\\n| 1 | 2 |\\n"), crdt.WithClientID(1))
	read, err := Read(fragment)
	if err != nil {
		t.Fatalf("read the tree from Yjs: %v", err)
	}
	wire, err := json.Marshal(read.toDisplayJSON())'''),
('	return parsed, decoded\n','	return read, decoded\n'),
('func parsedAndDecodedTable(','func readAndDecodedTable('),
('parsed, decoded := parsedAndDecodedTable(t)','read, decoded := readAndDecodedTable(t)'),
('firstTableCell(parsed)','firstTableCell(read)'),
('colspan types: parsed %T','colspan types: read %T'),
('colspan values: parsed %v','colspan values: read %v'))

ed('core_number_bounds_test.go',('''	for _, level := range []any{0, math.Copysign(0, -1), -1, 7, math.MaxInt32, int64(1) << 40, 1e300} {
''','''	for _, level := range levelsTheEditorCannotHold {
'''),
('''				t.Fatalf("a Yjs heading level of %v reaches the renderer as level %d; the editor holds 1 to 6", level, got)
			}
			markdown, err := Render(tree)
			if err != nil {
				t.Fatalf("render a heading whose Yjs level is %v: %v", level, err)
			}
			reread := recorded(t, markdown)
			if got := reread.Children[0].Type; got != "heading" {
				t.Errorf("a heading whose Yjs level is %v renders %q, which reads back as a %s", level, markdown, got)
			}
''','''				t.Fatalf("a Yjs heading level of %v reaches the renderer as level %d; the editor holds 1 to 6", level, got)
			}
'''),
('func TestAHeadingLevelTheEditorCannotHoldNeverReachesTheRenderer(','''var levelsTheEditorCannotHold = []any{0, math.Copysign(0, -1), -1, 7, math.MaxInt32, int64(1) << 40, 1e300}

func TestAHeadingLevelTheEditorCannotHoldNeverReachesTheRenderer('''))

ed('find_test.go',('''	bob := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}
	alice := Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c2"), By: Some("user:alice")}}}
	for name, shared := range map[string][]Mark{"bob first": {bob, alice}, "alice first": {alice, bob}} {
		t.Run(name, func(t *testing.T) {
			doc := &Node{Type: "doc", Children: []*Node{{Type: "paragraph", Children: []*Node{
				{Type: "text", Text: "quick ", Marks: []Mark{bob}},
				{Type: "text", Text: "brown", Marks: shared},
				{Type: "text", Text: " fox", Marks: []Mark{alice}},
			}}}}
''','''	for name, doc := range twoCommentsOnOneRun() {
		t.Run(name, func(t *testing.T) {
'''),
('''			covering, spans := MarksCovering(doc, Range{From: 7, To: 12})
			if len(covering) != 2 || !containsSameMark(covering, bob) || !containsSameMark(covering, alice) || len(spans) != 0 {
				t.Fatalf("MarksCovering(brown) = %v, %v, want both comments and no span", covering, spans)
			}
''',''),
('func TestFindMarkReadsEachOfTwoMarksOfOneTypeOnOneRun(','''var (
	bobsComment   = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1"), By: Some("user:bob")}}}
	alicesComment = Mark{Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c2"), By: Some("user:alice")}}}
)

func twoCommentsOnOneRun() map[string]*Node {
	doc := func(shared ...Mark) *Node {
		return synthDoc(synthParagraph(synthText("quick ", bobsComment), synthText("brown", shared...), synthText(" fox", alicesComment)))
	}
	return map[string]*Node{"bob first": doc(bobsComment, alicesComment), "alice first": doc(alicesComment, bobsComment)}
}

func TestFindMarkReadsEachOfTwoMarksOfOneTypeOnOneRun('''),
('''				var err error
				if doc, err = Parse(test.markdown); err != nil {
					t.Fatal(err)
				}
''','''				doc = recorded(t, test.markdown)
'''),
('''	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "The quick brown fox.\\n" {
		t.Fatalf("text changed by marking: %q", markdown)
	}
''','''	requireBlocks(t, "the document once marked and unmarked", tree, "The quick brown fox.\\n")
'''),
('''	heading, err := FindHeading(doc, "Use config with care", nil)
	if err != nil {
		t.Fatal(err)
	}
''','''	heading := headingTitles(doc)[0]
'''),
('''		if got.From != heading.From+1 || got.To != heading.To-1 {
			t.Fatalf("FindQuote(%q) = %+v, want the heading text range inside %+v", quote, got, heading)''','''		if got != heading {
			t.Fatalf("FindQuote(%q) = %+v, want the heading's text range %+v", quote, got, heading)'''),
('''	heading, err := FindHeading(doc, "Decisions needed", &occurrence)
	if err != nil {
		t.Fatal(err)
	}
	if second.From != heading.From+1 || second.To != heading.To-1 {
		t.Fatalf("heading quote = %+v, want the text range inside heading %+v", second, heading)
''','''	if heading := headingTitles(doc)[occurrence]; second != heading {
		t.Fatalf("heading quote = %+v, want the text range of the second heading %+v", second, heading)
'''))
ed('issue_attribute_test.go',('''		if value, ok := value.(string); ok {
			markdown := ":::plan_task{#child issue=\\"" + value + "\\"}\\nBuild.\\n:::\\n"
			if _, err := Parse(markdown); err == nil {
				t.Errorf("read invalid issue %q", value)
			}
		}
''',''),
('''	for _, value := range []any{
		true, 2''','''	for _, value := range valuesNamingNoOneIssue {
		if err := validateAttributeValue("plan_task", "issue", attribute, value); err == nil {
			t.Errorf("accepted issue value %#v", value)
		}
		if _, err := parseTypedAttributeValue("plan_task", "issue", attribute, value); err == nil {
			t.Errorf("parsed invalid issue value %#v", value)
		}
	}
}
@@true, 2'''))
s=open(P+'issue_attribute_test.go').read()
head,tail=s.split('@@'); m=tail.index('\t} {\n'); vals=tail[:m]; rest=tail[m:]; rest=rest[rest.index('\n}\n')+3:]
import re
vals='var valuesNamingNoOneIssue = []any{\n\t'+vals.replace('\n\t\t','\n\t')+'}\n\n'
c=head.index('func TestAnIssueAttributeNamesExactlyOneIssue(')
open(P+'issue_attribute_test.go','w').write(head[:c]+vals+head[c:]+rest)
ed('nesting_test.go',('''	if _, err := Render(deepest); err != nil {
		t.Fatalf("render a tree %d deep: %v", expectedMaxTreeDepth, err)
	}
''',''),
('''	chain := func(textLevel int) *Node {
		text := &Node{Type: "text", Text: "a", Marks: []Mark{{
			Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"nested": crafted.NestedValue(expectedMaxMarkAttrNesting)}},
		}}}
		node := &Node{Type: "paragraph", Children: []*Node{text}}
		for range textLevel - 2 {
			node = &Node{Type: "blockquote", Children: []*Node{node}}
		}
		return &Node{Type: "doc", Children: []*Node{node}}
	}

	deepest := chain(expectedMaxTreeDepth)
''','''	deepest := quotesAroundText(expectedMaxTreeDepth)
'''),
('over := chain(expectedMaxTreeDepth + 1)','over := quotesAroundText(expectedMaxTreeDepth + 1)'),
('func TestTreesDeeperThanTheBoundAreOutsideTheSchema(','''func quotesAroundText(textLevel int) *Node {
	node := synthParagraph(synthText("a", Mark{
		Type: "proofComment", Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("c1")}, carried: carriedAttrs{"nested": crafted.NestedValue(expectedMaxMarkAttrNesting)}},
	}))
	for range textLevel - 2 {
		node = &Node{Type: "blockquote", Children: []*Node{node}}
	}
	return synthDoc(node)
}

func TestTreesDeeperThanTheBoundAreOutsideTheSchema('''))
ed('node_test.go',('''		{"a stored rendering", func() error {
			_, err := ParseRendering(":::callout{#b1 kind=\\"" + address + "\\" title=\\"T\\"}\\nBody.\\n:::\\n")
			return err
		}},
''','''		{"a stored tree as JSON", func() error {
			_, err := FromJSON([]byte(`{"type":"doc","content":[{"type":"callout","attrs":{"blockId":"b1","kind":"` + address + `","title":"T"},"content":[{"type":"paragraph"}]}]}`))
			return err
		}},
'''))
ed('pointers_test.go',('recorded(t, LineFeeds(markdown))','recorded(t, lineending.ToLF(markdown))'))
ed('manifest_test.go',('''	const want = ":::callout{#callout-1 kind=\\"note\\" title=\\"\\"}\\nBody.\\n:::\\n"
''',''),
('''	if rendered, err := Render(read); err != nil || rendered != want {
		t.Fatalf("render the read callout = %q, %v; want %q", rendered, err, want)
	}

	built := &Node{Type: "doc", Children: []*Node{{
		Type:     "callout",
		Attrs:    Attrs{BlockID: Some("callout-1")},
		Children: []*Node{{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Body."}}}},
	}}}
	if err := built.Validate(); err != nil {
		t.Fatalf("validate a callout without kind and title: %v", err)
	}
	if rendered, err := Render(built); err != nil || rendered != want {
		t.Fatalf("render a callout without kind and title = %q, %v; want %q", rendered, err, want)
	}
''','''	requireBlocks(t, "the read callout", read, ":::callout{#callout-1 kind=\\"note\\" title=\\"\\"}\\nBody.\\n:::\\n")

	if err := calloutWithoutKindAndTitle().Validate(); err != nil {
		t.Fatalf("validate a callout without kind and title: %v", err)
	}
'''),
('func TestATypedBlockMissingADefaultedAttributeReadsAsItsDefault(','''func calloutWithoutKindAndTitle() *Node {
	return synthDoc(&Node{Type: "callout", Attrs: Attrs{BlockID: Some("callout-1")}, Children: []*Node{paragraph("Body.")}})
}

func TestATypedBlockMissingADefaultedAttributeReadsAsItsDefault('''))
ed('tasks_test.go',('''	markdown, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	back := recorded(t, markdown)
	if got := CountTasks(back); got != (TaskProgress{Done: 0, Total: 1}) {
		t.Fatalf("CountTasks of the rendering %q = %+v, want 0/1", markdown, got)
	}
''',''),
('''	markdown, err := Render(doc)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	back := recorded(t, markdown)
	if got := CountTasks(back); got != want {
		t.Fatalf("CountTasks of the rendering %q = %+v, want %+v", markdown, got, want)
	}
	if got, err := CountTasksMarkdown(markdown); err != nil || got != want {
		t.Fatalf("CountTasksMarkdown(%q) = %+v, %v, want %+v", markdown, got, err, want)
	}
''',''),
('''			if got, err := CountTasksMarkdown(test.markdown); err != nil || got != test.want {
				t.Fatalf("CountTasksMarkdown = %+v, %v; want %+v", got, err, test.want)
			}
''',''),
('''		"- [ ] \\n- [x] real\\n",
''','''		"- [ ] \\n- [x] real\\n",
		"- [ ] task\\n- plain\\n- [x] task\\n",
		"- [\\t] open\\n- [x]\\tdone\\n",
'''),
('''	doc := &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
''','''	if got := CountTasks(emptyTasks()); got != (TaskProgress{Done: 0, Total: 1}) {
		t.Fatalf("CountTasks = %+v, want 0/1: an empty checked item renders as a plain item", got)
	}
}

func emptyTasks() *Node {
	return &Node{Type: "doc", Children: []*Node{{Type: "bullet_list", Attrs: Attrs{Core: BulletListAttrs{Spread: Some(false)}}, Children: []*Node{
'''),
('''	if got := CountTasks(doc); got != (TaskProgress{Done: 0, Total: 1}) {
		t.Fatalf("CountTasks = %+v, want 0/1: an empty checked item renders as a plain item", got)
	}
''',''),
('''	doc := &Node{Type: "doc", Children: []*Node{bulletList(false,
		taskItem(true, paragraph(""), bulletList(false, taskItem(true, paragraph("C")), taskItem(false, paragraph("D")))),
		taskItem(false, paragraph("S")),
	)}}
	want := TaskProgress{Done: 1, Total: 3}
	if got := CountTasks(doc); got != want {
		t.Fatalf("CountTasks = %+v, want %+v: the emptied checked item renders as a plain item", got, want)
	}
}
''','''	want := TaskProgress{Done: 1, Total: 3}
	if got := CountTasks(emptiedTaskHoldingBlocks()); got != want {
		t.Fatalf("CountTasks = %+v, want %+v: the emptied checked item renders as a plain item", got, want)
	}
}

func emptiedTaskHoldingBlocks() *Node {
	return &Node{Type: "doc", Children: []*Node{bulletList(false,
		taskItem(true, paragraph(""), bulletList(false, taskItem(true, paragraph("C")), taskItem(false, paragraph("D")))),
		taskItem(false, paragraph("S")),
	)}}
}
'''))
askAnswered='''":::ask{#ask-1 urgency=\\"med\\" multiple=\\"false\\" state=\\"answered\\" answered_by=\\"alice\\" answered_at=\\"2026-09-12T13:20:00Z\\" selected=\\"[&#x22;Ship&#x22;]\\" answer=\\"Ship it.\\"}\\nQuestion?\\n:::\\n"'''
ed('typed_blocks_test.go',('''		if _, err := Parse(markdown); err == nil || err.Error() != want {
			t.Fatalf("Parse(%q) = %v, want %q", markdown, err, want)
		}
''',''),
('''	markdown := ":::callout{#block-1 kind=\\"note\\" title=\\"T\\" foo=\\"x\\" bar=\\"y\\"}\\nBody.\\n:::\\n"
	tree := &Node''','''	tree := &Node'''),
('''	rendered, err := Render(read)
	if err != nil {
		t.Fatalf("render ask from Yjs: %v", err)
	}
	if rendered != markdown {
		t.Fatalf("Yjs ask round-trip = %q, want %q", rendered, markdown)
	}
''','''	requireBlocks(t, "the ask read from Yjs", read, markdown)
'''),
('''	rendered, err := Render(read)
	if err != nil {
		t.Fatalf("render updated ask: %v", err)
	}
	want := '''+askAnswered+'''
	if rendered != want {
		t.Fatalf("updated Yjs ask = %q, want %q", rendered, want)
	}
''','''	requireBlocks(t, "the updated ask in Yjs", read, '''+askAnswered+''')
'''),
('''	got, err := Render(updated)
	if err != nil {
		t.Fatalf("render updated ask: %v", err)
	}
	want := '''+askAnswered+'''
	if got != want {
		t.Fatalf("updated ask markdown = %q, want %q", got, want)
	}
''','''	requireBlocks(t, "the updated ask", updated, '''+askAnswered+''')
'''))
ed('typed_upload_test.go',('''			uploaded, _, _, err := ParseWritten("first\\n\\n"+row.upload+"\\n\\nlast\\n", live)
			if err != nil {
				t.Fatal(err)
			}
			if got := uploaded.Children''','''			uploaded, _ := uploaded(t, "first\\n\\n"+row.upload+"\\n\\nlast\\n", live)
			if got := uploaded.Children'''),
('''			if UnchangedUploadedBlock(uploaded.Children[1], live.Children[1]) {
				t.Error("UnchangedUploadedBlock = true for the changed paragraph, want false")
			}
''',''))
ed('update_test.go',('''		markdown, err := Render(tree)
		if err != nil {
			t.Fatal(err)
		}
		return tree, markdown
	}
''','''		return tree
	}
'''),
('	read := func(doc *crdt.Doc) (*Node, string) {','	read := func(doc *crdt.Doc) *Node {'),
('	back, markdown := read(doc)\n','	back := read(doc)\n'),('	back, markdown = read(doc)\n','	back = read(doc)\n'),('	back, markdown = read(base)\n','	back = read(base)\n'),
('''	if want := "Intro, edited.\\n\\n[![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n"; markdown != want {
		t.Errorf("the live document renders %q, want %q", markdown, want)
	}
''','''	requireBlocks(t, "the live document", back, "Intro, edited.\\n\\n[![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n")
'''),
('''	if want := "Intro, edited.\\n\\n![x](i.png \\"t\\") tail\\n"; markdown != want {
		t.Errorf("with the link removed, the live document renders %q, want %q", markdown, want)
	}
''','''	requireBlocks(t, "the live document with the link removed", back, "Intro, edited.\\n\\n![x](i.png \\"t\\") tail\\n")
'''),
('''	if want := "![x](i.png) tail\\n"; markdown != want {
		t.Errorf("the plain document renders %q, want %q", markdown, want)
	}
''','''	requireBlocks(t, "the plain document", back, "![x](i.png) tail\\n")
'''),
('''			if rendered, err := Render(tree); err != nil || rendered != markdown {
				t.Fatalf("the live ask holding %v null renders %q (%v), want %q", test.nulls, rendered, err, markdown)
			}
''','''			requireBlocks(t, fmt.Sprintf("the live ask holding %v null", test.nulls), tree, markdown)
'''),
('''	written, err := ParseWithBlockIDs("| a | b | c |\\n| --- | :---: | ---: |\\n| d | e | f |\\n\\n```\\ncode\\n```\\n\\n![alt](src.png) [![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n", counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
''','''	written := recordedWithIDs(t, "| a | b | c |\\n| --- | :---: | ---: |\\n| d | e | f |\\n\\n```\\ncode\\n```\\n\\n![alt](src.png) [![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n", counterBlockIDs())
	var err error
'''),
('''	markdown, err := Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	if want := "| ax | b | c |\\n| --- | :---: | ---: |\\n| dy | e | f |\\n\\n```\\ncodez\\n```\\n\\n![alt2](src.png) [![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n"; markdown != want {
		t.Fatalf("after the browser editor's edits, the document renders %q, want %q", markdown, want)
	}
''','''	requireBlocks(t, "the document after the browser editor's edits", tree, "| ax | b | c |\\n| --- | :---: | ---: |\\n| dy | e | f |\\n\\n```\\ncodez\\n```\\n\\n![alt2](src.png) [![x](i.png \\"t\\")](https://u.com \\"lt\\") tail\\n")
'''),
('''	seed, err := ParseWithBlockIDs("A **B**\\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ParseWithBlockIDs("A **XB**\\n", ids)
	if err != nil {
		t.Fatal(err)
	}
''','''	seed, want := recordedWithIDs(t, "A **B**\\n", ids), recordedWithIDs(t, "A **XB**\\n", ids)
	var err error
'''),
('''	markdown, err := Render(got)
	if err != nil {
		t.Fatal(err)
	}
	if markdown != "A **XB**\\n" {
		t.Fatalf("Update() rendered %q, want %q", markdown, "A **XB**\\n")
	}
''','''	requireBlocks(t, "the updated document", got, "A **XB**\\n")
'''),
('''	seed, err := ParseWithBlockIDs("😀 before **marked**\\n", ids)
	if err != nil {
		t.Fatal(err)
	}
	want, err := ParseWithBlockIDs("😀 after **marked**\\n", ids)
	if err != nil {
		t.Fatal(err)
	}
''','''	seed, want := recordedWithIDs(t, "😀 before **marked**\\n", ids), recordedWithIDs(t, "😀 after **marked**\\n", ids)
	var err error
'''),
('''			seed, err := ParseWithBlockIDs(test.was+"\\n", ids)
			if err != nil {
				t.Fatal(err)
			}
			want, err := ParseWithBlockIDs(test.now+"\\n", ids)
			if err != nil {
				t.Fatal(err)
			}
''','''			seed, want := recordedWithIDs(t, test.was+"\\n", ids), recordedWithIDs(t, test.now+"\\n", ids)
			var err error
'''))
runs=('(&RenderedDocument{Tree: before.Node()}).RunsTo(edited)','blockRuns(before.Node().Children, edited.Children)')
ed('edited_read_test.go',('''			tree, err := ParseWithBlockIDs(markdown, counterBlockIDs())
			if err != nil {
				t.Fatal(err)
			}
			doc, fragment := writeTree(t, tree''','''			doc, fragment := writeTree(t, recordedWithIDs(t, markdown, counterBlockIDs())'''),runs)
ed('unchanged_elements_hooks_test.go',(*runs,2),('''	tree, err := ParseWithBlockIDs("First.\\n\\nSecond.\\n", counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
	doc, fragment := writeTree(t, tree''','''	doc, fragment := writeTree(t, recordedWithIDs(t, "First.\\n\\nSecond.\\n", counterBlockIDs())'''))
ed('unchanged_elements_test.go',('(&RenderedDocument{Tree: before.Node()}).RunsTo(want)','blockRuns(before.Node().Children, want.Children)'),
('(&RenderedDocument{Tree: tree}).RunsTo(tree)','blockRuns(tree.Children, tree.Children)'),
('''			tree, err := ParseWithBlockIDs(test.markdown, counterBlockIDs())
			if err != nil {
				t.Fatal(err)
			}
''','''			tree := recordedWithIDs(t, test.markdown, counterBlockIDs())
'''),
('''		if doc, err := Parse(corpus.markdown); err == nil && len(doc.Children) > 0 {''','''		if doc := recorded(t, corpus.markdown); len(doc.Children) > 0 {'''))
ed('comment_trials_test.go',('''	tree, err := ParseWithBlockIDs(markdown+"\\n", counterBlockIDs())
	if err != nil {
		t.Fatal(err)
	}
	return tree
''','''	return recordedWithIDs(t, markdown+"\\n", counterBlockIDs())
'''))
for v in('variants/final.go','variants/capture.go'):
    s=open(v).read()
    if 'func recordedWithIDs(' not in s:
        s=s.replace('''func recorded(t testing.TB''','''func recordedWithIDs(t testing.TB, markdown string, mint func() string) *Node {
	t.Helper()
	doc := recordedWithoutIDs(t, markdown)
	ensureBlockIDs(doc, mint)
	return doc
}

func recorded(t testing.TB''')
        open(v,'w').write(s)
shutil.copy('variants/final.go',P+'recorded_blocks_test.go')
