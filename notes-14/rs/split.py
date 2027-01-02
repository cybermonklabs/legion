import os,shutil,sys
T=os.environ['TMPDIR']
R='packages/envoy/internal/dispatch/'
final=T+'/splice/'+R
base=T+'/rs/base/'
paths=[p.strip() for p in open(T+'/rs/splice_paths')]
rel=[p[len(R):] for p in paths]
def read(p): return open(p).read()
def cut(s,a,b='',n=1):
    assert s.count(a)==n,(s.count(a),a[:100])
    return s.replace(a,b)
def func(s,head,end='\n}\n\n'):
    i=s.index(head); j=s.index(end,i)+len(end)
    return s[:i]+s[j:]
stage={}
D={p:read(final+p) for p in rel}
# C: all but the splice
C={p:D[p] for p in D if 'splice' not in p and 'layout_of' not in p and 'doctext/BUILD' not in p}
C['pmdoc/BUILD.bazel']=cut(C['pmdoc/BUILD.bazel'],'        "layout_of.go",\n')
# B: without paths and counts
B={p:C[p] for p in C if 'doctexttest' not in p}
s=B['pmdoc/pieces.go']
s=cut(s,'	"strconv"\n')
i=s.index('// UnderPaths is a copy'); j=s.index('func standInParagraph()')
s=s[:i]+s[j:]
b=read(base+'pmdoc_pieces.go')
old=b[b.index('func (form PieceForm) misreadOf('):b.index('func standInParagraph()')]
i=s.index('func (form PieceForm) readBack('); j=s.index('func standInParagraph()')
s=s[:i]+old+s[j:]
s=cut(s,'''	counts, err := form.readBack(doc, markdown)
	writing.Elements, writing.Nodes, writing.Cells = counts.elements, counts.nodes, counts.cells
	writing.Same, writing.Refused = err == nil, err
''','''	writing.Refused = form.misreadOf(doc, markdown)
	writing.Same = writing.Refused == nil
''')
i=s.index('// PieceWriting is what'); j=s.index('// ReadPiece reads a piece')
k=b.index('// PieceWriting is what'); l=b.index('// ReadPiece reads a piece')
s=s[:i]+b[k:l]+s[j:]
B['pmdoc/pieces.go']=s
s=B['doctext/doctext.go']
s=cut(s,''' Its Offsets hold
// the blocks without an id too, each under its path in Blocks with a slash before it, such as /2.0.1
// (pmdoc.SourceBlock.Path). The caller puts the ids there that it gives these blocks.
''','\n')
s=cut(s,'''// Counts are what the size limits count in Markdown, where it was read back: always where Same is true.
// A run that stands in a document adds them to the document's.
//
''')
s=cut(s,'''	Counts   Counts
	Same     bool
''','''	Same     bool
''')
B['doctext/doctext.go']=s
s=B['doctext/gocopy.go']
s=cut(s,'pmdoc.UnderPaths(read.Blocks)','read.Blocks')
i=s.index('	written := pmdoc.WritePiece('); j=s.index('}\n\nfunc formOf(')
s=s[:i]+'	return Writing(pmdoc.WritePiece(run.Blocks, run.Before, formOf(run.Place, run.Parent, run.Footnotes)))\n'+s[j:]
B['doctext/gocopy.go']=s
s=B['doctext/gocopy_test.go']
s=func(s,'func TestAWriteBackNamesABlockWithoutAnIDByItsPath(')
s=cut(s,'''			if alone.Counts != read.Counts {
				t.Errorf("%s: block %d alone, %q: written with the counts %+v, want %+v", name, index, alone.Markdown, alone.Counts, read.Counts)
			}
''')
s=cut(s,''' || written.Counts != again.Counts {
			t.Errorf("%s: the blocks alone count %d elements, and the document is written with the counts %+v; want %+v", name, counts.Elements, written.Counts, again.Counts)
''',''' {
			t.Errorf("%s: the blocks alone count %d elements, want the document's %d", name, counts.Elements, again.Counts.Elements)
''')
B['doctext/gocopy_test.go']=s
# A: without Broken
A={p:B[p] for p in B if 'broken_blocks' not in p}
A['pmdoc/BUILD.bazel']=cut(A['pmdoc/BUILD.bazel'],'        "broken_blocks.go",\n')
s=A['pmdoc/pieces.go']
s=cut(s,''' Broken
// lists each typed block whose content breaks the rule of its type, also where the piece is refused for
// it.
''','\n')
s=cut(s,'	Broken                 []BrokenBlock\n')
s=cut(s,'read.Source, read.Broken = sourceBlocks(doc, text), text.brokenBlocks()','read.Source = sourceBlocks(doc, text)')
i=s.index('func (form PieceForm) readRefused('); j=s.index('func refusedBlocksOf(')
k=b.index('func (form PieceForm) readRefused('); l=b.index('func refusedBlocksOf(')
s=s[:i]+b[k:l]+s[j:]
A['pmdoc/pieces.go']=s
s=A['doctext/doctext.go']
s=cut(s,'''// place, and a typed block's attributes as written. Broken lists each typed block whose content breaks
// the rule of its type, such as a question with text after its options. A copy can read such a block as
// paragraphs and refuse nothing, so look here before you look for the block in Blocks: each path that
// takes a Sent text refuses it, and no Stored text is refused for it.
''','''// place, and a typed block's attributes as written.
''')
i=s.index('// BrokenBlock is a typed block'); j=s.index('// Counts is what the limits')
s=s[:i]+s[j:]
s=cut(s,'	Broken  []BrokenBlock\n')
A['doctext/doctext.go']=s
s=A['doctext/gocopy.go']
s=cut(s,'''	for _, block := range read.Broken {
		reading.Broken = append(reading.Broken, BrokenBlock(block))
	}
''')
A['doctext/gocopy.go']=s
s=A['doctext/gocopy_test.go']
s=func(s,'func TestABrokenTypedBlockIsListed(')
s=func(s,'func TestEachTypeWithAContentRuleNamesItsBreak(')
A['doctext/gocopy_test.go']=s
for name,files in dict(A=A,B=B,C=C,D=D).items():
    root=T+'/rs/stage/'+name
    shutil.rmtree(root,ignore_errors=True)
    for p,s in files.items():
        q=root+'/'+R+p; os.makedirs(os.path.dirname(q),exist_ok=True); open(q,'w').write(s)
    print(name,len(files))
