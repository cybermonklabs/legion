"""differs.py <port of the reference> <port of the head> <targets.json> <replay.json or none> <out.jsonl>: every answer of the two, field by field: which differ, where in the answer, and in how many. It judges nothing and leaves nothing out but the time and the id that each search has of its own."""
import collections, json, sys, urllib.parse as u, urllib.request as r
A, B, targets, replay, out = sys.argv[1], sys.argv[2], json.load(open(sys.argv[3])), sys.argv[4], open(sys.argv[5], 'w')
def get(port, path, wait=None):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice', **({} if wait is None else {'Z-Embed': str(wait)})}), timeout=900) as a: return a.status, a.read().decode()
    except r.HTTPError as e: return e.code, e.read().decode()
def walk(a, b, at, found):
    if type(a) is not type(b): found.append((at, f'{type(a).__name__} there, {type(b).__name__} here', str(a)[:60], str(b)[:60]))
    elif isinstance(a, dict):
        for k in sorted(set(a) | set(b)):
            if k in ('took_ms', 'search_id'): continue
            if k not in b: found.append((f'{at}.{k}', 'the reference alone has it', str(a[k])[:60], ''))
            elif k not in a: found.append((f'{at}.{k}', 'the head alone has it', '', str(b[k])[:60]))
            else: walk(a[k], b[k], f'{at}.{k}', found)
    elif isinstance(a, list):
        if len(a) != len(b): found.append((at, 'another number', str(len(a)), str(len(b))))
        for x, y in zip(a, b): walk(x, y, at + '[]', found)
    elif a != b: found.append((at, 'another value', str(a)[:60], str(b)[:60]))
kinds = {'list': [(t['target'], None) for t in targets]}
keys = list(dict.fromkeys(i['key'] for t in targets[:12] for i in (lambda x: x if isinstance(x, list) else x.get('items', x.get('issues', [])))(json.loads(get(A, t['target'])[1])) if isinstance(i, dict) and 'key' in i))[:12]; at = dict(u.parse_qsl(targets[0]['target'].split('?')[1]))['as_of']; q = '?' + u.urlencode({'as_of': at})
kinds.update({'one issue': [(f'/api/v1/issues/{k}{q}', None) for k in keys], 'comments': [(f'/api/v1/issues/{k}/comments{q}', None) for k in keys], 'results': [(f'/api/v1/issues/{k}/results{q}', None) for k in keys], 'open asks': [(f'/api/v1/asks/open{q}&project={u.quote(p)}', None) for p in dict.fromkeys(k.rsplit('-', 1)[0] for k in keys)], 'inbox': [(f'/api/v2/me/inbox{q}', None)]})
if replay != 'none': kinds['search'] = [(x['target'] + '&' + u.urlencode({'as_of': x['as_of']}), 0) for x in json.load(open(replay))]
for kind, reads in kinds.items():
    alike, tally, example, odd = 0, collections.Counter(), {}, collections.Counter()
    for path, wait in reads:
        (sa, a), (sb, b) = get(A, path, wait), get(B, path, wait); found = []
        if sa != sb: found.append(('status', 'another value', str(sa), f'{sb} {b[:80]}'))
        elif a != b:
            try: walk(json.loads(a), json.loads(b), '', found)
            except ValueError: found.append(('body', 'no JSON', a[:60], b[:60]))
            if not found and kind != 'search': found.append(('body', 'the same values in other bytes', '', ''))
        alike += not found; odd[sa] += 1
        for key in {(f[0], f[1]) for f in found}: tally[key] += 1; example.setdefault(key, (path[:170], *next(f[2:] for f in found if f[:2] == key)))
        if found: out.write(json.dumps(dict(kind=kind, path=path, found=found[:400])) + '\n')
    print(f'DIFFERS {kind}: {alike} of {len(reads)} answers alike, status {dict(odd)}', flush=True)
    for (where, how), n in tally.most_common(25): p, x, y = example[(where, how)]; print(f'DIFFERS   {where or "the answer"} | {how} | in {n} answers | first: reference {x!r}, head {y!r} | {p}', flush=True)
