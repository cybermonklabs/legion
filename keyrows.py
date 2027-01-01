import json, sys, urllib.parse as u  # keyrows.py <replay.json> <out.json>, on standard input the issue keys: five searches that name an issue key, made from the shapes of the workload's own rows
rows, keys = json.load(open(sys.argv[1])), sys.stdin.read().split()
if len(keys) < 5: sys.exit(f'PROVES NOTHING: {len(keys)} issue keys')
listed = rows if isinstance(rows, list) else list(rows.values()); kept = []
def like(want): return next(r for r in listed if int(r['n']) <= 1000 and want(r))
def asks(row, q, n):
    path, _, query = row['target'].partition('?'); parts = [(k, v) for k, v in u.parse_qsl(query, keep_blank_values=True)]; name = 'q' if any(k == 'q' for k, _ in parts) else 'query'; was = dict(parts)[name]
    kept.append(dict(row, n=str(n), query=q(was), target=path + '?' + u.urlencode([(k, q(was) if k == name else v) for k, v in parts]))); print(f"KEYROW {n} | {row['mode']} {row['project']} {row['kinds']}, made from row {row['n']} | names {q('…')}")
meaning = like(lambda r: r['mode'] == 'meaning' and r['kinds'] == 'all' and r['project'] == 'none'); own = like(lambda r: r['mode'] == 'meaning' and r['kinds'] == 'all' and r['project'] != 'none'); words = next((r for r in listed if r['mode'] != 'meaning'), meaning)
asks(meaning, lambda q: keys[0], 9001); asks(meaning, lambda q: f'{keys[1]} {q}', 9002); asks(own, lambda q: f'{keys[2].lower()} {q}', 9003); asks(words, lambda q: f'{keys[3]} {keys[4]}', 9004); asks(meaning, lambda q: f'{q} {keys[0].split("-")[0]}-99999999', 9005)
json.dump(kept if isinstance(rows, list) else {r['n']: r for r in kept}, open(sys.argv[2], 'w'))
