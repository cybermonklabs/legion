from ed import *
f='core_attrs_test.go'
ed(f,('parsed, decoded := parsedAndDecodedTable(t)','read, decoded := readAndDecodedTable(t)',2),
('''	if !parsed.Equal(decoded) {
		t.Error("Equal: parsed and decoded table trees differ")
	}
	if !parsed.EqualWithBlockIDs(decoded) {
		t.Error("EqualWithBlockIDs: parsed and decoded table trees differ")''','''	if !read.Equal(decoded) {
		t.Error("Equal: read and decoded table trees differ")
	}
	if !read.EqualWithBlockIDs(decoded) {
		t.Error("EqualWithBlockIDs: read and decoded table trees differ")'''))
imp(f,'github.com/reearth/ygo/crdt'); imp('pointers_test.go','github.com/sjawhar/envoy/internal/dispatch/lineending'); imp('update_test.go','fmt')
# render_test / render_table_test
restore('render_test.go','TestRenderTableEscapedPipeMapsToFlattenedText')
ed('render_table_test.go',('''func TestRenderWritesASpanAsAPeersUpdateCarriesIt(t *testing.T) {
	t.Parallel()
	source''','''func TestTheReadOfAPeersUpdateHoldsItsSpanAsANumber(t *testing.T) {
	t.Parallel()
	if colspan := attrsOf[TableCellAttrs](spanReadFromAPeersUpdate(t).Children[0].Children[1].Children[0].Attrs.Core).Colspan; colspan != Some(2.0) {
		t.Fatalf("the typed read carries colspan %#v, want 2", colspan)
	}
}

func spanReadFromAPeersUpdate(t *testing.T) *Node {
	t.Helper()
	source'''),
('''	if colspan := attrsOf[TableCellAttrs](read.Children[0].Children[1].Children[0].Attrs.Core).Colspan; colspan != Some(2.0) {
		t.Fatalf("the typed read carries colspan %#v, want 2", colspan)
	}
	markdown, err := Render(read)
''','''	return read
}

func TestRenderWritesASpanAsAPeersUpdateCarriesIt(t *testing.T) {
	t.Parallel()
	markdown, err := Render(spanReadFromAPeersUpdate(t))
'''))
ed('find_test.go',('func TestFindQuoteHeadingMarkerMatchesWholeTitlesOnly(','''func TestFindQuoteFindsThePipeOfACell(t *testing.T) {
	t.Parallel()
	r, err := FindQuote(recorded(t, "| a\\\\|b |\\n| :--- |\\n| body |\\n"), "a|b", nil)
	if err != nil {
		t.Fatal(err)
	}
	if r != (Range{From: 4, To: 7}) {
		t.Fatalf("FindQuote(a|b) = %v", r)
	}
}

func TestFindQuoteHeadingMarkerMatchesWholeTitlesOnly('''))
s=func('render_test.go','TestTwoTreesRenderAsOneWhereOnlyAnchorMarksTellThemApart')
i=s.index('	tree := recorded('); j=s.index('	changed := func(')
pre=s[i:j]
k=pre.index('	marked := func(')
treel=pre[:k]; marked=pre[k:]
body=marked[marked.index('\n')+1:marked.rindex('	}\n')]
import re
body='\n'.join(l[1:] if l.startswith('\t') else l for l in body.split('\n'))
body=body.replace('AddMarks(run, []Mark{{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "user:alice"}, false)}})','run.Marks = append(run.Marks, Mark{Type: markType, Attrs: decodeMarkAttrs(markType, map[string]any{"id": "m1", "by": "user:alice"}, false)})\n\t\t\t\t\tsortMarks(run.Marks)')
t1=s[:i]+treel+s[j:]
t1=t1.replace('marked("','withAnchorMarks(tree, "')
m=t1.index('			if !test.one {\n'); n=t1.index('		})\n	}\n}',m)
t1=t1[:m]+t1[n:]
setfunc('render_test.go','TestTwoTreesRenderAsOneWhereOnlyAnchorMarksTellThemApart',
 treel.strip().replace('tree := recorded(t, ','const markdownForAnchorMarks = ')[:-1]+'\n\nfunc withAnchorMarks(tree *Node, markType string) *Node {\n'+body+'}\n\n'+t1.replace(treel,'	tree := recorded(t, markdownForAnchorMarks)\n'))
ed('strip_anchor_marks_test.go',('''	before, err := Render(doc)
	if err != nil {
		t.Fatalf("Render of the sample document: %v", err)
	}
	stripped := StripAnchorMarks(doc)
	written := asWritten(doc)
	for _, tree := range []struct {
		name string
		tree *Node
	}{{"the document", doc}, {"the tree its rendering reads", written}} {
		if shared := sharedWith(stripped, tree.tree); shared != "" {
			t.Errorf("StripAnchorMarks' tree shares %s with %s", shared, tree.name)
		}
	}
	writeOverTree(stripped)
	after, err := Render(doc)
	if err != nil {
		t.Fatalf("Render of the sample document after writing over the copy: %v", err)
	}
	if after != before {
		t.Fatalf("writing over StripAnchorMarks' tree changed the rendering of its document to %q, want %q", after, before)
	}
''','''	before, err := doc.JSON()
	if err != nil {
		t.Fatalf("JSON of the sample document: %v", err)
	}
	stripped := StripAnchorMarks(doc)
	if shared := sharedWith(stripped, doc); shared != "" {
		t.Errorf("StripAnchorMarks' tree shares %s with the document", shared)
	}
	writeOverTree(stripped)
	after, err := doc.JSON()
	if err != nil {
		t.Fatalf("JSON of the sample document after writing over the copy: %v", err)
	}
	if !bytes.Equal(after, before) {
		t.Fatalf("writing over StripAnchorMarks' tree changed its document to %s, want %s", after, before)
	}
'''))
imp('strip_anchor_marks_test.go','bytes')
# typed uploads: rows shared with the companion
s=func('typed_upload_test.go','TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID')
i=s.index('	for _, row := range []struct {'); j=s.index('	} {\n',i); k=s.index('	} {\n		t.Run(',j+4)
fields=s[s.index('\n',i)+1:j]; rows=s[j+4:k]
new='type changedTypedUpload struct {\n'+fields.replace('\t\t','\t')+'}\n\nvar changedTypedUploads = []changedTypedUpload{\n'+rows.replace('\n\t\t','\n\t')[1:].rstrip('\t')+'}\n\n'+s[:i]+'	for _, row := range changedTypedUploads {\n'+s[k+4:]
setfunc('typed_upload_test.go','TestAnUploadThatChangesTypedTextGivesItsBlockAnotherID',new)
