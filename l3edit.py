import os,re
R=os.environ['TMPDIR']+'/l3/packages/envoy/internal/dispatch/'
p=R+'api/tests/documents/item_blocks_test.go'; s=open(p).read()
i=s.index('\n\t\trequireItemBlockList(t, database, item.kind'); j=s.index('\t}\n}\n',i)
s=s[:i]+'''\t}
	requireItemBlockList(t, database, refs.ItemComment, refs.ItemBlockList{ItemID: comment, Indexed: true, Blocks: []refs.ListedBlock{
		{ID: "b1", Type: "paragraph", Hash: itemblocks.Hash(lead), From: 0, To: 13},
		{ID: "b3", Type: "table", Hash: itemblocks.Hash(table), From: 14, To: 31},
		{ID: "b2", Type: "paragraph", Hash: itemblocks.Hash("Done."), From: 33, To: 38},
	}})
	if _, err := database.Pool.Exec(t.Context(), `update comment_block_state set owed_at = now() where comment_id = $1`, comment); err != nil {
		t.Fatal(err)
	}
	requireItemBlockList(t, database, refs.ItemComment, refs.ItemBlockList{ItemID: comment})
}
'''+s[j+len('\t}\n}\n'):]
m=re.search(r'<<<<<<< [^\n]*\n(.*?)// The blocks routes list a comment\'s or message\'s.*?=======\n>>>>>>> [^\n]*\n',s,re.S)
s=s[:m.start()]+m.group(1)+s[m.end():]
s=s.replace('t.Errorf("the blocks listed for a %s that is gone','t.Errorf("the blocks listed for one %s that is gone')
open(p,'w').write(s)
p=R+'refs/item_block_list.go'; s=open(p).read()
def rep(a,b):
    global s
    assert s.count(a)==1,a; s=s.replace(a,b)
rep('a block of a comment, a message or an ask as','a block of a comment or an ask as')
rep('which name items of kind, in the order of ids. It\n// finds','which name items of kind (a message is a comment),\n// in the order of ids. It finds')
open(p,'w').write(s)
