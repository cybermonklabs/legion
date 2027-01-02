import os, sys, subprocess
sys.path.insert(0, os.environ['TMPDIR'] + '/st')
from gitw import *
B = open(S + '/k1.heads').read().split()[0]
p, pt, r, ar, dt = D + 'itemblocks/place.go', D + 'itemblocks/place_test.go', D + 'refs/item_blocks.go', 'packages/envoy/ARCHITECTURE.md', D + 'api/tests/documents/item_blocks_test.go'
s = show(B, p).decode()
a = s.index('// Place is where the blocks stand'); b = s.index('func Place(')
s = s[:a] + '''// Place is where the blocks stand that body was divided into when their hashes were stored, in
// body order, also where Split divides body otherwise now. It parses no Markdown: a block starts on
// the first line with words after the block before it, and ends where the hash of its text is its
// own. So nothing but blank lines stands between two blocks, and the definition of a link that
// follows a block is in the text of that block. Above the first block two things can stand that are
// in no block: a byte order mark, and definitions. So each line after one that starts with `[`, up
// to a blank line, can be the first line too. Those without `]:` and those with it are tried in
// turn, since the first line that is no definition is most often the first one without. ok is false
// where the hashes are not those of body's blocks, or finding them takes more work than placeWork:
// in a text of up to about 170 lines each such line gets its try, and in a longer one not the last
// ones.
''' + s[b:]
i = s.index('func firstLines(')
s = s[:i] + '''// BlocksAsStored is the current blocks of stored, which lists them in body order, with the text that
// body holds of each. ok is that of Place.
func BlocksAsStored(body string, stored []Stored) (blocks []Block, ok bool) {
	var hashes []string
	for _, block := range stored {
		if block.Position >= 0 {
			blocks, hashes = append(blocks, Block{Type: block.Type, Hash: block.Hash}), append(hashes, block.Hash)
		}
	}
	spans, ok := Place(body, hashes)
	if !ok {
		return nil, false
	}
	for index, span := range spans {
		blocks[index].Text, blocks[index].From, blocks[index].To = body[span.From:span.To], span.From, span.To
	}
	return blocks, true
}

''' + s[i:]
o = show(B, r).decode()
def cut(o, a, b, new):
    assert o.count(a) == 1, (o.count(a), a[:60])
    x = o.index(a); y = o.index(b, x); return o[:x] + new + o[y:]
o = cut(o, 'func blocksAsStored(', '// currentItemBlockIDs is', '')
o = sub(o.encode(), [
 ('		return blocksAsStored(body, i.stored)\n	}\n', '		if blocks, ok := itemblocks.BlocksAsStored(body, i.stored); ok {\n			return blocks\n		}\n	}\n'),
 ('	return blocksAsStored(body, stored), title, true, true, nil\n', '	blocks, asIndexed = itemblocks.BlocksAsStored(body, stored)\n	return blocks, title, asIndexed, true, nil\n'),
 ('	blocks, windowContext, indexed, found, err := itemWindowText(', '	blocks, windowContext, asIndexed, found, err := itemWindowText('),
 ('	if !indexed || !aligned {\n', '	if !asIndexed || !aligned {\n'),
 ('(blocks []itemblocks.Block, title string, indexed, found bool, err error) {', '(blocks []itemblocks.Block, title string, asIndexed, found bool, err error) {'),
 ('found is false when the item is gone, and indexed is false where the\n// index read another body than the stored one.\n', 'found is false when the item is gone, and asIndexed is false where\n// the index read another body than the stored one, or its blocks are not found in it.\n'),
 ('// otherwise (blocksAsStored), under', '// otherwise (itemblocks.BlocksAsStored), under'),
 ('// The body splits into blocks (itemblocks.Split) and each takes an id: when', '// The body splits into blocks (itemblocks.Split), but a body that was last indexed keeps the blocks\n// that the index holds of it (itemblocks.BlocksAsStored), so a link to one of them goes on leading\n// there. Each block takes an id: when'),
 ('// A body that was last indexed keeps the blocks that the index holds of it, also where\n// itemblocks.Split divides it otherwise now, so a link to one of them goes on leading there.\n//\n', ''),
]).decode()
ad = show(B, ar).decode()
k = '  An event of an ask goes in before the facts'
k = next(l for l in ad.split('\n') if 'An event of an ask goes in before the facts that it caused' in l)
print('architecture:', k[:120])
T = sub(show(B, dt), [
 ('''// ask's text (refs/rebuild.go, sourceText). What the queue holds a row for is a build whose
// grammar reads the stored body otherwise, so the post is left as such a build left it: one
// block's stored sum is not the sum this build reads, and one block this build reads is stored by
// nothing.
''', '''// ask's text (refs/rebuild.go, sourceText). The stored rows are left as those of another body: one
// block's sum is not the sum of its text, and one block is stored by nothing. So the index finds no
// stored block in the body and divides it again.
''')])
if len(sys.argv) > 1:
    ls = ad.split('\n'); n = ls.index(k); print('\n'.join(x[:200] for x in ls[n-4:n+8])); sys.exit()
ls = ad.split('\n'); n = ls.index(k)
while not ls[n].startswith('- '): n -= 1
ls[n:n] = ['- A comment or a message whose text did not change keeps the blocks that were stored for it, also where the server now divides such a text otherwise.',
 '  The blocks are found in the text by the hashes stored with them (`itemblocks.Place`), without a parser, so a link to one of them leads there after a change of the parser too.',
 '  Only a new or an edited text is divided, and a text that the index did not read is owed an index.', '']
files = {p: s.encode(), r: o.encode(), ar: '\n'.join(ls).encode(), dt: T}
for q, v in files.items():
    if q.endswith('.go'):
        d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
        if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
C = commit(B, files, 'refactor(dispatch): an item whose stored blocks are not found is owed an index (INFRA-8402)\n\nitemblocks.BlocksAsStored answers the stored blocks or that it did not\nfind them, and only the index divides such a text again. The writer of\nthe windows had to find out from the hashes that it got other blocks.')
git('push', '-q', 'origin', f'{C}:refs/heads/legion/INFRA-8402.small-texts-kept-fix')
open(S + '/k3.head', 'w').write(C); print(C)
