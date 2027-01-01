"""one.py <replay.json> <out.jsonl> <trial.pair> <name=port> <name=port> [...]: named searches one at a time, the programs in turn, six counted rounds after one that is not.
Lines of the trial: "rows 25,105" names searches; "every 14" adds each fourteenth that is not named; "leave 3" adds searches that only leave words out, made from the left-out words of the recorded ones.
The rule for the named ones and the fourteenths: the median of second / first over all pairs is at most 1.03, and none is slower in all six rounds and by more than 5 in 100 at its median."""
import collections, hashlib, json, os, re, statistics as st, sys, urllib.parse as u
import rt
rows, out, trial = {str(x['n']): x for x in json.load(open(sys.argv[1]))}, open(sys.argv[2], 'w'), dict(l.split(' ', 1) for l in open(sys.argv[3]).read().splitlines() if ' ' in l and not l.startswith('ask '))
who = [(x.split('=')[0], int(x.split('=')[1])) for x in sys.argv[4:]]; own = sorted((n for n, x in rows.items() if rt.real(x) and x['target'].split('?')[0] in ('/api/v1/search', '/api/v1/search/results')), key=int); Q = []
for n in trial.get('rows', '').split(','):
    if n.strip(): Q.append(('named', n.strip(), rows[n.strip()]))
step = int(trial.get('every', 0)); taken = {n for _, n, _ in Q}
for i in range(step - 1, len(own), step) if step else ():
    n = next((x for x in own[i:] + own[:i] if x not in taken), None)
    if n is None: break
    taken.add(n); Q.append(('every', n, rows[n]))
left = {}
for n in own:
    path, _, query = rows[n]['target'].partition('?'); p = dict(u.parse_qsl(query))
    for word in re.findall(r'(?<!\S)-\w+(?!\S)', p.get('q', '')): left.setdefault(word, (n, path, p))
for i, (word, (n, path, p)) in enumerate(list(left.items())[:int(trial.get('leave', 0))]):
    Q.append(('leave', f'word left out {i + 1} in row {n}', dict(rows[n], mode='words', target=path + '?' + u.urlencode({'limit': 50, 'keywords_only': 'true', 'q': word, **({'project': p['project']} if 'project' in p else {})}))))
for n in trial.get('pages', '').split(','):
    if n.strip():
        for offset in (25, 50, 75, 90): Q.append(('page', f'{n.strip()} from {offset}', dict(rows[n.strip()], target=rows[n.strip()]['target'] + f'&limit=25&offset={offset}')))
once = trial.get('once', '').split(); limit = dict(x.split('=') for x in trial.get('faster', '').split())
print(f'ONE {len(Q)} searches: named {[n for g, n, _ in Q if g == "named"]}, every {[n for g, n, _ in Q if g == "every"]}, only words left out {sum(g == "leave" for g, _, _ in Q)} of {trial.get("leave", 0)} wanted; programs {who}', flush=True)
D = collections.defaultdict(lambda: collections.defaultdict(list)); H = collections.defaultdict(lambda: collections.defaultdict(set)); W = collections.Counter(); HITS = collections.defaultdict(dict)
for turn in range(1 + int(trial.get('rounds', 6))):
    for i, (group, n, row) in enumerate(Q):
        k = (turn + i) % len(who)
        for name, port in who[k:] + who[:k]:
            if turn and name in once: continue
            a = rt.search(port, row, wait=60); sha = hashlib.sha256(rt.plain(a['body']).encode()).hexdigest()[:12]
            try: body = json.loads(a['body']); hits, total, top = len(body.get('results', [])), body.get('total'), [f"{h.get('kind')} {h.get('id')}" for h in body.get('results', [])]
            except ValueError: hits, total, top = -1, None, []
            id = re.search(r'"search_id":"([^"]*)"', a['body']); HITS[group, n][name] = hits
            if turn: D[group, n][name].append((a['ms'], a['status'], a['degraded']))
            if a['status'] == 200 and not a['degraded']: H[group, n][name].add(sha)
            W[name, a['status'], a['degraded']] += 1; out.write(json.dumps(dict(group=group, n=n, turn=turn, server=name, ms=a['ms'], status=a['status'], degraded=a['degraded'], sha=sha, hits=hits, total=total, **({'top': top} if 'named' in row else {}), search=id and id.group(1), statements=a['statements'])) + '\n')
    if turn == 0 and os.environ.get('AFTER_FIRST') and (out.flush() or os.system(os.environ['AFTER_FIRST'])): print('PROVES NOTHING: the command after the first round failed', flush=True)
out.flush(); first = who[0][0]
for other, _ in who[1:]:
    every, bad, unlike = [], [], []
    if other in once or first in once:
        for key in H: unlike += [] if H[key][first] == H[key][other] and len(H[key][first]) == 1 else [key[1]]
        print(f"SAME {other} beside {first}: {len(H)} searches, {sum(max(v.values()) > 0 for v in HITS.values())} with a hit, unlike or unsteady: {unlike or 'none'}"); continue
    for key, v in D.items():
        pairs = list(zip(v[first], v[other])); share = [b[0] / max(a[0], 1) for a, b in pairs]; slower = sum(b[0] > a[0] for a, b in pairs); m = st.median(share); same = H[key][first] == H[key][other] and len(H[key][first]) == 1
        if key[0] != 'leave': every += share; bad += [(key[1], round(m, 3))] if slower == len(pairs) and m > 1.05 else []; unlike += [] if same else [key[1]]
        print(f"ONE {key[0]} {key[1]}: {other} / {first} {m:.3f}, slower in {slower} of {len(pairs)}, medians {st.median(a[0] for a, _ in pairs):.0f} and {st.median(b[0] for _, b in pairs):.0f} ms, one answer at both: {same} | " + ' '.join(f"{a[0]}{'' if a[1] == 200 else '*' + str(a[1])}/{b[0]}{'' if b[1] == 200 else '*' + str(b[1])}" for a, b in pairs))
    if every and os.environ.get('OWN'): print(f'PAIRS {other} beside {first}: {len(every)} pairs, median {st.median(every):.3f}; the agreed rule is judged at the end'); every = []
    if every: print(f"RULE {other} beside {first}: {len(every)} pairs, median {st.median(every):.3f} (at most 1.03), slower in all rounds by over 5 in 100: {bad or 'none'}, unlike or unsteady answers: {unlike or 'none'}: {'HOLDS' if st.median(every) <= 1.03 and not bad and not unlike else 'DOES NOT HOLD'}")
    for n, need in limit.items():
        gain = [a[0] - b[0] for a, b in zip(D['named', n][first], D['named', n][other])]
        print(f"FASTER {n}: {other} is {st.median(gain):.0f} ms faster than {first} in the median of {len(gain)} pairs, from {min(gain)} to {max(gain)}, wanted {need}: {'YES' if st.median(gain) >= float(need) else 'NO'}")
    for group in sorted({g for g, _ in H}): keys = [k for k in H if k[0] == group]; print(f"ANSWERS {group}: {len(keys)} searches, {sum(max(HITS[k].values()) > 0 for k in keys)} with a hit, {sum(H[k][first] != H[k][other] or len(H[k][first]) != 1 for k in keys)} unlike or unsteady between {first} and {other}")
print('ONE statuses, the uncounted round too:', {f"{a} {b}{' degraded' if c else ''}": v for (a, b, c), v in W.items()})
