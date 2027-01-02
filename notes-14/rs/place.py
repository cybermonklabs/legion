import os
p=os.environ['TMPDIR']+'/c/packages/envoy/internal/dispatch/refs/blocks_respelled.go'
s=open(p).read()
def sub(a,b,n=1):
    global s
    assert s.count(a)==n,(a,s.count(a)); s=s.replace(a,b)
sub('''// differs (BlockIndexing.KeepRespelledWith). A block whose id is not known stands in blocks under its
// path (pmdoc.UnderPaths), for the block of its type that the index holds in its place.
''','''// differs (BlockIndexing.KeepRespelledWith). The ids of untyped blocks are not read, since a Markdown
// text carries none: such a block stands for the one of its type that the index holds in its place.
''')
sub('''	empty   bool
	number''','''	empty   bool
	placed  bool
	number''')
sub('markdown, nodes, candidates), outsideFootnotes(markdown))','markdown, nodes, candidates, true), outsideFootnotes(markdown))')
sub('respellings(index, markdown, nodes, b.candidates)','respellings(index, markdown, nodes, b.candidates, false)')
sub('nodes versionNodes, candidates []respellCandidate) []respelling {','nodes versionNodes, candidates []respellCandidate, byPlace bool) []respelling {')
sub('''		open.now = append(open.now, outlined{id: block.ID, typ: block.Type, depth: depths[block.ID], empty: block.From == block.To})
''','''		open.now = append(open.now, outlined{
			id: block.ID, typ: block.Type, depth: depths[block.ID], empty: block.From == block.To,
			placed: byPlace && !pmdoc.IsTypedBlock(block.Type),
		})
''')
sub('if pmdoc.IsPath(top) {','if open.now[0].placed {')
sub('pmdoc.IsPath(now.id) && was.typ','now.placed && was.typ')
open(p,'w').write(s)
print('written')
