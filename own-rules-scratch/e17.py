import sys,re; sys.path.insert(0,'/legion/scratch/tmp/own-rules')
from ed import *
F='readings_shortcut_test.go'
s=open(P+F).read()
def r(old,new,n=1):
    global s
    c=s.count(old)
    if c!=n: print(F,c,n,repr(old[:110])); return
    s=s.replace(old,new)
# shapes table
a=s.index('	shapes := []alignSample{\n'); b=s.index('	for _, count := range []int{2, 3, 8, 32} {',a)
seg=s[a:b]; out=[]
for entry in re.split(r'(?m)^(?=\t\t\{\n)',seg):
    if entry.startswith('\t\t{\n') and 'shortcut' not in entry:
        entry=entry.replace('\t\t{\n','\t\trecordedSample(t,\n',1); i=entry.rindex('\t\t},\n'); entry=entry[:i]+'\t\t),\n'+entry[i+5:]
    out.append(entry)
s=s[:a]+''.join(out)+s[b:]
r('shortcutLines(8, shortcutText("a")), strings.TrimPrefix(shortcutLines(8, shortcutSplit(4, "b", "a")), "Kept.\\n\\n") + "Kept.\\n",','shortcutLines(8, shortcutText("a")), synthDoc(append(shortcutCopies(8, shortcutSplit(4, "b", "a")), paragraph("Kept."))...),')
r('shortcutLines(8, shortcutSplit(4, "b", "a")) + "Kept.\\n",','shortcutThen(shortcutLines(8, shortcutSplit(4, "b", "a")), 9, "Kept."),')
r('strings.TrimPrefix(shortcutRows(6, shortcutText("Status: done")), "Row 0\\n\\nStatus: done\\n\\n") + "Row 0\\n\\nStatus: done\\n",','shortcutThen(synthDoc(shortcutRows(6, shortcutText("Status: done")).Children[2:]...), 10, "Row 0", "Status: done"),')
r('strings.Replace(shortcutRows(6, shortcutText("Status: done")), "Row 1\\n\\n", "Row 1\\n\\nStatus: done\\n\\n", 1),','shortcutThen(shortcutRows(6, shortcutText("Status: done")), 3, "Status: done"),')
r('func shortcutText(text string)','''func shortcutThen(doc *Node, at int, texts ...string) *Node {
	doc.Children = slices.Insert(doc.Children, at, shortcutCopies(len(texts), func(index int) string { return texts[index] })...)
	return doc
}

func shortcutText(text string)''')
# everyday
r('''	name, live, upload string
	place              func(path string) string
	keepsEvery         bool
''','''	alignSample
	place      func(path string) string
	keepsEvery bool
''')
a=s.index('	join := func(blocks ...[]string) string'); b=s.index('	samePlace := func(path string) string',a)
s=s[:a]+'''	join := func(blocks ...[]*Node) *Node { return synthDoc(slices.Concat(blocks...)...) }
	lines := func(texts ...string) []*Node { return shortcutThen(synthDoc(), 0, texts...).Children }
	copies := func() []*Node { return shortcutCopies(count, shortcutText(everydayCopy)) }
	headings := func(filled int) *Node {
		var blocks []*Node
		for index := range count {
			text := everydayCopy
			if index == filled {
				text = "We chose the second option."
			}
			blocks = append(blocks, heading(2, fmt.Sprintf("Part %d", index)), paragraph(text))
		}
		return synthDoc(blocks...)
	}
	items := func(texts ...string) *Node {
		list := bulletList(false)
		for _, text := range texts {
			list.Children = append(list.Children, listItem(false, paragraph(text)))
		}
		return list
	}
	listed := func() []*Node { return append(lines("Other text."), items(everydayCopy)) }
	itemCopies := slices.Repeat([]string{everydayCopy}, count)
'''+s[b:]
a=s.index('	return []everydayEdit{\n'); b=s.index('\n}\n',a)
s=s[:a]+'''	return []everydayEdit{
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d copies, other text and a list holding one more copy, a paragraph inserted first", count),
				live: join(copies(), listed()), upload: join(lines("Inserted."), copies(), listed()),
			},
			place: everydayShift(0), keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d copies, the paragraphs before and after them edited", count),
				live: join(lines("First one."), copies(), lines("Last one.")), upload: join(lines("First one, edited."), copies(), lines("Last one, edited.")),
			},
			place: samePlace, keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d headings with a copy under each, one copy filled in", count),
				live: headings(-1), upload: headings(count / 2),
			},
			place: samePlace, keepsEvery: true,
		},
		{
			alignSample: alignSample{
				name: fmt.Sprintf("%d list items of copies, an item inserted first", count),
				live: synthDoc(items(itemCopies...)), upload: synthDoc(items(append([]string{"Inserted."}, itemCopies...)...)),
			},
			place: everydayShift(1),
		},
	}'''+s[b:]
r('			shapes = append(shapes, alignSample{edit.name, edit.live, edit.upload})\n','			shapes = append(shapes, edit.alignSample)\n')
r('''			_, _, live, _ := liveMarkdown(t, edit.live)
			parsed, aligned, _, err := ParseWritten(edit.upload, live)
			if err != nil {
				t.Fatalf("ParseWritten: %v", err)
			}
			uploaded := asUploadedCopy(parsed)
''','''			EnsureBlockIDs(edit.live)
			_, _, live := writeLiveDocument(t, edit.live)
			aligned := matched(t, edit.upload, live, alignBudget)
			EnsureBlockIDs(edit.upload)
			uploaded := asUploadedCopy(edit.upload)
''')
r("the parse's stand-ins in the uploaded copy","the match's stand-ins in the uploaded copy")
r('''	s := alignSample{
		"a changed paragraph and quote, then a changed list",
''','''	s := recordedSample(t,
		"a changed paragraph and quote, then a changed list",
''')
r('- Q1\\n- Q2\\n- Q3\\n- Q4\\n\\nKept3\\n",\n	}\n','- Q1\\n- Q2\\n- Q3\\n- Q4\\n\\nKept3\\n",\n	)\n')
r('shortcutLines(2, shortcutText("a")), "Kept.\\n\\na\\n\\nb\\n"},','shortcutLines(2, shortcutText("a")), recordedWithoutIDs(t, "Kept.\\n\\na\\n\\nb\\n")},')
r('''			alignSample{"a unique line between unique neighbours does not stand in where an edit past a neighbour reads as well",
				"x1\\n\\nx2\\n\\nu1\\n\\nOld\\n\\nu2\\n", "u1\\n\\nNew\\n\\nu2\\n\\nx1\\n\\nx2\\n\\nOther\\n"},''','''			recordedSample(t, "a unique line between unique neighbours does not stand in where an edit past a neighbour reads as well",
				"x1\\n\\nx2\\n\\nu1\\n\\nOld\\n\\nu2\\n", "u1\\n\\nNew\\n\\nu2\\n\\nx1\\n\\nx2\\n\\nOther\\n"),''')
open(P+F,'w').write(s)
# rows
F='alignment_rows_test.go'
ed(F,('''	alignRowsRun(t, func(t *testing.T, row alignRow, live *Node, upload string) map[string]string {
		next, err := ParseForWrite(upload, live)
		if err != nil {
			t.Fatalf("ParseForWrite: %v", err)
		}
''','''	alignRowsRun(t, func(t *testing.T, _ alignRow, live, next *Node) map[string]string {
		matched(t, next, live, alignBudget)
		EnsureBlockIDs(next)
'''),
('''func alignRowsAtBudget(t *testing.T, live *Node, markdown string, budget int) (*Node, map[string]string, map[*Node]*Node, *alignRef) {
	t.Helper()
	unstamped, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	written := writtenBlockIDs(unstamped)
	ref := newAlignRef(StripAnchorMarks(live), unstamped, written)
	parsed, err := parseUnstamped(markdown, NewWriteBudget())
	if err != nil {
		t.Fatalf("parse the upload: %v", err)
	}
	aligned, err := carryBlockIDsWithin(parsed, live, written, budget)
	if err != nil {
		t.Fatalf("carry the ids: %v", err)
	}
	EnsureBlockIDs(parsed)
	stands, err := aligned.In(live, parsed)
	if err != nil {
		t.Fatalf("the carry's stand-ins: %v", err)
	}
	return parsed, written, stands, ref
''','''func alignRowsAtBudget(t *testing.T, live *Node, markdown string, budget int) (*Node, map[string]string, map[*Node]*Node, *alignRef) {
	t.Helper()
	unstamped, next := recordedWithoutIDs(t, markdown), recordedWithoutIDs(t, markdown)
	written := writtenBlockIDs(unstamped)
	ref := newAlignRef(StripAnchorMarks(live), unstamped, written)
	aligned := matched(t, next, live, budget)
	EnsureBlockIDs(next)
	stands, err := aligned.In(live, next)
	if err != nil {
		t.Fatalf("the match's stand-ins: %v", err)
	}
	return next, written, stands, ref
'''),
('''func alignRowUpload(upload string, liveIDs map[string]string) string {
	for path, id := range liveIDs {
		upload = strings.ReplaceAll(upload, "<<id "+path+">>", id)
	}
	return upload
}
''','''const alignRowLiveID = "id-of-live-"

func alignRowUpload(t *testing.T, markdown string, liveIDs map[string]string) *Node {
	t.Helper()
	upload := recordedWithoutIDs(t, markdown)
	for block := range blockPaths(upload) {
		if path, named := strings.CutPrefix(block.ID(), alignRowLiveID); named {
			block.SetID(liveIDs[path])
		}
	}
	return upload
}
'''),
('func alignRowsRun(t *testing.T, upload func(t *testing.T, row alignRow, live *Node, markdown string) map[string]string) {','func alignRowsRun(t *testing.T, upload func(t *testing.T, row alignRow, live, next *Node) map[string]string) {'),
('''					markdown := alignRowUpload(row.upload, liveIDs)
					ids := upload(t, row, live, markdown)
''','''					ids := upload(t, row, live, alignRowUpload(t, row.upload, liveIDs))
'''),
('ids by path: %v", row.live, markdown, ids)','ids by path: %v", row.live, row.upload, ids)'),
('alignRowCallout("<<id 0>>"','alignRowCallout(alignRowLiveID+"0"'),
)
ed('alignment_rows_hooks_test.go',('''	next, err := parseUnstamped(alignRowsAcrossRulesUpload, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
''','''	next := recordedWithoutIDs(t, alignRowsAcrossRulesUpload)
'''),('''	next, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
''','''	next := recordedWithoutIDs(t, uploadText)
'''))
F='carry_block_ids_hooks_test.go'
ed(F,('''			live, err := Parse(test.live)
			if err != nil {
				t.Fatalf("parse the live document: %v", err)
			}
''','''			live := recorded(t, test.live)
'''),('''			unstamped, err := parseUnstamped(test.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse the upload: %v", err)
			}
			compared := asReadBack(live)
			comparedNext := asReadBack(unstamped)
''','''			unstamped := recordedWithoutIDs(t, test.upload)
			compared, comparedNext := StripAnchorMarks(live), StripAnchorMarks(unstamped)
'''),
('''		var liveText, nextText strings.Builder
		liveText.WriteString("Same words.\\n\\nSame words.\\n\\n")
		nextText.WriteString("Same words.\\n\\nMoved words.\\n\\nSame words.\\n\\n")
		for at := range moved {
			fmt.Fprintf(&liveText, "Unique words %d.\\n\\n", at)
			fmt.Fprintf(&nextText, "Unique words %d.\\n\\n", at)
		}
		liveText.WriteString("Moved words.\\n\\nSame words.\\n\\nSame words.\\n")
		nextText.WriteString("Same words.\\n\\nSame words.\\n")
		live, err := Parse(liveText.String())
		if err != nil {
			t.Fatal(err)
		}
		next, err := parseUnstamped(nextText.String(), NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
''','''		same, past := paragraph("Same words."), paragraph("Moved words.")
		live, next := synthDoc(same, same), synthDoc(same, past, same)
		for at := range moved {
			unique := paragraph(fmt.Sprintf("Unique words %d.", at))
			live.Children, next.Children = append(live.Children, unique), append(next.Children, unique)
		}
		live, next = cloneNode(synthDoc(append(live.Children, past, same, same)...)), cloneNode(synthDoc(append(next.Children, same, same)...))
		EnsureBlockIDs(live)
'''))
unimp(F,'strings')
ed('carry_fallback_test.go',('''			live, err := Parse(row.live)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(live)
''','''			live := recorded(t, row.live)
'''),('''			next, err := parseUnstamped(row.upload, NewWriteBudget())
			if err != nil {
				t.Fatal(err)
			}
			aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), 0)
			if err != nil {
				t.Fatal(err)
			}
			EnsureBlockIDs(next)
''','''			next := recordedWithoutIDs(t, row.upload)
			aligned := matched(t, next, live, 0)
			EnsureBlockIDs(next)
'''))
ed('alignment_oracle_bounds_test.go',('''				live, err := Parse(row.live)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(live)
''','''				live := recorded(t, row.live)
'''),('''				next, err := parseUnstamped(row.upload, NewWriteBudget())
				if err != nil {
					t.Fatal(err)
				}
				aligned, err := carryBlockIDsWithin(next, live, writtenBlockIDs(next), budget)
				if err != nil {
					t.Fatal(err)
				}
				EnsureBlockIDs(next)
''','''				next := recordedWithoutIDs(t, row.upload)
				aligned := matched(t, next, live, budget)
				EnsureBlockIDs(next)
'''),('oracleStands(row.live, row.upload, paths, asked, exempt)','oracleStands(recordedWithoutIDs(t, row.live), recordedWithoutIDs(t, row.upload), paths, asked, exempt)',2))
ed('alignment_fallback_oracle_test.go',('''			live, err := parseUnstamped(test.live, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse live fixture: %v", err)
			}
			next, err := parseUnstamped(test.upload, NewWriteBudget())
			if err != nil {
				t.Fatalf("parse uploaded fixture: %v", err)
			}
''','''			live, next := recordedWithoutIDs(t, test.live), recordedWithoutIDs(t, test.upload)
'''),('''	_, err := carryBlockIDsWithin(next, live, written, 0)
	if err != nil {
		t.Fatal(err)
	}
''','''	matched(t, next, live, 0)
'''))
ed('reading_meter_test.go',('''	parse := func(text string) *Node {
		tree, err := parseUnstamped(text, NewWriteBudget())
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	live, next := parse(liveText), parse(uploadText)
''','''	live, next := recordedWithoutIDs(t, liveText), recordedWithoutIDs(t, uploadText)
'''))
ed('reading_moves_order_test.go',('''	next, err := parseUnstamped(uploadText, NewWriteBudget())
	if err != nil {
		t.Fatal(err)
	}
''','''	next := recordedWithoutIDs(t, uploadText)
'''))
