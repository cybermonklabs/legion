from ed import *
ed('comment_trials_test.go',('return !containsSameMark(letter.marks, mark)','return !slices.ContainsFunc(letter.marks, func(other Mark) bool { return marksEqual([]Mark{other}, []Mark{mark}) })'))
# display
f='display_encode_test.go'
ed(f,('''	doc := ReadForDisplay(markdown, DisplayLatest)
	got, fits, nodes := boundedWithWork(doc, exactBytes)''','''	doc := recordedWithoutIDs(t, markdown)
	got, fits, nodes := boundedWithWork(doc, exactBytes)'''),
('fitting := ReadForDisplay("[a **b** *c* ]("+destination+")", DisplayLatest)','fitting := recordedWithoutIDs(t, "[a **b** *c* ]("+destination+")")'),
('''	doc := ReadForDisplay(markdown, DisplayLatest)
	normal, err''','''	doc := recordedWithoutIDs(t, markdown)
	normal, err'''),
('ReadForDisplay(":::callout{kind=\\"note\\"}\\nBody.\\n:::\\n", DisplayLatest)','recordedWithoutIDs(t, ":::callout{kind=\\"note\\"}\\nBody.\\n:::\\n")'),
('ReadForDisplay("# Title\\n\\n- one\\n- two\\n", DisplayLatest)','recordedWithoutIDs(t, "# Title\\n\\n- one\\n- two\\n")'),
('''	for _, test := range []struct{ markdown, want string }{
		{"![x](i.png)\\n"''','''	for _, test := range imageDisplayWires {
@@		{"![x](i.png)\\n"'''),
('''		for _, mode := range []DisplayMode{DisplayLatest, DisplayVersion} {
			encoded, err := json.Marshal(ReadForDisplay(test.markdown, mode).toDisplayJSON())
			if err != nil {
				t.Fatal(err)
			}
			if string(encoded) != test.want {
				t.Errorf("the display wire of %q in mode %d is\\n\\t%s\\nwant\\n\\t%s", test.markdown, mode, encoded, test.want)
			}
		}
		if wire := DisplayJSONWithout(test.markdown, DisplayLatest, nil); string(wire) != test.want {
			t.Errorf("DisplayJSONWithout(%q) = %s, want %s", test.markdown, wire, test.want)
		}
''','''		encoded, err := json.Marshal(recordedWithoutIDs(t, test.markdown).toDisplayJSON())
		if err != nil {
			t.Fatal(err)
		}
		if string(encoded) != test.want {
			t.Errorf("the display wire of %q is\\n\\t%s\\nwant\\n\\t%s", test.markdown, encoded, test.want)
		}
'''))
s=open(P+f).read(); a=s.index('@@'); b=s.index('	} {\n',a); rows=s[a+2:b]; s=s[:a]+s[b+4:]
s=s.replace('func TestTheDisplayWireOfAnImage(','var imageDisplayWires = []struct{ markdown, want string }{\n'+rows+'}\n\nfunc TestTheDisplayWireOfAnImage(')
open(P+f,'w').write(s)
setfunc(f,'TestTheDisplayEncodingLeavesOutOnlyWhatTheSchemaFillsBack','''func TestTheDisplayEncodingLeavesOutOnlyWhatTheSchemaFillsBack(t *testing.T) {
	t.Parallel()
	for _, corpus := range corpusMarkdown(t) {
		t.Run(corpus.name, func(t *testing.T) { requireDisplayEncodingFillsBack(t, recordedWithoutIDs(t, corpus.markdown)) })
	}
}

func requireDisplayEncodingFillsBack(t *testing.T, want *Node) {
	t.Helper()
	encoded, err := json.Marshal(want.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree: %v", err)
	}
	got, err := FromJSON(encoded)
	if err != nil {
		t.Fatalf("decode the display tree: %v", err)
	}
	fillSchemaDefaults(got)
	if !got.EqualWithBlockIDs(want) {
		wanted, _ := want.JSON()
		t.Errorf("the encoding filled back is\\n\\t%s\\nwant the tree's\\n\\t%s", encoded, wanted)
	}
}
''')
s=open(P+f).read(); s=s.replace('func displayEncodingCorpus(','func displayEncodingCorpus('); open(P+f,'w').write(s)
setfunc('display_tree_decode_test.go','TestADisplayTreeDecodesToTheTreeItWasEncodedFrom','''func TestADisplayTreeDecodesToTheTreeItWasEncodedFrom(t *testing.T) {
	t.Parallel()
	for _, corpus := range corpusMarkdown(t) {
		t.Run(corpus.name, func(t *testing.T) {
			t.Parallel()
			requireDecodesToItsDisplayTree(t, recordedWithoutIDs(t, corpus.markdown))
		})
	}
}

func requireDecodesToItsDisplayTree(t *testing.T, tree *Node) {
	t.Helper()
	encoded, err := json.Marshal(tree.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the display tree: %v", err)
	}
	decoded, err := DecodeDisplayTree(encoded)
	if err != nil {
		t.Fatalf("decode the display tree: %v", err)
	}
	again, err := json.Marshal(decoded.toDisplayJSON())
	if err != nil {
		t.Fatalf("encode the decoded tree: %v", err)
	}
	if !bytes.Equal(again, encoded) {
		t.Errorf("the decoded tree encodes to\\n\\t%s\\nwant the bytes it was decoded from\\n\\t%s", again, encoded)
	}
}
''')
setfunc('display_json_test.go','TestDisplayJSONBoundedEmptyAndNegativeLimits',func('display_json_test.go','TestDisplayJSONBoundedEmptyAndNegativeLimits').replace('''	if got, fits := ReadForDisplay("text", DisplayLatest).DisplayJSONBounded(-1); fits || got != nil {
		t.Fatalf("negative parsed-tree limit: got %s, fits %v", got, fits)
	}
}
''','''}

func TestATreesDisplayJSONTakesNoNegativeLimit(t *testing.T) {
	t.Parallel()
	if got, fits := synthDoc(paragraph("text")).DisplayJSONBounded(-1); fits || got != nil {
		t.Fatalf("negative parsed-tree limit: got %s, fits %v", got, fits)
	}
}
'''))
# generated document, inserted blocks, broken ids
s=func('layout_test.go','generatedDocument')
i=s.index('	doc, err := Parse(source.String())'); j=s.index('	tables := 0\n')
setfunc('layout_test.go','generatedDocument','''func generatedDocument(t *testing.T, minBytes int) *Node {
	t.Helper()
	doc, err := Parse(generatedMarkdown(minBytes))
	if err != nil {
		t.Fatalf("parse the generated document: %v", err)
	}
	return withSpannedCells(doc)
}

func generatedMarkdown(minBytes int) string {
'''+s[s.index('	var source strings.Builder'):i]+'''	return source.String()
}

func withSpannedCells(doc *Node) *Node {
'''+s[j:])
ed('unchanged_elements_test.go',('generatedDocument(t, 1)','withSpannedCells(recorded(t, generatedMarkdown(1)))'),('generatedDocument(t, 20_000)','withSpannedCells(recorded(t, generatedMarkdown(20_000)))'))
ed('layout_inserted_deleted_test.go',('''		parsed, err := ParseWithBlockIDs(markdown, mint)
		if err != nil || len(parsed.Children) != 1 {
			t.Fatalf("parse the inserted block %q: %v", markdown, err)
		}
		blocks = append(blocks, parsed.Children[0])
''','''		blocks = append(blocks, recordedWithIDs(t, markdown, mint).Children...)
'''))
ed('block_runs_test.go',('''	if _, _, _, err := RenderWithLayout(doc); err != nil {
		block.Attrs.BlockID = id
	}
}
''','''	if !eachTypedBlockHasItsOwnID(doc) {
		block.Attrs.BlockID = id
	}
}

func eachTypedBlockHasItsOwnID(doc *Node) bool {
	named := map[string]bool{"": true}
	own := true
	Walk(doc, func(node *Node) bool {
		if IsTypedBlock(node.Type) {
			own = own && !named[node.ID()]
			named[node.ID()] = true
		}
		return own
	})
	return own
}
'''))
ed('operations_generated_test.go',('''	doc, err := ParseWithBlockIDs(g.markdown(3+g.IntN(8)), g.mint)
	if err != nil {
		panic(err)
	}
	Walk(doc,''','''	doc, err := ParseWithBlockIDs(g.markdown(3+g.IntN(8)), g.mint)
	if err != nil {
		panic(err)
	}
	return g.disturbed(doc)
}

func (g *operationGen) recordedDocument(t testing.TB) *Node {
	t.Helper()
	return g.disturbed(recordedWithIDs(t, g.markdown(3+g.IntN(8)), g.mint))
}

func (g *operationGen) disturbed(doc *Node) *Node {
	Walk(doc,'''))
ed('edit_quote_finder_test.go',('''		g := &operationGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
		valid := validOf(t, g.document())
		whole''','''		g := &operationGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
		valid := validOf(t, g.recordedDocument(t))
		whole'''))
# growth shapes of Update
ed('linear_test.go',('''		name, from, to, unit string }{
		{"seeding paragraphs", "", "a\\n\\n", "block"},''','@@') if False else ('''struct{ name, from, to, unit string }{''','''struct {
		name     string
		from, to func(blocks int) *Node
		unit     string
		bytes    int
	}{'''),
('''		{"seeding paragraphs", "", "a\\n\\n", "block"},
		{"seeding a quote of rules", "", "> ***\\n", "block"},
		{"replacing headings with paragraphs", "#\\n", "a\\n\\n", "block"},
		{"replacing every other heading with a paragraph", "#\\n\\na\\n\\n", "a\\n\\na\\n\\n", "block pair"},
		{"replacing a quote of headings with a quote of rules", "> #\\n", "> ***\\n", "block"},
''','''		{"seeding paragraphs", nil, repeated(wordParagraph), "block", len("a\\n\\n")},
		{"seeding a quote of rules", nil, quoted(rule), "block", len("> ***\\n")},
		{"replacing headings with paragraphs", repeated(emptyHeading), repeated(wordParagraph), "block", len("a\\n\\n")},
		{"replacing every other heading with a paragraph", repeated(emptyHeading, wordParagraph), repeated(wordParagraph, wordParagraph), "block pair", len("a\\n\\na\\n\\n")},
		{"replacing a quote of headings with a quote of rules", quoted(emptyHeading), quoted(rule), "block", len("> ***\\n")},
'''),
('			if test.from != "" {\n				writeUpdate(t, doc, fragment, repeatedBlocks(t, test.from, blocks))','			if test.from != nil {\n				writeUpdate(t, doc, fragment, test.from(blocks))'),
('want := repeatedBlocks(t, test.to, blocks)','want := test.to(blocks)'),
('return blocks, len(test.to) * blocks, func()','return blocks, test.bytes * blocks, func()'),
('repeatedBlocks(t, "#\\n\\na\\n\\n", blocks/2)','repeated(emptyHeading, wordParagraph)(blocks/2)'),
('repeatedBlocks(t, "a\\n\\n", blocks)','repeated(wordParagraph)(blocks)'))
setfunc('linear_test.go','repeatedBlocks','''func repeated(blocks ...func() *Node) func(times int) *Node {
	return func(times int) *Node {
		doc := synthDoc()
		for range times {
			for _, block := range blocks {
				doc.Children = append(doc.Children, block())
			}
		}
		EnsureBlockIDs(doc)
		return doc
	}
}

func quoted(block func() *Node) func(times int) *Node {
	return func(times int) *Node {
		doc := synthDoc(&Node{Type: "blockquote", Children: repeated(block)(times).Children})
		EnsureBlockIDs(doc)
		return doc
	}
}

func wordParagraph() *Node { return paragraph("a") }

func emptyHeading() *Node { return heading(1, "") }

func rule() *Node { return &Node{Type: "hr"} }
''')
restore('block_path_test.go','TestTableRowsColumnIsTheIndexDeleteTableColumnTakes')
# raise
import re
f='manifest_hooks_test.go'
name='TestAWriteBeforeTheRaiseSetsASizeAsTheReleaseBeforeWritesIt'
restore(f,name); s=func(f,name)
setfunc(f,name,s+'''
func TestAnEditBeforeTheRaiseHoldsASizeThatTheReleaseBeforeWrites(t *testing.T) {
	restore, err := UseManifestForTest(manifestAsOf(t, planTaskSizeCreatableSince-1))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	live := recorded(t, ":::plan_task{#task size=\\"7m\\"}\\nBody.\\n:::\\n\\n:::plan_task{#other}\\nMore.\\n:::\\n")
	for _, row := range releaseBeforeSizes {
		edited, err := SetBlockAttributes(live, "other", map[string]any{"size": row.minutes})
		if err != nil || edited.Children[1].Attrs.Block["size"] != row.minutes {
			t.Errorf("an attribute edit giving the other task size %v: %v", row.minutes, err)
		}
		seeded := crdt.New()
		fragment := seeded.GetXmlFragment("prosemirror")
		if err := seeded.TransactE(func(txn *crdt.Transaction) error { return UpdateHolding(txn, fragment, live, live) }); err != nil {
			t.Fatalf("seeding a document holding size 7: %v", err)
		}
		moved := cloneNode(live)
		moved.Children[0].Attrs.Block["size"] = row.minutes
		if err := seeded.TransactE(func(txn *crdt.Transaction) error { return Update(txn, fragment, moved) }); err != nil {
			t.Errorf("the Update changing size 7 to %v: %v", row.minutes, err)
		}
	}
	for _, value := range []any{float64(-1), 1.5, "90m", float64(1 << 53)} {
		if _, err := SetBlockAttributes(live, "other", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), heldSizeRule) {
			t.Errorf("an attribute edit giving the other task size %#v = %v, want ErrSchema ending %q", value, err, heldSizeRule)
		}
	}
}
''')
ed(f,('''	const held = `attribute "size" must be a non-negative safe whole number of minutes`
	for _, value := range []any{float64(-1), 1.5, "90m", float64(1 << 53)} {
		if _, err := SetBlockAttributes(live, "other", map[string]any{"size": value}); !errors.Is(err, ErrSchema) || !strings.HasSuffix(err.Error(), held) {
			t.Errorf("an attribute edit giving the other task size %#v = %v, want ErrSchema ending %q", value, err, held)
		}
	}
''',''),
('func TestAWriteBeforeTheRaiseSetsASize','const heldSizeRule = `attribute "size" must be a non-negative safe whole number of minutes`\n\nfunc TestAWriteBeforeTheRaiseSetsASize'))
ed('unchanged_rows_test.go',('''		doc, err := pmdoc.Parse("A paragraph.\\n\\nAnother.\\n")
		if err != nil {
			t.Fatal(err)
		}
		table := random.Table()
		doc.Children = []*pmdoc.Node{doc.Children[0], table, doc.Children[1]}
''','''		table := random.Table()
		doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{paragraphOf("A paragraph."), table, paragraphOf("Another.")}}
		pmdoc.EnsureBlockIDs(doc)
'''),('func TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate(','''func paragraphOf(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
}

func TestAWriteThatSkipsUnchangedRowsStoresTheSameUpdate('''))
# uncovered blocks: the removal is given
f='uncovered_blocks_test.go'
s=open(P+f).read()
paths={'"list_item 0",':'{0, 0}'}
def add(s,frag,val):
    assert s.count(frag)==1,(frag,s.count(frag)); return s.replace(frag,frag+' removed: []int{'+val+'},')
import re
L=s.split('\n'); out=[]
for l in L:
    m=re.search(r'markdown: (\w+), (block|find): "([^"]+)"',l)
    if m:
        v={('twice','block','list_item 0'):'0, 0',('lone','block','Only'):'1',('lone','find','Only'):'1',('nested','find','Parent'):'0, 0, 0',('lone','find','Intro'):None,('quoted','block','Quoted.'):'0',('typed','block','callout 0'):'1'}[m.groups()]
        if v: l=l.replace(m[0],m[0]+', removed: []int{'+v+'}')
    out.append(l)
s='\n'.join(out)
a=s.index('func TestUncoveredBlocksIsWhatOfARemovalTheGuardDoesNotCover('); b=s.index('\n}\n',a)+3
body=s[a:b]
i=body.index('	const ('); j=body.index('	for _, test := range []struct {'); k=body.index('	} {\n',j); l=body.index('	} {\n		t.Run(',k+4) if '	} {\n		t.Run(' in body[k+4:] else None
consts=body[i:j]; fields=body[body.index('\n',j)+1:k]; rows=body[k+4:l]
ren=dict(nested='nestedItems')
new='const (\n'+consts.split('const (\n')[1].replace('\t\t','\t').rstrip()[:-1].rstrip()+'\n)\n\ntype uncoveredRow struct {\n'+fields.replace('\t\t','\t').rstrip()+'\n\tremoved []int\n}\n\nfunc uncoveredRows() []uncoveredRow {\n\treturn []uncoveredRow{\n'+rows+'\t}\n}\n\n'
body=body[:i]+'	for _, test := range uncoveredRows() {\n'+body[l+4:]
m=body.index('			var removed []int\n'); n=body.index('			named := make(map')
body=body[:m]+body[n:]
body=body.replace('valid.UncoveredBlocks(removed, named)','valid.UncoveredBlocks(test.removed, named)').replace('ValidateDocument(doc, "BlockRemoval")','ValidateDocument(doc, "UncoveredBlocks")')
s=s[:a]+new+body+s[b:]
for w in('nested','twice','lone','quoted','typed'): s=re.sub(r'\bmarkdown: %s\b'%w,'markdown: %sBlocks'%w,s); s=re.sub(r'(?m)^(\t+)%s( +)= '%w,r'\1%sBlocks\2= '%w,s)
open(P+f,'w').write(s)
# zero documents
ed('valid_document_test.go',('''		{
			name: "RenderWithBlockOffsets",
			got: func() (any, error) {
				markdown, offsets, err := zero.RenderWithBlockOffsets()
				return []any{markdown, offsets}, err
			},
			want: func() (any, error) {
				markdown, offsets, err := RenderWithBlockOffsets(nil)
				return []any{markdown, offsets}, err
			},
			message: "outside Proof schema: Render wants a doc, got nil",
		},
''',''))
ed('valid_methods_test.go',('''		{"BlockIndexes", func() error { _, _, err := zero.BlockIndexes(Range{}); return err }},
		{"BlockBoundary", func() error { _, err := zero.BlockBoundary(Range{}, true); return err }},
''',''),
('''		{"DeleteBlock", func() error { _, err := zero.DeleteBlock("b"); return err }},
		{"DeleteTextblock", func() error { _, _, err := zero.DeleteTextblock(Range{}); return err }},
		{"InsertTableRows", func() error {
			_, _, err := zero.InsertTableRows(Range{}, "| a |", true, nil, NewWriteBudget())
			return err
		}},
''',''),
('''	if _, err := zero.Splice(Range{}, &Node{Type: "doc"}); err == nil || !isSchemaRefusal(err, "invalid splice") {
		t.Fatalf("the zero ValidDocument's Splice = %v, want the invalid-splice refusal", err)
	}
	if out, cut, err := zero.SpliceCut(Range{}, &Node{Type: "doc"}); out != nil || cut != (CutRows{}) || !isSchemaRefusal(err, "invalid splice") {
		t.Fatalf("the zero ValidDocument's SpliceCut = %v, %v, %v, want no tree or rows and the invalid-splice refusal", out, cut, err)
	}
''',''))
ed('version_block_ids_test.go',('	tree := ReadForDisplay(markdown, DisplayVersion)\n','	tree := recordedWithoutIDs(t, markdown)\n'),
('ReadForDisplay(nestedVersion, DisplayVersion)','recordedWithoutIDs(t, nestedVersion)'),
('ReadForDisplay("3. See [note](https://notes.example/n \\"Note\\")\\n", DisplayVersion)','recordedWithoutIDs(t, "3. See [note](https://notes.example/n \\"Note\\")\\n")'))
