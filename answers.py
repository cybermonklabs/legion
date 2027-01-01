"""answers.py <rows> <out.jsonl> <port> [<earlier out.jsonl>]: the recorded searches by meaning, each asked in six ways that nobody recorded, five at a time: at its own time and earlier ones,
over every project, its own or another one, for every kind of text or for one, with up to 25 results on a page, and up to 50 for one kind. It keeps of each answer whether it came, its hash without the time it took, how many results it has,
and a short hash of each result in their order. With an earlier file it compares the two programs answer by answer. It prints no word of a search and no name of a project."""
import collections, concurrent.futures as cf, datetime as D, hashlib, json, os, random, sys, time, urllib.parse as u
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__))); import rt
rows = [x for x in json.load(open(sys.argv[1])) if x['mode'] == 'meaning' and x.get('as_of')]; out, port = sys.argv[2], int(sys.argv[3]); R = random.Random(7377)
of = lambda x: u.parse_qs(u.urlsplit(x['target']).query).get('project', [None])[0]; by = collections.Counter(filter(None, map(of, rows))); NAMES = sorted(by, key=lambda p: (-by[p], p)); asked = []
at = lambda x, days: (D.datetime.fromisoformat(x['as_of'].replace('Z', '+00:00')) - D.timedelta(days=days)).isoformat().replace('+00:00', 'Z')
for x in rows:
    words = u.parse_qs(u.urlsplit(x['target']).query)['q'][0]
    ways = [(0, None, None), (R.choice((.04, .5, 1, 2)), None, None), (R.choice((5, 9, 20, 40)), None, None), (R.choice((0, .3, 3)), None, 'message'), (R.choice((0, .7, 7)), None, R.choice(('ask', 'issue'))), (R.choice((0, .2, 4, 30)), R.choice(NAMES[:8]), None)]
    for i, (days, project, kind) in enumerate(ways):
        q = dict(q=words, limit=50 if kind else 25) | (dict(project=project) if project else {}) | (dict(kind=kind) if kind else {}); asked.append((f"{x['n']}.{i}", dict(x, target=u.urlsplit(x['target']).path.replace('/results', '') + '/results?' + u.urlencode(q), as_of=at(x, days)), 'one project' if project else kind or 'every kind'))
asked = asked[::int(os.environ.get('ANSWERS_EVERY', 1))]
def one(a):
    key, x, sort = a; g = rt.search(port, x, 0, wait=60); ids, whole = [], g['body']
    if g['status'] == 200:
        d = json.loads(g['body']); d.pop('took_ms', None); d.pop('search_id', None); whole = json.dumps(d, sort_keys=True)
        items = d.get('results', d.get('items', d.get('hits'))); ids = [hashlib.sha256(json.dumps(r, sort_keys=True).encode()).hexdigest()[:10] for r in items]
    return dict(key=key, sort=sort, status=g['status'], degraded=g['degraded'], ms=g['ms'], sha=hashlib.sha256(whole.encode()).hexdigest()[:24], n=len(ids), ids=ids)
t0 = time.time()
with cf.ThreadPoolExecutor(5) as pool: got = list(pool.map(one, asked))
with open(out, 'w') as f: f.writelines(json.dumps(g) + '\n' for g in got)
ms = sorted(g['ms'] for g in got); good = [g for g in got if g['status'] == 200 and not g['degraded']]
print(f"ANSWERS {len(got)} asked five at a time in {time.time() - t0:.0f} s, answered {len(good)}, of them with a result {sum(g['n'] > 0 for g in good)}, full pages {sum(g["n"] >= (50 if g["sort"] in ("message", "ask", "issue") else 25) for g in good)}, not answered or degraded {len(got) - len(good)} | ms middle {ms[len(ms) // 2]}, p95 {ms[int(len(ms) * .95)]}", flush=True)
if len(good) < len(got) * .8: print('PROVES NOTHING: too many gave no answer'); sys.exit(2)
if len(sys.argv) > 4:
    was = {g['key']: g for g in map(json.loads, open(sys.argv[4]))}; both = [(was[g['key']], g) for g in good if g['key'] in was and was[g['key']]['status'] == 200 and not was[g['key']]['degraded']]; other = [(a, b) for a, b in both if a['sha'] != b['sha']]
    for sort in ('every kind', 'message', 'ask', 'issue', 'one project'):
        v = [(a, b) for a, b in both if b['sort'] == sort]; print(f"SAME {sort}: {sum(a['sha'] == b['sha'] for a, b in v)} of {len(v)}, with a result {sum(b['n'] > 0 for _, b in v)}")
    for a, b in other[:20]: k = next((i for i, (p, q) in enumerate(zip(a['ids'], b['ids'])) if p != q), min(a['n'], b['n'])); print(f"DIFFERS {b['key']} {b['sort']}: results {a['n']} and {b['n']}, the first other one at place {k + 1}, the same results {len(set(a['ids']) & set(b['ids']))}")
    print(f"THE TWO PROGRAMS ANSWER THE SAME {len(both) - len(other)} of {len(both)}, with a result {sum(b['n'] > 0 for _, b in both)} | results compared {sum(b['n'] for _, b in both)} | only one of them answered {len(got) - len(both)}"); sys.exit(1 if other else 0)
