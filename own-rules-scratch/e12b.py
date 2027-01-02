from ed import *
import re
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
i=body.index('	const ('); j=body.index('	for _, test := range []struct {'); k=body.index('	}{\n',j); l=body.index('	} {\n		t.Run(',k)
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
