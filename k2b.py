"""merges the repaired head of #22224 into the checks branch"""
import re
from carry import *
K = open(S + '/k3.head').read().strip()
up = heads(); Q = up['checks']
r = D + 'refs/item_blocks.go'
def cut(o, a, b, new):
    assert o.count(a) == 1, (o.count(a), a[:60])
    x = o.index(a); y = o.index(b, x); return o[:x] + new + o[y:]
s = show(Q, r).decode()
s = cut(s, 'func blocksAsStored(', '// currentItemBlockIDs is', '')
k = show(K, r).decode()
def block(o, a, b): x = o.index(a); return o[x:o.index(b, x)]
# PlanItemIndex's comment and itemWindowText's comment come from #22224
a, b = '// The body splits into blocks (itemblocks.Split)', '// Revisions: a comment\'s revision counts'
s = cut(s, a, b, block(k, a, b))
a, b = '// itemWindowText is the blocks of', 'func itemWindowText('
s = cut(s, a, b, block(k, a, b))
s = sub(s.encode(), [
 ('	blocks, windowContext, held, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)\n', '	blocks, windowContext, asIndexed, found, err := itemWindowText(ctx, tx, texts, kind, tables, itemID, stored)\n'),
 ('	if !held || !aligned {\n', '	if !asIndexed || !aligned {\n'),
 ('func WriteItemWindows(ctx context.Context, tx pgx.Tx, kind ItemKind,', 'func WriteItemWindows(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind,'),
 ('func itemWindowText(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored) (blocks []itemblocks.Block, title string, held, found bool, err error) {', 'func itemWindowText(\n	ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored,\n) (blocks []itemblocks.Block, title string, asIndexed, found bool, err error) {'),
 ('	var body string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n', '	var body, indexedSum string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\'), coalesce(s.body_sha256, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n		left join `+tables.state+` s on s.`+tables.item+` = t.id\n'),
 ('	`, itemID).Scan(&body, &title); {', '	`, itemID).Scan(&body, &title, &indexedSum); {'),
 ('	blocks, held = blocksAsStored(body, stored)\n	return blocks, title, held, true, nil\n', '	if indexedSum != itemblocks.BodySHA256(body) {\n		return nil, title, false, true, nil\n	}\n	blocks, err = blocksAsIndexed(ctx, texts, body, stored)\n	return blocks, title, true, true, err\n'),
 ('		if blocks, held := blocksAsStored(body, i.stored); held {\n			return blocks, nil\n		}\n	}\n	return itemblocks.Split(ctx, texts, body)\n}\n', '		return blocksAsIndexed(ctx, texts, body, i.stored)\n	}\n	return itemblocks.Split(ctx, texts, body)\n}\n\nfunc blocksAsIndexed(ctx context.Context, texts *doctext.Texts, body string, stored []itemblocks.Stored) ([]itemblocks.Block, error) {\n	if blocks, ok := itemblocks.BlocksAsStored(body, stored); ok {\n		return blocks, nil\n	}\n	return itemblocks.Split(ctx, texts, body)\n}\n'),
]).decode()
s = sub(s.encode(), [
 ('asIndexed is false where\n// the index read another body than the stored one, or its blocks are not found in it.\n', 'asIndexed is false where\n// the index read another body than the stored one. A body in which the blocks of its index are not\n// found is divided again, as its next index divides it: an index that was owed for it would leave\n// the same blocks, and the windows would owe it again.\n'),
])
out = git('merge-tree', '--write-tree', '--name-only', '--no-messages', Q, K, ok=(0, 1)).decode().split('\n')
print('unresolved by git:', [p for p in out[1:] if p])
t = tree(out[0], {r: s})
files = {r: s}
paths = sorted({l.split(':')[1] for l in git('grep', '-nE', r'(WriteItemWindows|RepairItemWindowMembership)\(', t, '--', 'packages/envoy').decode().split('\n') if l})
for p in paths:
    if p == r: continue
    b = git('show', f'{t}:{p}').decode()
    arg = {'docs/block_index.go': 's.texts', 'docs/window_membership_repair.go': 's.texts', 'refs/window_membership_repair.go': 'texts'}.get(p.replace(D, ''), 'nil')
    b2 = re.sub(r'((?:refs\.)?(?:WriteItemWindows|RepairItemWindowMembership))\(([^,()]+(?:\(\))?, [\w.]*tx), ', lambda m: f'{m.group(1)}({m.group(2)}, {arg}, ', b)
    if p.endswith('refs/window_membership_repair.go'):
        b2 = b2.replace('func RepairItemWindowMembership(ctx context.Context, tx pgx.Tx, kind', 'func RepairItemWindowMembership(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind')
        if 'dispatch/doctext"' not in b2:
            x = '\t"github.com/sjawhar/envoy/internal/dispatch/store"\n'; assert x in b2
            b2 = b2.replace(x, '\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n' + x, 1)
    if b2 != b: files[p] = b2.encode()
for q, v in files.items():
    d = subprocess.run(['gofmt', '-d'], input=v, capture_output=True)
    if d.stdout or d.stderr: sys.exit(q + '\n' + d.stdout.decode()[:1500] + d.stderr.decode())
print(len(files), 'files'); print(git('grep', '-nE', r'(WriteItemWindows|RepairItemWindowMembership)\([^)]*ctx[^)]*tx, (kind|item|Item|refs)', tree(out[0], files), '--', 'packages/envoy', ok=(0, 1)).decode()[:600])
M = merge(Q, K, 'Merge the repairs of #22224 into the checks (INFRA-8402)\n\nA text in which its stored blocks are not found is divided again, so\nthe writer of the windows takes the code that divides texts. Without it\neach index of such a text would owe its windows, and each try of the\nwindows would owe the index.', files)
up['checks'] = M
open(S + '/up.out', 'w').write(''.join(f'{n} {up[n]}\n' for n in ORDER)); print('checks', M)
carry({})
