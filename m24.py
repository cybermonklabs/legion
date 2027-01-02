import os,re,subprocess
T=os.environ['TMPDIR']; E='packages/envoy/internal/dispatch/'; R=T+'/m24/'+E
G=['git','-C','/legion/repos/github.com/cybermonklabs/legion','show']
M=open(T+'/st/main.sha').read().strip(); K=open(T+'/st/kept.head').read().strip()
show=lambda c,p: subprocess.run(G+[f'{c}:{E}{p}'],capture_output=True,text=True,check=True).stdout
s=show(M,'refs/item_blocks.go'); k=show(K,'refs/item_blocks.go')
def rep(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a[:90]); s=s.replace(a,b)
rep('''// plans: the blocks body splits into, the sum its state row records, the ids the
// carried spans or the text give them,''','''// plans: the blocks of body (ItemIndex.blocksOf), the sum its state row records, the ids the
// carried spans or the text give them,''')
rep('func itemBodySource(kind ItemKind, body string,','func itemBodySource(index ItemIndex, kind ItemKind, body string,')
rep('''	return itemBlockSource{
		blocks:  itemblocks.Split(body),
		bodySum: itemblocks.BodySHA256(body),''','''	bodySum := itemblocks.BodySHA256(body)
	return itemBlockSource{
		blocks:  index.blocksOf(body, bodySum),
		bodySum: bodySum,''')
rep('itemBodySource(kind, body, origins, located, carried)','itemBodySource(index, kind, body, origins, located, carried)')
rep('''// indexed (body_sha256), or when the blocks changed (a parser that reads the same body otherwise);
// a call that finds none of those writes no block and no text row and keeps the revision.
''','''// indexed (body_sha256), or when the index does not hold the blocks of that body; a call that finds
// none of those writes no block and no text row and keeps the revision.
//
// A body that was last indexed keeps the blocks that the index holds of it, also where
// itemblocks.Split divides it otherwise now, so a link to one of them goes on leading there.
''')
rep('''// window. An item whose stored text no longer splits into the blocks the index holds - a parser
// that reads the same body otherwise, a body written since by a build that did not index it -
// is windowed by no shortcut: windows under those ids would cover blocks the item does not
// hold, so it is marked owed a block index instead (markItemBlocksOwed) and the next tick's
// owed arm indexes it whole, windows included.
''','''// window. An item whose stored text is not the text of the blocks the index holds - a body
// written since by a build that did not index it - is windowed by no shortcut: windows under
// those ids would cover blocks the item does not hold, so it is marked owed a block index instead
// (markItemBlocksOwed) and the next tick's owed arm indexes it whole, windows included.
''')
rep('''	blocks, windowContext, found, err := itemWindowText(ctx, tx, kind, tables, itemID)
	if err != nil || !found {
		return false, err
	}
	ids, aligned, err := currentItemBlockIDs(ctx, tx, kind, tables, itemID, blocks)
	if err != nil {
		return false, err
	}
''','''	stored, _, err := storedItemBlocks(ctx, tx, kind, tables, itemID)
	if err != nil {
		return false, err
	}
	blocks, windowContext, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)
	if err != nil || !found {
		return false, err
	}
	ids, aligned := currentItemBlockIDs(stored, blocks)
''')
rep('''// itemWindowText is the blocks the item's stored text splits into, in order, and the context
// they are embedded under, read as the item's own index reads the text (PlanItemIndex,
// PlanAskParts): a comment's body under its issue's title, so a reader
''','''// itemWindowText is the blocks of the item's stored text, in order, and the context they are
// embedded under: a comment's body, in the blocks the index holds also where Split divides it
// otherwise (blocksAsStored), under its issue's title, so a reader
''')
rep('tables itemTables, itemID string) ([]itemblocks.Block, string, bool, error) {','tables itemTables, itemID string, stored []itemblocks.Stored) ([]itemblocks.Block, string, bool, error) {')
i=s.index('	return itemblocks.Split(body), title, true, nil\n'); j=s.index('// markItemBlocksOwed marks')
ki=k.index('	return blocksAsStored(body, stored), title, true, nil\n'); kj=k.index('// markItemBlocksOwed marks')
s=s[:i]+k[ki:kj]+s[j:]
open(R+'refs/item_blocks.go','w').write(s)
s=open(R+'api/conversations/item_blocks.go').read()
parts=re.split(r'(<<<<<<< .*?\n.*?>>>>>>> [^\n]*\n)',s,flags=re.S)
assert len(parts)==5
parts[1]='\t\twhere c.id = $1`\n'
parts[3]='''		stored.rows = append(stored.rows, itemBlockRow{
			blockID: ids[index], nodeType: types[index], textSHA256: sums[index],
			changedRevision: revisions[index], changedAt: ats[index],
		})
'''
open(R+'api/conversations/item_blocks.go','w').write(''.join(parts))
