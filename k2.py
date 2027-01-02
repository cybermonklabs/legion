"""k2.py <head of #22224>: merges it into the checks branch and carries it up the six."""
import re
from carry import *
K = sys.argv[1]
up = heads(); Q = up['checks']
r = D + 'refs/item_blocks.go'
i = sub(show(Q, r), [
 ('	blocks, windowContext, held, found, err := itemWindowText(ctx, tx, kind, tables, itemID, stored)\n', '	blocks, windowContext, indexed, found, err := itemWindowText(ctx, tx, texts, kind, tables, itemID, stored)\n'),
 ('	if !held || !aligned {\n', '	if !indexed || !aligned {\n'),
 ('func WriteItemWindows(ctx context.Context, tx pgx.Tx, kind ItemKind,', 'func WriteItemWindows(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind,'),
 ('func itemWindowText(ctx context.Context, tx pgx.Tx, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored) (blocks []itemblocks.Block, title string, held, found bool, err error) {', 'func itemWindowText(\n	ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind ItemKind, tables itemTables, itemID string, stored []itemblocks.Stored,\n) (blocks []itemblocks.Block, title string, indexed, found bool, err error) {'),
 ('	var body string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n', '	var body, indexedSum string\n	switch err := tx.QueryRow(ctx, `\n		select t.body, coalesce(i.title, \'\'), coalesce(s.body_sha256, \'\') from `+tables.items+` t\n		left join issues i on i.key = t.issue_key\n		left join `+tables.state+` s on s.`+tables.item+` = t.id\n'),
 ('	`, itemID).Scan(&body, &title); {', '	`, itemID).Scan(&body, &title, &indexedSum); {'),
 ('	blocks, held = blocksAsStored(body, stored)\n	return blocks, title, held, true, nil\n', '	if indexedSum != itemblocks.BodySHA256(body) {\n		return nil, title, false, true, nil\n	}\n	blocks, err = blocksAsStored(ctx, texts, body, stored)\n	return blocks, title, true, true, err\n'),
 ('		if blocks, held := blocksAsStored(body, i.stored); held {\n			return blocks, nil\n		}\n', '		return blocksAsStored(ctx, texts, body, i.stored)\n'),
 ('func blocksAsStored(body string, stored []itemblocks.Stored) ([]itemblocks.Block, bool) {', 'func blocksAsStored(ctx context.Context, texts *doctext.Texts, body string, stored []itemblocks.Stored) ([]itemblocks.Block, error) {'),
 ('	spans, ok := itemblocks.Place(body, hashes)\n	if !ok {\n		return nil, false\n', '	spans, ok := itemblocks.Place(body, hashes)\n	if !ok {\n		return itemblocks.Split(ctx, texts, body)\n'),
 ('			From: span.From, To: span.To,\n		}\n	}\n	return blocks, true\n', '			From: span.From, To: span.To,\n		}\n	}\n	return blocks, nil\n'),
])
s = i.decode()
a = '// with their own text alone. found is false when the item is gone'
j = s.index(a); e = s.index('\n//\n', j)
print('doc was:', s[j:e])
s = s[:j] + a + ', and indexed is false where the\n// index read another body than the stored one.' + s[e:]
base = tree(Q, {r: s.encode()})
out = git('merge-tree', '--write-tree', '--name-only', '--no-messages', Q, K, ok=(0, 1)).decode().split('\n')
print('unresolved by git:', [p for p in out[1:] if p])
t = tree(out[0], {r: s.encode()})
files = {r: s.encode()}
new = {}
for l in git('grep', '-nE', r'(WriteItemWindows|RepairItemWindowMembership)\(', t, '--', 'packages/envoy').decode().split('\n'):
    if l: new.setdefault(l.split(':')[1], None)
for p in new:
    if p == r: continue
    b = git('show', f'{t}:{p}').decode()
    arg = {'docs/block_index.go': 's.texts', 'docs/window_membership_repair.go': '@', 'refs/window_membership_repair.go': 'texts'}.get(p.replace(D, ''), 'nil')
    def put(m):
        return m.group(0) if m.group(0).startswith('func ') else f'{m.group(1)}({m.group(2)}, {arg}, '
    b2 = re.sub(r'((?:refs\.)?(?:WriteItemWindows|RepairItemWindowMembership))\(([^,()]+(?:\(\))?, [\w.]*tx), ', put, b)
    b2 = b2.replace('func RepairItemWindowMembership(ctx, texts, ', 'func RepairItemWindowMembership(ctx, ')
    if p.endswith('refs/window_membership_repair.go'):
        b2 = b2.replace('func RepairItemWindowMembership(ctx context.Context, tx pgx.Tx, kind', 'func RepairItemWindowMembership(ctx context.Context, tx pgx.Tx, texts *doctext.Texts, kind')
        if 'dispatch/doctext"' not in b2:
            b2 = b2.replace('\t"github.com/sjawhar/envoy/internal/dispatch/store"\n', '\t"github.com/sjawhar/envoy/internal/dispatch/doctext"\n\t"github.com/sjawhar/envoy/internal/dispatch/store"\n', 1)
    if b2 != b: files[p] = b2.encode()
if '--look' in sys.argv:
    for p, v in files.items():
        if p != r:
            old = git('show', f'{t}:{p}').decode().split('\n')
            for x, y in zip(old, v.decode().split('\n')):
                if x != y: print(p.replace(D, ''), '|', y.strip()[:150]); break
    w = git('show', f'{t}:{D}docs/window_membership_repair.go').decode()
    k = w.index('RepairItemWindowMembership'); print(w[max(0, k-1400):k+100])
    sys.exit()
M = merge(Q, K, 'Merge the repairs of #22224 into the checks (INFRA-8402)\n\nA text whose stored blocks cannot be found is divided again, so the\nwriter of the windows takes the code that divides texts. Without it\neach index of such a text would owe its windows, and each try of the\nwindows would owe the index.', files)
up['checks'] = M
open(S + '/up.out', 'w').write(''.join(f'{n} {up[n]}\n' for n in ORDER))
