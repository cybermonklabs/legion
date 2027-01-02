import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='reading_id_choice_test.go'
s=open(P+F).read()
s=s.replace('chosen.match, test.live, test.upload)','chosen.match, described(test.live), described(test.upload))').replace('input.rank(chosen), test.live, test.upload)','input.rank(chosen), described(test.live), described(test.upload))').replace('len(got.undecided), test.live, test.upload)','len(got.undecided), described(test.live), described(test.upload))')
s=s.replace('\\nlive: %q\\nupload: %q"','\\nlive:\\n%s\\nupload:\\n%s"')
open(P+F,'w').write(s)
# cost
F='alignment_cost_test.go'
s=open(P+F).read()
a=s.index('	var table strings.Builder\n'); b=s.index('	for _, shape := range []struct {\n		name         string',a)
s=s[:a]+'''	type part func() []*Node
	repeated := func(count int, block func(int) *Node, inserted string) part {
		return func() []*Node {
			var blocks []*Node
			for index := range count {
				if index == count/2 && inserted != "" {
					blocks = append(blocks, paragraph(inserted))
				}
				blocks = append(blocks, block(index))
			}
			return blocks
		}
	}
	copies := func(count int, text string) part {
		return repeated(count, func(int) *Node { return paragraph(text) }, "")
	}
	one := func(text string) part { return copies(1, text) }
	document := func(parts ...part) func() *Node {
		return func() *Node {
			doc := synthDoc()
			for _, blocks := range parts {
				doc.Children = append(doc.Children, blocks()...)
			}
			return doc
		}
	}
	text := func(markdown string) func() *Node { return func() *Node { return recordedWithoutIDs(t, markdown) } }
	namedRows := document(func() []*Node {
		rows := [][]string{{"Name", "Value"}}
		for row := range 2_000 {
			rows = append(rows, []string{fmt.Sprintf("row %d", row), fmt.Sprintf("value %d", row)})
		}
		return []*Node{table(rows...)}
	})
	paragraphs := func(first, last string) func() *Node {
		return document(one(first), copies(6_000, "Same paragraph."), one(last))
	}
	code := func(index int) *Node { return codeBlock(fmt.Sprintf("lang%d", index), "same()") }
	callout := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph("One body."))
	}
	texts := func(count int) func(int) *Node {
		return func(index int) *Node {
			return paragraph(fmt.Sprintf("P paragraph %d with words of its own.", index%count))
		}
	}
	reversed := func(count int, block func(int) *Node) func(int) *Node {
		return func(index int) *Node { return block(count - 1 - index) }
	}
	same := func(int) *Node { return paragraph("Same paragraph.") }
	colliding := fnvCollidingTexts(t, 256)
	keptTable := func(int) *Node { return table([]string{"A", "B"}, []string{"0", "0"}) }
	editedTable := func(int) *Node { return table([]string{"A", "B"}, []string{"0", "1"}) }
	collision := func(index int) *Node { return paragraph(colliding[index]) }
	short := func(index int) string { return fmt.Sprintf("Short-%05d.", index) }
	shortParagraph := func(index int) *Node { return paragraph(short(index)) }
	tbd := func(index int) string {
		if index%10 == 9 {
			return "TBD."
		}
		return short(index)
	}
	halfReversed := firstHalfReversed(mostShortParagraphs, tbd, "TBD.")
	byIndex := func(at int) float64 { return float64(at) }
	quotedY := func() *Node { return blockquote(paragraph("Y")) }
	descentUpload := func() []*Node {
		blocks := []*Node{quotedY(), paragraph("B"), paragraph("A")}
		for range 5_000 {
			blocks = append(blocks, quotedY(), rule())
		}
		return blocks
	}
	sharedFirst := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph("X"), paragraph(fmt.Sprintf("A%d", index)))
	}
	sharedLast := func(index int) *Node {
		return drawnTyped("callout", fmt.Sprintf("c%d", index), nil, paragraph(fmt.Sprintf("A%d", index)), paragraph("X"))
	}
	items := func(count int, text string) part {
		return func() []*Node {
			list := bulletList(false)
			for range count {
				list.Children = append(list.Children, listItem(false, paragraph(text)))
			}
			return []*Node{list}
		}
	}
	rows := func(count int, text string) part {
		return func() []*Node { return []*Node{table(append([][]string{{"A"}}, slices.Repeat([][]string{{text}}, count)...)...)} }
	}
	eitherOf := func(seed uint64) func(int) *Node {
		random := rand.New(rand.NewPCG(seed, 5))
		return func(int) *Node { return paragraph([]string{"a", "b"}[random.IntN(2)]) }
	}
'''+s[b:]
def r(old,new,n=1):
    global s
    c=s.count(old)
    if c!=n: print(c,n,repr(old[:100])); return
    s=s.replace(old,new)
r('''		name         string
		live, upload string
		liveObjects ''','''		name         string
		live, upload func() *Node
		liveObjects ''')
r('live: table.String(), upload: table.String()}','live: namedRows, upload: namedRows}')
a=s.index('		{name: "a table of 2,000 rows uploaded unchanged"'); b=s.index('	} {\n		t.Run(shape.name',a)
seg=s[a:b]
def q(old,new,n=1):
    global seg
    c=seg.count(old)
    if c!=n: print('seg',c,n,repr(old[:100])); return
    seg=seg.replace(old,new)
q('live: repeated(6_000, code, ""), upload: repeated(6_000, code, "Inserted paragraph."), timed','live: document(repeated(6_000, code, "")), upload: document(repeated(6_000, code, "Inserted paragraph.")), timed')
q('live: repeated(6_000, code, ""), upload: repeated(6_000, func(index int) string {','live: document(repeated(6_000, code, "")), upload: document(repeated(6_000, func(index int) *Node {')
q('''				return code(index)
			}, ""), timed''','''				return code(index)
			}, "")), timed''')
q('live: repeated(4_000, callout, ""), upload: repeated(4_000, callout, "Inserted paragraph.")}','live: document(repeated(4_000, callout, "")), upload: document(repeated(4_000, callout, "Inserted paragraph."))}')
q('live: repeated(6_000, text(6_000), ""), upload: repeated(6_000, reversed(text(6_000)), ""), timed','live: document(repeated(6_000, texts(6_000), "")), upload: document(repeated(6_000, reversed(6_000, texts(6_000)), "")), timed')
q('live: repeated(6_000, text(3_000), ""), upload: repeated(6_000, reversed(text(3_000)), ""), timed','live: document(repeated(6_000, texts(3_000), "")), upload: document(repeated(6_000, reversed(6_000, texts(3_000)), "")), timed')
q('live: repeated(6_000, text(2), ""), upload: repeated(6_000, text(2), text(2)(0)), timed','live: document(repeated(6_000, texts(2), "")), upload: document(repeated(6_000, texts(2), TextContent(texts(2)(0)))), timed')
q('live: repeated(most, short, ""), upload: repeated(most, shortReversed, ""), timed','live: document(repeated(mostShortParagraphs, shortParagraph, "")), upload: document(repeated(mostShortParagraphs, reversed(mostShortParagraphs, shortParagraph), "")), timed')
q('live: repeated(most, tbd, ""), upload: repeated(most, func(index int) string { return halfReversed[index] }, ""), timed','live: document(repeated(mostShortParagraphs, func(index int) *Node { return paragraph(tbd(index)) }, "")), upload: document(repeated(mostShortParagraphs, func(index int) *Node { return paragraph(halfReversed[index]) }, "")), timed')
q('return index >= most/2','return index >= mostShortParagraphs/2')
# static texts
seg=re.sub(r'live: ("Unique words(?:[^"\\]|\\.)*"), upload: ("(?:[^"\\]|\\.)*"),',r'live: text(\1), upload: text(\2),',seg)
q('''			live:   "Alpha unique.\\n\\n" + strings.Repeat(keptTable, 8) + repeated(1_000, text(1_000), "") + "Omega unique.\\n",
			upload: "Omega unique.\\n\\n" + keptTable + strings.Repeat(editedTable, 7) + repeated(1_000, reversed(text(1_000)), "") + "Alpha unique.\\n", timed''',
'''			live:   document(one("Alpha unique."), repeated(8, keptTable, ""), repeated(1_000, texts(1_000), ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(7, editedTable, ""), repeated(1_000, reversed(6_000, texts(1_000)), ""), one("Alpha unique.")), timed''')
q('''			live:   "Alpha unique.\\n\\n" + strings.Repeat(keptTable, 9) + "Omega unique.\\n",
			upload: "Omega unique.\\n\\n" + keptTable + strings.Repeat(editedTable, 8) + "Alpha unique.\\n", timed''',
'''			live:   document(one("Alpha unique."), repeated(9, keptTable, ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(8, editedTable, ""), one("Alpha unique.")), timed''')
q('''			live:   "Alpha unique.\\n\\n" + strings.Repeat(keptTable, 9) + repeated(12_000, text(12_000), "") + "Omega unique.\\n",
			upload: "Omega unique.\\n\\n" + keptTable + strings.Repeat(editedTable, 8) + repeated(12_000, func(index int) string { return text(12_000)(12_000 - 1 - index) }, "") + "Alpha unique.\\n",
''','''			live:   document(one("Alpha unique."), repeated(9, keptTable, ""), repeated(12_000, texts(12_000), ""), one("Omega unique.")),
			upload: document(one("Omega unique."), repeated(1, keptTable, ""), repeated(8, editedTable, ""), repeated(12_000, reversed(12_000, texts(12_000)), ""), one("Alpha unique.")),
''')
q('live: repeated(4_000, same, ""), upload: repeated(4_000, same, ""), liveObjects','live: document(repeated(4_000, same, "")), upload: document(repeated(4_000, same, "")), liveObjects')
q('live: repeated(256, collision, ""), upload: repeated(256, collision, "Inserted paragraph."), timed','live: document(repeated(256, collision, "")), upload: document(repeated(256, collision, "Inserted paragraph.")), timed')
q('live: descent.String(), upload: descentUpload.String(), timed','''live: func() *Node { return synthDoc(paragraph("A"), paragraph("B"), blockquote(blockquote(copies(15_000, "X")()...))) }, upload: document(descentUpload), timed''')
q('live: named.String(), upload: swapped.String(), timed','live: document(repeated(4_000, sharedFirst, "")), upload: document(repeated(4_000, sharedLast, "")), timed')
q('live: copies(4_096, "Old.\\n\\n"), upload: copies(8_192, "New.\\n\\n"), timed','live: document(copies(4_096, "Old.")), upload: document(copies(8_192, "New.")), timed')
q('live: copies(1_600, "Old.\\n\\n"), upload: copies(3_200, "New.\\n\\n")}','live: document(copies(1_600, "Old.")), upload: document(copies(3_200, "New."))}')
q('live: repeated(3_200, eitherOf(1), ""), upload: repeated(9_792, eitherOf(2), ""), some','live: document(repeated(3_200, eitherOf(1), "")), upload: document(repeated(9_792, eitherOf(2), "")), some')
q('live: copies(4_096, "- Old.\\n"), upload: copies(8_192, "- New.\\n"), timed','live: document(items(4_096, "Old.")), upload: document(items(8_192, "New.")), timed')
q('live: rows(4_096, "| Old. |\\n"), upload: rows(8_190, "| New. |\\n"), timed','live: document(rows(4_096, "Old.")), upload: document(rows(8_190, "New.")), timed')
s=s[:a]+seg+s[b:]
r('''			live := alignCostTree(t, shape.live, shape.liveObjects)
			next, err := parseUnstamped(shape.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
''','''			live, next := alignCostTree(t, shape.live(), shape.liveObjects), shape.upload()
''')
r('''	for _, shape := range []struct{ name, live, upload string }{
		{name: "4,096 equal lines''','''	for _, shape := range []alignSample{
		{name: "4,096 equal lines''')
r('''			steps := func(over string, options alignOptions) int {
				live, next := alignSample{shape.name, over, shape.upload}.trees(t)
''','''			steps := func(over *Node, options alignOptions) int {
				live, next := alignSample{shape.name, over, shape.upload}.trees()
''')
r('''	var quoted strings.Builder
	for index := range 10_000 {
		fmt.Fprintf(&quoted, "> Unique paragraph %d.\\n>\\n", index)
	}
''','''	quoted := blockquote()
	for index := range 10_000 {
		quoted.Children = append(quoted.Children, paragraph(fmt.Sprintf("Unique paragraph %d.", index)))
	}
	document := func(same int, before, after []*Node) *Node {
		copies := shortcutCopies(same, shortcutText("Same."))
		return synthDoc(slices.Concat([]*Node{cloneNode(quoted), paragraph("Start unique.")}, before, copies, after, []*Node{paragraph("End unique.")})...)
	}
''')
r('''		same := strings.Repeat("Same.\\n\\n", copies)
		kept := strings.Repeat("Same.\\n\\n", copies/2)
		live := alignCostTree(t, quoted.String()+"\\nStart unique.\\n\\n## Alpha x\\n\\n## Beta y\\n\\n"+same+"End unique.\\n", nil)
		next, err := parseUnstamped(quoted.String()+"\\nStart unique.\\n\\n"+kept+"## Gamma u\\n\\n## Delta v\\n\\nEnd unique.\\n", NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
''','''		live := alignCostTree(t, document(copies, []*Node{heading(2, "Alpha x"), heading(2, "Beta y")}, nil), nil)
		next := document(copies/2, nil, []*Node{heading(2, "Gamma u"), heading(2, "Delta v")})
''')
r('''	var fixed strings.Builder
	for index := range 10_000 {
		fmt.Fprintf(&fixed, "Unique filler %d.\\n\\n", index)
	}
''','''	fixed := shortcutCopies(10_000, func(index int) string { return fmt.Sprintf("Unique filler %d.", index) })
''')
r('''		var beforeText, afterText strings.Builder
		beforeText.WriteString(fixed.String())
		afterText.WriteString(fixed.String())
''','''		beforeEdit, next := synthDoc(slices.Clone(fixed)...), cloneNode(synthDoc(fixed...))
''')
r('''			beforeText.WriteString(alignRowCallout(id, same, same) + "\\n\\n")
			afterText.WriteString(alignRowCallout(id, same, fmt.Sprintf("Edited in part %d.", index)) + "\\n\\n")
		}
		live := alignCostTree(t, beforeText.String(), nil)
		next, err := parseUnstamped(afterText.String(), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
''','''			beforeEdit.Children = append(beforeEdit.Children, drawnTyped("callout", id, nil, paragraph(same), paragraph(same)))
			next.Children = append(next.Children, drawnTyped("callout", id, nil, paragraph(same), paragraph(fmt.Sprintf("Edited in part %d.", index))))
		}
		live := alignCostTree(t, beforeEdit, nil)
''')
a=s.index('func TestAnEditedTableWaitsForTheLooseReadBeforeItStandsIn'); b=s.index('	written := writtenBlockIDs(next)\n',a)
seg=s[a:b]
seg=re.sub(r'live := alignCostTree\(t, ("(?:[^"\\]|\\.)*"), nil\)\n	next, err := parseUnstamped\(("(?:[^"\\]|\\.)*"), NewWriteBudget\(\)\)\n	if err != nil \{\n		t.Fatal\(err\)\n	\}\n',r'live := alignCostTree(t, recordedWithoutIDs(t, \1), nil)\n	next := recordedWithoutIDs(t, \2)\n',seg)
assert 'parseUn' not in seg
s=s[:a]+seg+s[b:]
r('''	equal := strings.Repeat("Same.\\n\\n", 3_000)
	document := func(first, middle, last string) string {
		return first + "\\n\\n" + equal + middle + "\\n\\n" + equal + last + "\\n"
	}
''','''	document := func(first, middle, last string) *Node {
		equal := func() []*Node { return shortcutCopies(3_000, shortcutText("Same.")) }
		return synthDoc(slices.Concat([]*Node{paragraph(first)}, equal(), []*Node{paragraph(middle)}, equal(), []*Node{paragraph(last)})...)
	}
''')
r('''	allocated := func(markdown string) uint64 {
		t.Helper()
		next, err := parseUnstamped(markdown, NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
''','''	allocated := func(next *Node) uint64 {
		t.Helper()
''')
a=s.index('func mostShortParagraphs('); b=s.index('\n}\n',a)+3
open('/legion/scratch/tmp/own-rules/moved-most.go','w').write(s[a:b])
s=s[:a]+'const mostShortParagraphs = MaxDocumentElements / 4\n'+s[b:]
r('''func alignCostTree(t *testing.T, markdown string, object func(int) float64) *Node {
	t.Helper()
	parsed, err := Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	if object == nil {
		return StripAnchorMarks(parsed)
	}
''','''func alignCostTree(t *testing.T, tree *Node, object func(int) float64) *Node {
	t.Helper()
	tree = cloneNode(tree)
	EnsureBlockIDs(tree)
	if object == nil {
		return StripAnchorMarks(tree)
	}
''')
r('	writeUpdate(t, doc, frag, parsed)\n','	writeUpdate(t, doc, frag, tree)\n')
open(P+F,'w').write(s)
# harness
F='readings_harness_test.go'
ed(F,('''type alignSample struct{ name, live, upload string }

func (s alignSample) trees(t *testing.T) (live, next *Node) {
	t.Helper()
	live, err := Parse(s.live)
	if err != nil {
		t.Fatalf("%s: parse live: %v", s.name, err)
	}
	EnsureBlockIDs(live)
	next, err = parseUnstamped(s.upload, NewWriteBudget())
	if err != nil {
		t.Fatalf("%s: parse upload: %v", s.name, err)
	}
	return StripAnchorMarks(live), next
}

func alignSamples() []alignSample {
''','''type alignSample struct {
	name         string
	live, upload *Node
}

func recordedSample(t *testing.T, name, live, upload string) alignSample {
	t.Helper()
	return alignSample{name, recordedWithoutIDs(t, live), recordedWithoutIDs(t, upload)}
}

func (s alignSample) trees() (live, next *Node) {
	live = StripAnchorMarks(s.live)
	EnsureBlockIDs(live)
	return live, cloneNode(s.upload)
}

func alignSamples(t *testing.T) []alignSample {
	t.Helper()
'''),
('alignSample{"ids/" + group.name + "/" + row.name, row.live, row.upload}','recordedSample(t, "ids/"+group.name+"/"+row.name, row.live, row.upload)'),
('alignSample{"alignment stand-ins/" + row.name, row.live, row.upload}','recordedSample(t, "alignment stand-ins/"+row.name, row.live, row.upload)'),
('alignSample{"decided stand-ins/" + row.name, row.live, row.upload}','recordedSample(t, "decided stand-ins/"+row.name, row.live, row.upload)'),
('if live, upload, shaped := oracleDrawnPair(rand.New(rand.NewPCG(seed, 7439))); shaped {','if live, upload, writable := oracleDrawnPair(rand.New(rand.NewPCG(seed, 7439))); writable {'),
('''		drawn := g.cappedDocument()
		tree, err := Parse(drawn)
		if err != nil {
			continue
		}
		edited := cloneNode(tree)
		g.cappedEdit(edited)
		upload, err := Render(edited)
		if err != nil {
			continue
		}
		samples = append(samples, alignSample{fmt.Sprintf("capped draw %d", seed), drawn, alignGenUnnamed.ReplaceAllString(upload, "")})
	}
	return slices.DeleteFunc(samples, func(s alignSample) bool { return strings.Contains(s.upload, "<<id ") })
''','''		drawn := g.cappedDocument()
		edited := cloneNode(drawn)
		g.cappedEdit(edited)
		samples = append(samples, alignSample{fmt.Sprintf("capped draw %d", seed), drawn, uploadedBlocks(edited)})
	}
	return samples
'''))
unimp(F,'strings')
ed('reading_preset_test.go',('range alignSamples() {','range alignSamples(t) {'),('s.trees(t)','s.trees()'))
# shortcuts
F='readings_shortcut_test.go'
s=open(P+F).read()
r('''func certainPlacesAgreeOnTexts(liveText, uploadText string) (failure string, err error) {
	live, err := Parse(liveText)
	if err != nil {
		return "", err
	}
	EnsureBlockIDs(live)
	next, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		return "", err
	}
	failure, _ = certainPlacesAgree(StripAnchorMarks(live), next, writtenBlockIDs(next))
	return failure, nil
}
''','''func certainPlacesAgreeOnTrees(live, next *Node) string {
	live = StripAnchorMarks(live)
	EnsureBlockIDs(live)
	failure, _ := certainPlacesAgree(live, next, writtenBlockIDs(next))
	return failure
}
''')
a=s.index('func shortcutLines('); b=s.index('func shortcutText(',a)
s=s[:a]+'''func shortcutCopies(count int, text func(int) string) []*Node {
	var blocks []*Node
	for at := range count {
		blocks = append(blocks, paragraph(text(at)))
	}
	return blocks
}

func shortcutLines(count int, text func(int) string) *Node {
	return synthDoc(append([]*Node{paragraph("Kept.")}, shortcutCopies(count, text)...)...)
}

func shortcutRows(count int, status func(int) string) *Node {
	rows := synthDoc()
	for row := range count {
		rows.Children = append(rows.Children, paragraph(fmt.Sprintf("Row %d", row)), paragraph(status(row)))
	}
	return rows
}

'''+s[b:]
a=s.index('func shortcutRandomPair('); b=s.index('\n}\n',a)+3
s=s[:a]+'''func shortcutRandomPair(seed uint64) (live, upload *Node) {
	rng := rand.New(rand.NewPCG(seed, 11))
	var blocks []string
	unique := 0
	for range 3 + rng.IntN(7) {
		switch roll := rng.IntN(10); {
		case roll < 4:
			blocks = append(blocks, fmt.Sprintf("U%d", unique))
			unique++
		case roll < 7:
			blocks = append(blocks, "a")
		case roll < 9:
			blocks = append(blocks, "b")
		default:
			blocks = append(blocks, shortcutList)
		}
	}
	next := slices.Clone(blocks)
	for range 1 + rng.IntN(4) {
		at := rng.IntN(len(next))
		switch roll := rng.IntN(6); {
		case roll < 2:
			next[at] = []string{"x", "y", "a", "b"}[rng.IntN(4)]
		case roll < 3 && len(next) > 2:
			next = slices.Delete(next, at, at+1)
		case roll < 4:
			next = slices.Insert(next, at, []string{"x", "a", "b"}[rng.IntN(3)])
		default:
			block := next[at]
			next = slices.Delete(next, at, at+1)
			next = slices.Insert(next, rng.IntN(len(next)+1), block)
		}
	}
	return shortcutDocument(blocks), shortcutDocument(next)
}

const shortcutList = "- a\\n- b"

func shortcutDocument(blocks []string) *Node {
	var drawn []*Node
	for _, text := range blocks {
		if text == shortcutList {
			drawn = append(drawn, bulletListAsRead(false, []*Node{paragraph("a")}, []*Node{paragraph("b")}))
			continue
		}
		drawn = append(drawn, paragraph(text))
	}
	return synthDoc(joinedAsRead(drawn)...)
}
'''+s[b:]
r('samples := alignSamples()\n','samples := alignSamples(t)\n')
r('live, next := samples[at].trees(t)','live, next := samples[at].trees()')
r('''					_, _, _, upload := draw.edit(t)
					for _, text := range []string{draw.markdown, upload} {
						next, err := parseUnstamped(text, NewWriteBudget())
						if err != nil {
							t.Fatalf("seed %d: parse the upload: %v\\n%s", seed, err, text)
						}
						check(t, fmt.Sprintf("seed %d", seed), StripAnchorMarks(draw.live), next)
''','''					_, _, _, upload := draw.edit()
					for _, next := range []*Node{draw.written, upload} {
						check(t, fmt.Sprintf("seed %d", seed), StripAnchorMarks(draw.live), next)
''')
r('row.trees(t)','row.trees()',2); r('s.trees(t)','s.trees()',2)
open(P+F,'w').write(s)
