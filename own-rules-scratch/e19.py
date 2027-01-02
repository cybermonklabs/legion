import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
D='drawn_blocks_test.go'; B='beside_markdown_test.go'
ed(D,('''func linkedParagraph(before, text, href, title, after string) *Node {
	link := Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: Some(title)}}}
	return &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: before}, {Type: "text", Text: text, Marks: []Mark{link}}, {Type: "text", Text: after}}}
}

func table(rows ...[]string) *Node {
	drawn := &Node{Type: "table"}
	for at, texts := range rows {
''','''func linkMark(href string, title Attr[string]) Mark {
	return Mark{Type: "link", Attrs: MarkAttrs{Core: LinkAttrs{Href: Some(href), Title: title}}}
}

func strongMark() Mark {
	return Mark{Type: "strong", Attrs: MarkAttrs{Core: StrongAttrs{Marker: Some("*")}}}
}

func emphasisMark(marker string) Mark {
	return Mark{Type: "emphasis", Attrs: MarkAttrs{Core: EmphasisAttrs{Marker: Some(marker)}}}
}

func codeMark() Mark { return Mark{Type: "inlineCode"} }

func linkedParagraph(before, text, href, title, after string) *Node {
	return synthParagraph(synthText(before), synthText(text, linkMark(href, Some(title))), synthText(after))
}

func runs(text string, marks ...Mark) []*Node { return []*Node{synthText(text, marks...)} }

func joinedRuns(separator string, parts ...[]*Node) []*Node {
	var joined []*Node
	add := func(run *Node) {
		if last := len(joined) - 1; last >= 0 && marksEqual(joined[last].Marks, run.Marks) {
			joined[last].Text += run.Text
			return
		}
		joined = append(joined, synthText(run.Text, run.Marks...))
	}
	for at, part := range parts {
		if at > 0 && separator != "" {
			add(synthText(separator))
		}
		for _, run := range part {
			add(run)
		}
	}
	return joined
}

func table(rows ...[]string) *Node {
	drawn := make([][][]*Node, len(rows))
	for at, texts := range rows {
		for _, text := range texts {
			drawn[at] = append(drawn[at], paragraph(text).Children)
		}
	}
	return tableOfRuns(drawn...)
}

func tableOfRuns(rows ...[][]*Node) *Node {
	drawn := &Node{Type: "table"}
	for at, cells := range rows {
'''),
('		for _, text := range texts {\n			row.Children = append(row.Children, &Node{','		for _, cell := range cells {\n			row.Children = append(row.Children, &Node{'),
('				Type:     cell,\n','				Type:     kind,\n'),
('		row, cell := &Node{Type: "table_row"}, "table_cell"\n','		row, kind := &Node{Type: "table_row"}, "table_cell"\n'),
('			row.Type, cell = "table_header_row", "table_header"\n','			row.Type, kind = "table_header_row", "table_header"\n'),
('				Children: []*Node{paragraph(text)},\n','				Children: []*Node{synthParagraph(cell...)},\n'),
)
# comment trials
F='comment_trials_test.go'
ed(F,('''	paragraphs := make([]string, 12)
	for index := range paragraphs {
		paragraphs[index] = trialSentence(trialWords(random, 40))
	}
	first := parseTrialText(t, strings.Join(paragraphs, "\\n\\n"))
''','''	paragraphs := make([]*Node, 12)
	for index := range paragraphs {
		paragraphs[index] = trialSentence(trialWords(random, 40))
	}
	first := trialText(paragraphs...)
'''),
('func trialWords(random *rand.Rand, count int) []string {\n	words := make([]string, count)\n','func trialWords(random *rand.Rand, count int) [][]*Node {\n	words := make([][]*Node, count)\n'),
('			words[index] = "`" + string(word) + "`"\n','			words[index] = runs(string(word), codeMark())\n'),
('			words[index] = fmt.Sprintf("[%s](https://example.test/%[1]s)", word)\n','			words[index] = runs(string(word), linkMark(fmt.Sprintf("https://example.test/%s", word), Null[string]()))\n'),
('			words[index] = "**" + string(word) + "**"\n','			words[index] = runs(string(word), strongMark())\n'),
('			words[index] = string(word)\n','			words[index] = runs(string(word))\n'),
('''func trialSentence(words []string) string {
	return "Part " + strings.Join(words, " ") + "."
}

func parseTrialText(t *testing.T, markdown string) *Node {
	t.Helper()
	return recordedWithIDs(t, markdown+"\\n", counterBlockIDs())
}
''','''func trialSentence(words [][]*Node) *Node {
	return synthParagraph(joinedRuns("", runs("Part "), joinedRuns(" ", words...), runs("."))...)
}

func trialText(paragraphs ...*Node) *Node {
	doc := synthDoc(paragraphs...)
	ensureBlockIDs(doc, counterBlockIDs())
	return doc
}
'''),
('lettersOf(parseTrialText(t, trialSentence(trialWords(random, 1+random.IntN(10)))).Children[0])','lettersOf(trialSentence(trialWords(random, 1+random.IntN(10))))'),
('	paragraphs := make([][]string, 330)\n','	paragraphs := make([][][]*Node, 330)\n'),
('''		sentences := make([]string, len(paragraphs))
''','''		sentences := make([]*Node, len(paragraphs))
'''),
('		return parseTrialText(t, strings.Join(sentences, "\\n\\n"))\n','		return trialText(sentences...)\n'),
)
unimp(F,'strings')
# real size
F='find_marks_test.go'
s=open(P+F).read()
a=s.index('func realSizeMarkdown('); b=s.index('\n}\n',a)+3
old=s[a:b]
new='''func realSizeDocument(sections int, seed int64) *Node {
	rng := rand.New(rand.NewPCG(uint64(seed), 0x9e3779b97f4a7c15))
	word := func() string { return realSizeWords[rng.IntN(len(realSizeWords))] }
	words := func(count int) string {
		parts := make([]string, count)
		for index := range parts {
			parts[index] = word()
		}
		return strings.Join(parts, " ")
	}
	link := 0
	sentence := func() []*Node {
		count := 6 + rng.IntN(11)
		parts := make([][]*Node, 0, count)
		for len(parts) < count {
			switch rng.IntN(14) {
			case 0:
				parts = append(parts, runs(word(), codeMark()))
			case 1:
				parts = append(parts, runs(words(1+rng.IntN(3)), strongMark()))
			case 2:
				parts = append(parts, runs(words(1+rng.IntN(2)), emphasisMark("*")))
			case 3:
				link++
				parts = append(parts, runs(words(1+rng.IntN(3)), linkMark(fmt.Sprintf("https://example.com/p/%d", link), Null[string]())))
			default:
				parts = append(parts, runs(word()))
			}
		}
		if opening := parts[0][0]; len(opening.Marks) == 0 {
			first, width := utf8.DecodeRuneInString(opening.Text)
			opening.Text = string(unicode.ToUpper(first)) + opening.Text[width:]
		}
		return joinedRuns("", joinedRuns(" ", parts...), runs("."))
	}
	paragraph := func() *Node {
		sentences := make([][]*Node, 2+rng.IntN(4))
		for index := range sentences {
			sentences[index] = sentence()
		}
		return synthParagraph(joinedRuns(" ", sentences...)...)
	}
	item := func(children ...*Node) *Node {
		return listItem(false, append([]*Node{synthParagraph(sentence()...)}, children...)...)
	}
	list := func(nested func() bool, most int) *Node {
		drawn := bulletList(false)
		for range 2 + rng.IntN(4) {
			parent := item()
			if nested() {
				below := bulletList(false)
				for range 1 + rng.IntN(most) {
					below.Children = append(below.Children, item())
				}
				parent.Children = append(parent.Children, below)
			}
			drawn.Children = append(drawn.Children, parent)
		}
		return drawn
	}
	bullets := func() *Node { return list(func() bool { return rng.IntN(3) == 0 }, 3) }
	ordered := func() *Node {
		drawn := &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}}
		for range 2 + rng.IntN(4) {
			parent := item()
			if rng.IntN(4) == 0 {
				parent.Children = append(parent.Children, bulletList(false, item()))
			}
			drawn.Children = append(drawn.Children, parent)
		}
		return drawn
	}
	rows := func() *Node {
		drawn := [][][]*Node{{runs("Name"), runs("Value"), runs("Note")}}
		for range 2 + rng.IntN(4) {
			drawn = append(drawn, [][]*Node{runs(word()), runs(strconv.Itoa(rng.IntN(1000))), joinedRuns("", runs(words(2+rng.IntN(4))+" "), runs(word(), codeMark()))})
		}
		return tableOfRuns(drawn...)
	}

	doc := synthDoc()
	add := func(block *Node) { doc.Children = append(doc.Children, block) }
	for section := 1; section <= sections; section++ {
		add(heading(2, fmt.Sprintf("Section %d", section)))
		for range 1 + rng.IntN(3) {
			add(paragraph())
		}
		if rng.IntN(2) == 0 {
			add(bullets())
		}
		if rng.IntN(3) == 0 {
			add(ordered())
		}
		for subsection := 1; subsection <= 1+rng.IntN(2); subsection++ {
			add(heading(3, fmt.Sprintf("Subsection %d.%d", section, subsection)))
			add(paragraph())
			switch rng.IntN(3) {
			case 0:
				add(rows())
			case 1:
				add(codeBlock("go", fmt.Sprintf("func section%d(reader string) string {\\n\\t// %s\\n\\treturn reader + %q\\n}", section, words(4), words(3))))
			}
			add(paragraph())
		}
	}
	EnsureBlockIDs(doc)
	return doc
}
'''
# simplify: inline the one list closure
i=new.index('	list := func(nested'); j=new.index('	ordered := func()')
new=new[:i]+'''	bullets := func() *Node {
		drawn := bulletList(false)
		for range 2 + rng.IntN(4) {
			parent := item()
			if rng.IntN(3) == 0 {
				below := bulletList(false)
				for range 1 + rng.IntN(3) {
					below.Children = append(below.Children, item())
				}
				parent.Children = append(parent.Children, below)
			}
			drawn.Children = append(drawn.Children, parent)
		}
		return drawn
	}
'''+new[j:]
new=new.replace('''	item := func(children ...*Node) *Node {
		return listItem(false, append([]*Node{synthParagraph(sentence()...)}, children...)...)
	}
''','''	item := func() *Node { return listItem(false, synthParagraph(sentence()...)) }
''')
s=s[:a]+new+s[b:]
open(P+F,'w').write(s)
ed(F,('''	name  string
	bytes int
	seed  int64
}{
	{name: "150KB", bytes: 150_000, seed: 1},
	{name: "400KB", bytes: 400_000, seed: 2},
''','''	name     string
	sections int
	seed     int64
}{
	{name: "150KB", sections: 60, seed: 1},
	{name: "400KB", sections: 147, seed: 2},
'''),
('''func parseRealSize(t testing.TB, bytes int, seed int64) *Node {
	t.Helper()
	doc := recorded(t, realSizeMarkdown(bytes, seed))
	return doc
}

''',''),
('parseRealSize(t, size.bytes, size.seed)','realSizeDocument(size.sections, size.seed)'))
imp(F,'strconv')
for f in ('find_marks_bench_test.go','valid_methods_bench_test.go'):
    ed(f,('parseRealSize(b, size.bytes, size.seed)','realSizeDocument(size.sections, size.seed)'))
ed('reanchor_test.go',('func checkReanchorReuse(t *testing.T, name, markdown string, count int, seed int64) reanchorStats {\n	t.Helper()\n	marked := recorded(t, markdown)\n','func checkReanchorReuse(t *testing.T, name string, marked *Node, count int, seed int64) reanchorStats {\n	t.Helper()\n	target := cloneNode(marked)\n'),
('	target := recorded(t, markdown)\n',''),
('document.name, count), document.markdown, count, int64(count))','document.name, count), recorded(t, document.markdown), count, int64(count))'),
('size.name, realSizeMarkdown(size.bytes, size.seed), 47','size.name, realSizeDocument(size.sections, size.seed), 47'))
ed('ytext_ranges_test.go',('''		name     string
		markdown string
		realSize bool
''','''		name     string
		tree     func() *Node
		realSize bool
'''),
('document{name: corpus.name, markdown: corpus.markdown}','document{name: corpus.name, tree: func() *Node { return recorded(t, corpus.markdown) }}'),
('document{name: size.name, markdown: realSizeMarkdown(size.bytes, size.seed), realSize: true}','document{name: size.name, tree: func() *Node { return realSizeDocument(size.sections, size.seed) }, realSize: true}'),
('				tree := recorded(t, document.markdown)\n','				tree := document.tree()\n'))
# walk
F='walk_test.go'
s=open(P+F).read()
moved=''
for n in ('walkSentence','walkParagraph','walkNestedList','walkQuotedOrderedList','generatedMarkdown'):
    a=s.index(f'func {n}('); b=s.index('\n}\n',a)+3
    moved+=s[a:b]+'\n'; s=s[:a]+('@@' if n=='walkSentence' else '')+s[b:].lstrip('\n')
s=s.replace('@@','''func walkSentence(r *rand.Rand) []*Node {
	words := make([][]*Node, 8+r.IntN(12))
	for index := range words {
		word := walkWords[r.IntN(len(walkWords))]
		switch r.IntN(24) {
		case 0:
			words[index] = runs(word, strongMark())
		case 1:
			words[index] = runs(word, emphasisMark("_"))
		case 2:
			words[index] = runs(word, codeMark())
		case 3:
			words[index] = runs(word, Mark{Type: "strike_through"})
		case 4:
			words[index] = runs(word, linkMark(fmt.Sprintf("https://example.com/w%d", r.IntN(1000)), Null[string]()))
		default:
			words[index] = runs(word)
		}
	}
	return joinedRuns("", joinedRuns(" ", words...), runs("."))
}

func walkParagraph(r *rand.Rand) *Node {
	sentences := make([][]*Node, 3+r.IntN(3))
	for index := range sentences {
		sentences[index] = walkSentence(r)
	}
	return synthParagraph(joinedRuns(" ", sentences...)...)
}

func walkNestedList(r *rand.Rand, depth int, list func(items ...*Node) *Node) *Node {
	first := listItem(false, synthParagraph(walkSentence(r)...))
	if depth > 1 {
		first.Children = append(first.Children, walkNestedList(r, depth-1, list))
	}
	return list(first, listItem(false, synthParagraph(walkSentence(r)...)))
}

const walkSections = 57

func walkDocument() *Node {
	r := rand.New(rand.NewPCG(641, 2026))
	bullets := func(items ...*Node) *Node { return bulletList(false, items...) }
	ordered := func(items ...*Node) *Node {
		return &Node{Type: "ordered_list", Attrs: Attrs{Core: OrderedListAttrs{Order: Some(1.0), Spread: Some(false)}}, Children: items}
	}
	word := func() []*Node { return runs(walkWords[r.IntN(len(walkWords))]) }
	doc := synthDoc()
	for section := range walkSections {
		title := heading(2, "")
		title.Children = joinedRuns("", runs(fmt.Sprintf("Section %d ", section)), walkSentence(r))
		doc.Children = append(doc.Children, title, walkParagraph(r), walkParagraph(r), walkParagraph(r),
			walkNestedList(r, 6, bullets), walkParagraph(r), blockquote(walkNestedList(r, 5, ordered)))
		rows := [][][]*Node{{runs("Column"), runs("Owner"), runs("State"), runs("Note")}}
		for range 6 {
			rows = append(rows, [][]*Node{word(), word(), word(), walkSentence(r)})
		}
		note := BlockValues{"kind": "note", "title": fmt.Sprintf("Section %d", section)}
		doc.Children = append(doc.Children, tableOfRuns(rows...), walkParagraph(r),
			drawnTyped("callout", fmt.Sprintf("walk-callout-%d", section), note, synthParagraph(walkSentence(r)...), walkNestedList(r, 2, bullets)), rule())
	}
	EnsureBlockIDs(doc)
	return doc
}

''')
open(P+F,'w').write(s)
ed(F,('''	markdown := generatedMarkdown()
	if len(markdown) < 400_000 {
		t.Fatalf("generated markdown is %d bytes, want at least 400,000", len(markdown))
	}
	generated := recorded(t, lineending.ToLF(markdown))
''','''	generated := walkDocument()
'''),
('t.Logf("generated document: %d bytes of markdown, %d nodes, %d levels deep", len(markdown), nodes, depth)','t.Logf("generated document: %d nodes, %d levels deep", nodes, depth)'),
('''	generated, err := Parse(lineending.ToLF(generatedMarkdown()))
	if err != nil {
		b.Fatal(err)
	}
''','''	generated := walkDocument()
'''))
s=open(P+F).read()
for m in re.findall(r'"([^"]*lineending)"',s):
    if 'lineending.' not in s.replace(m,''): unimp(F,m)
if 'strings.' not in s: unimp(F,'strings')
# tokens
F='token_stream_test.go'
ed(F,('''	var source strings.Builder
	for source.Len() < 1<<20 {
		source.WriteString(strings.Repeat("A paragraph of some words, as people write them. ", 20) + "End.\\n\\n")
	}
	tree := validOf(t, recorded(t, source.String()))
''','''	doc, size := synthDoc(), 0
	for size < 1<<20 {
		text := strings.Repeat("A paragraph of some words, as people write them. ", 20) + "End."
		doc.Children, size = append(doc.Children, paragraph(text)), size+len(text)+len("\\n\\n")
	}
	EnsureBlockIDs(doc)
	tree := validOf(t, doc)
'''),('source.Len(), allocated, most)','size, allocated, most)'))
F='unchanged_elements_hooks_test.go'
setfunc(F,'tableOf','''func tableOf(rows, columns int) *Node {
	drawn := make([][][]*Node, 1+rows)
	for column := range columns {
		drawn[0] = append(drawn[0], runs("head"))
		for row := range rows {
			drawn[1+row] = append(drawn[1+row], joinedRuns(" ", runs(fmt.Sprintf("r%dc%d", row, column)), runs("bold", strongMark()), runs("code", codeMark())))
		}
	}
	tree := synthDoc(paragraph("Intro."), tableOfRuns(drawn...), paragraph("After."))
	EnsureBlockIDs(tree)
	return tree
}
''')
ed(F,('tableOf(t, rows, columns)','tableOf(rows, columns)'),
('			tree := recorded(t, "Intro.\\n\\n"+strings.Repeat("- an item\\n", items)+"\\nAfter.\\n")\n','''			list := bulletList(false)
			for range items {
				list.Children = append(list.Children, listItem(false, paragraph("an item")))
			}
			tree := synthDoc(paragraph("Intro."), list, paragraph("After."))
			EnsureBlockIDs(tree)
'''))
s=open(P+F).read()
if 'strings.' not in s: unimp(F,'strings')
# companions
old=old.replace('func realSizeMarkdown(','func realSizeMarkdown(')
moved=moved.replace('func walkSentence(','func walkSentenceMarkdown(').replace('walkSentence(r)','walkSentenceMarkdown(r)').replace('func walkParagraph(','func walkParagraphMarkdown(').replace('walkParagraph(&b, r)','walkParagraphMarkdown(&b, r)').replace('func walkNestedList(','func walkNestedListMarkdown(').replace('walkNestedList(&b','walkNestedListMarkdown(&b').replace('walkNestedList(b','walkNestedListMarkdown(b')
moved=moved.replace('func generatedMarkdown','func walkMarkdown')
s=open(P+B).read().rstrip()+'\n\n'+r'''func TestTheLargeDrawnDocumentsAreTheReadersBlocks(t *testing.T) {
	t.Parallel()
	for _, size := range realSizeDocuments {
		kilobytes, err := strconv.Atoi(strings.TrimSuffix(size.name, "KB"))
		if err != nil {
			t.Fatal(err)
		}
		requireReadDocument(t, size.name, realSizeDocument(size.sections, size.seed), realSizeMarkdown(1_000*kilobytes, size.seed))
	}
	requireReadDocument(t, "the document of the walks", walkDocument(), walkMarkdown())
	words := trialWords(rand.New(rand.NewPCG(1, commentTrialStream)), 2_000)
	written, err := Render(synthDoc(trialSentence(words)))
	if err != nil {
		t.Fatal(err)
	}
	requireReadDocument(t, "a sentence of the comment trials", synthDoc(trialSentence(words)), written)
}

func requireReadDocument(t *testing.T, what string, got *Node, markdown string) {
	t.Helper()
	want, err := Parse(markdown)
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if len(got.Children) != len(want.Children) {
		t.Errorf("%s holds %d blocks, and the reader reads %d", what, len(got.Children), len(want.Children))
		return
	}
	for at, block := range got.Children {
		if !block.Equal(want.Children[at]) {
			t.Errorf("%s: block %d is\n%s\nand the reader's is\n%s", what, at, described(block), described(want.Children[at]))
			return
		}
	}
}

'''+old+'\n'+moved.rstrip()+'\n'
open(P+B,'w').write(s)
imp(B,'strconv','unicode','unicode/utf8')
# attribute encodings
F='attribute_encodings_test.go'
ed(F,('''			case "corpus":
				tree, err := parseAttributeMarkdown(string(data), "b")
				if err != nil {
					got["refusal"] = err.Error()
				} else {
					recordAttributeTree(t, got, "", tree)
				}
			case "corpus-display":
				for _, mode := range []struct {
					name string
					mode DisplayMode
				}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
					tree := ReadForDisplay(string(data), mode.mode)
					got[mode.name+".display_json"] = attributeJSON(t, tree.toDisplayJSON())
					recordAttributeTree(t, got, mode.name+".", tree)
				}
''','''			case "corpus", "corpus-display":
				if attributeMarkdown.reads == nil || !attributeMarkdown.reads(t, got, input.Source, string(data)) {
					recordAttributeTree(t, got, "", recordedWithIDs(t, string(data), counterBlockIDs()))
				}
'''),
('''		t.Run(input.Source+"/"+filepath.Base(input.Name), func(t *testing.T) {
			var data []byte
''','''		if attributeMarkdown.reads == nil && (input.Source == "corpus-display" || input.Fields["refusal"] != "") {
			continue
		}
		t.Run(input.Source+"/"+filepath.Base(input.Name), func(t *testing.T) {
			var data []byte
'''),
('''				actual, ok := got[field]
				if !ok {
''','''				actual, ok := got[field]
				if attributeMarkdown.writes == nil && strings.Contains(field, "markdown") {
					continue
				}
				if !ok {
'''),
('''	markdown, _, _, err := RenderWithLayout(tree)
	if err != nil {
		if prefix == "" {
			t.Fatalf("render markdown: %v", err)
		}
		fields[prefix+"markdown_error"] = err.Error()
	} else {
		fields[prefix+"markdown"] = markdown
	}
}
''','''	if attributeMarkdown.writes != nil {
		attributeMarkdown.writes(t, fields, prefix, tree)
	}
}

var attributeMarkdown struct {
	reads  func(t *testing.T, fields map[string]string, source, markdown string) bool
	writes func(t *testing.T, fields map[string]string, prefix string, tree *Node)
}
'''))
s=open(P+F).read(); a=s.index('func parseAttributeMarkdown('); b=s.index('\n}\n',a)+4; s=s[:a]+s[b:]; open(P+F,'w').write(s)
open(P+'attribute_encodings_markdown_test.go','w').write('''package pmdoc

import (
	"testing"
)

func init() {
	attributeMarkdown.reads, attributeMarkdown.writes = readAttributeRow, writeAttributeMarkdown
}

func readAttributeRow(t *testing.T, fields map[string]string, source, markdown string) bool {
	t.Helper()
	if source == "corpus" {
		_, err := ParseWithBlockIDs(markdown, counterBlockIDs())
		if err != nil {
			fields["refusal"] = err.Error()
		}
		return err != nil
	}
	for _, mode := range []struct {
		name string
		mode DisplayMode
	}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
		tree := ReadForDisplay(markdown, mode.mode)
		fields[mode.name+".display_json"] = attributeJSON(t, tree.toDisplayJSON())
		recordAttributeTree(t, fields, mode.name+".", tree)
	}
	return true
}

func writeAttributeMarkdown(t *testing.T, fields map[string]string, prefix string, tree *Node) {
	t.Helper()
	markdown, _, _, err := RenderWithLayout(tree)
	switch {
	case err == nil:
		fields[prefix+"markdown"] = markdown
	case prefix == "":
		t.Fatalf("render markdown: %v", err)
	default:
		fields[prefix+"markdown_error"] = err.Error()
	}
}
''')
