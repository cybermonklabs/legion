"""look.py take <port> <rows.json> <places.json> <out.jsonl> <state> | sum <out.jsonl>: the searches by words alone at a past time, one at a time, with the vectors of the replaced issue versions whole or narrowed."""
import collections, hashlib, json, re, sys, urllib.parse as u, urllib.request as r
if sys.argv[1] in ('take', 'pair'):
    port, rows, places, out, state = sys.argv[2], json.load(open(sys.argv[3])), json.load(open(sys.argv[4])), open(sys.argv[5], 'a'), sys.argv[6]; asked = []
    for row in rows:
        if row['kinds'] not in ('all', 'issue') and 'issue' not in row['kinds'].split(','): continue
        path, _, query = row['target'].partition('?'); kept = [(k, v) for k, v in u.parse_qsl(query, keep_blank_values=True) if k != 'keywords_only']; named = lambda kinds: path + '?' + u.urlencode([('keywords_only', 'true')] + [(k, v) for k, v in kept if k != 'kind'] + kinds)
        asked += [('planted, its kinds', row['n'], named([(k, v) for k, v in kept if k == 'kind']), row['as_of']), ('planted, issues alone', row['n'], named([('kind', 'issue')]), row['as_of'])]
    words = json.loads(r.urlopen(f'http://127.0.0.1:{port}/_queries').read()); print('LOOK queries of real words:', len(words or [])); words or sys.exit('PROVES NOTHING: the server has no queries of real words')
    for q in words[:12]:
        for name in ('early', 'middle', 'recent'):
            for kind in ('', '&kind=issue'): asked.append((f"real words, {name}, {'issues alone' if kind else 'every kind'}", q, '/api/v1/search/results?keywords_only=true&limit=50&q=' + u.quote(q) + kind, places['times'][name]))
    if state == 'show': print(json.dumps(asked)); sys.exit(0)
    if sys.argv[1] == 'pair':  # pair <port of the whole> <rows> <places> <out> <port of the narrowed>: each search of both in turns, and of the whole a second time, which shows the noise
        took, total, unlike, mid = collections.defaultdict(lambda: collections.defaultdict(list)), {}, set(), lambda v: sorted(v)[len(v) // 2]
        for turn in range(9):
            for one in asked:
                group, n, target, at = one; key = (group, n, at); names = ['whole', 'narrowed', 'whole again']; names = names[turn % 3:] + names[:turn % 3]; shas = set()
                for name in names:
                    with r.urlopen(f"http://127.0.0.1:{state if name == 'narrowed' else port}{target}&" + u.urlencode({'as_of': at}), timeout=60) as a: body, ms = a.read().decode(), float(a.headers['Z-Elapsed'])
                    shas.add(re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body)); total[key] = json.loads(body).get('total') or 0
                    if turn: took[key][name].append(ms)
                    out.write(json.dumps(dict(turn=turn, group=group, n=n, at=at, name=name, ms=ms, total=total[key])) + '\n')
                if len(shas) > 1: unlike.add(key)
        print(f'PAIR {len(took)} searches, 8 turns counted, {len(unlike)} answer otherwise once narrowed')
        more = lambda k, name: mid(took[k][name]) - mid(took[k]['whole'])
        for group in [g for g in dict.fromkeys(k[0] for k in took)] + ['']:
            held = [k for k in took if k[0] == group or not group]; s = lambda name: sum(mid(took[k][name]) for k in held); print(f"PAIR {group or 'all'}, {len(held)} searches, texts found median {mid([total[k] for k in held])} most {max(total[k] for k in held)}: whole {s('whole'):.0f} ms, narrowed {s('narrowed'):.0f} ms ({100 * (s('narrowed') / s('whole') - 1):+.1f}%), whole again {s('whole again'):.0f} ms ({100 * (s('whole again') / s('whole') - 1):+.1f}%); slower narrowed in {sum(more(k, 'narrowed') > 0 for k in held)}, slower whole again in {sum(more(k, 'whole again') > 0 for k in held)}")
        for name in ('narrowed', 'whole again'):
            some = [(total[k], more(k, name)) for k in took if 'issues alone' in k[0]]; c = len(some); mx, my = sum(x for x, _ in some) / c, sum(y for _, y in some) / c; vx = sum((x - mx) ** 2 for x, _ in some); print(f"PAIR issues alone, {name}: {my:+.2f} ms on average, {1000 * sum((x - mx) * (y - my) for x, y in some) / vx if vx else 0:+.2f} ms for each 1,000 issues found")
        for k in sorted(took, key=lambda k: -more(k, 'narrowed'))[:6]: print(f"PAIR most added: {k[0]}, {k[1]}: {more(k, 'narrowed'):+.1f} ms, whole again {more(k, 'whole again'):+.1f} ms, {total[k]} texts, whole {mid(took[k]['whole']):.0f} ms")
        sys.exit(bool(unlike))
    bad = 0
    for turn in range(6):
        for group, n, target, at in asked:
            try:
                with r.urlopen(f'http://127.0.0.1:{port}{target}&' + u.urlencode({'as_of': at}), timeout=60) as a: body, ms, status = a.read().decode(), float(a.headers['Z-Elapsed']), a.status
            except r.HTTPError as e: body, ms, status = e.read().decode(), 0, e.code
            body = re.sub(r'"took_ms":[0-9]+,?|"search_id":"[^"]*",?', '', body); found = re.search(r'"total":([0-9]+)', body); bad += status != 200
            if status != 200 and bad < 4: print('BAD', status, target[:200], body[:200])
            out.write(json.dumps(dict(state=state, turn=turn, group=group, n=n, at=at, ms=ms, status=status, total=found and int(found[1]), sha=hashlib.sha256(body.encode()).hexdigest()[:16])) + '\n')
    print(f'LOOK {state}: {len(asked)} searches, 6 turns, {bad} failed'); sys.exit(bad > 0)
mid = lambda v: sorted(v)[len(v) // 2]; took, total, shas = collections.defaultdict(lambda: collections.defaultdict(list)), {}, collections.defaultdict(set); states = []
for one in map(json.loads, open(sys.argv[2])):
    key = (one['group'], one['n'], one['at']); shas[key].add(one['sha']); total[key] = one['total']; one['state'] in states or states.append(one['state'])
    if one['turn']: took[key][one['state']].append(one['ms'])
print(f"LOOK answers: {sum(len(s) == 1 for s in shas.values())} of {len(shas)} searches answer the same in every turn of every state; others {[k for k, s in shas.items() if len(s) != 1][:5]}")
for group in dict.fromkeys(k[0] for k in took):
    held = [k for k in took if k[0] == group]; print(f"LOOK {group}, {len(held)} searches, texts found median {mid([total[k] or 0 for k in held])} most {max(total[k] or 0 for k in held)}: " + '; '.join(f"{s} sum of medians {sum(mid(took[k][s]) for k in held):.0f} ms, slowest {max(mid(took[k][s]) for k in held):.0f}" for s in states))
whole, narrow = [s for s in states if s.startswith('whole')], [s for s in states if s.startswith('narrow')]; more = {k: mid([x for s in narrow for x in took[k][s]]) - mid([x for s in whole for x in took[k][s]]) for k in took}
for k in sorted(more, key=lambda k: -more[k])[:12]: print(f"LOOK most added: {k[0]}, {k[1]}: {more[k]:+.1f} ms, {total[k]} texts found, {({s: mid(took[k][s]) for s in states})}")
some = [(total[k] or 0, more[k]) for k in more if 'issues alone' in k[0]]; n = len(some); mx, my = sum(x for x, _ in some) / n, sum(y for _, y in some) / n; vx = sum((x - mx) ** 2 for x, _ in some); slope = sum((x - mx) * (y - my) for x, y in some) / vx if vx else 0
print(f"LOOK of {n} searches of issues alone: {my:+.2f} ms on average, {slope * 1000:+.1f} ms for each 1,000 issues found, by a straight line")
