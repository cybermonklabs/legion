"""alone-beside.py <list> <out dir> db=<database> side=<the program with the change> beside=<the program before it> [texts=12] [rounds=2] [port=18207]: searches for words alone (keywords_only) at a past time through the program itself, five at once. The change reads the documents and the other texts beside each other on two connections.
texts= questions of two to four words of the recorded list, each an hour, six hours, a day and nine days before the newest version of a document, half of them in the project with the most documents. Each program serves in turn; a round is before, change, change, before. Each time: the server's memory emptied and all searches once; once more without counting; then once from memory.
ANSWERS: the bodies of both programs are compared. THE SECOND CONNECTION: the statements that a request sends are told for both; the change must send more, or it never read beside. No word is printed."""
import hashlib, random, statistics as S
from concurrent.futures import ThreadPoolExecutor as Pool

import collections, datetime, json, os, re, signal, subprocess, sys, time, urllib.error, urllib.parse as U, urllib.request
opt = dict(a.split('=', 1) for a in sys.argv[3:]); OUT = sys.argv[2]; out = open(os.path.join(OUT, 'near.jsonl'), 'w'); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DB = opt['db']; dsn = U.urlunsplit(p._replace(path='/' + DB)); side = opt['side']
BIN = opt.get('bin', f'/work/tmp/bins/own{side}.test'); DIR = opt.get('dir', f'/work/tmp/own{side}/packages/envoy/internal/dispatch/api/tests/ztester'); LOG = opt.get('log', os.environ.get('RESTORED', '/work/tmp/restored') + '/server.log'); PORT = int(opt.get('port', 18207)); TIMES, LIMIT = int(opt.get('times', 5)), float(opt.get('limit', 1000)); STOP = os.path.join(OUT, 'stop-serving')
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\x1f'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", g.stderr)[:300], flush=True); sys.exit(2)
    return [l.split('\x1f') for l in g.stdout.split('\n') if l]
def serve(name, BIN=BIN, DIR=DIR):
    if os.path.exists(STOP): os.remove(STOP)
    f = open(os.path.join(OUT, name + '.log'), 'w'); env = dict(os.environ, Z_POOL='48', Z_DB=DB, Z_PORT=str(PORT), Z_NO_QUERIES='1', Z_OWN_BOUND='1', Z_STOP=STOP)
    s = subprocess.Popen([BIN, '-test.v', '-test.timeout', '0', '-test.run', '^TestTesterServe$'], cwd=DIR, env=env, stdout=f, stderr=subprocess.STDOUT, start_new_session=True)
    for _ in range(600):
        try: urllib.request.urlopen(f'http://127.0.0.1:{PORT}/_count', timeout=2); return s
        except OSError: time.sleep(.5)
        if s.poll() is not None: break
    print('PROVES NOTHING: the program does not serve:', ' | '.join(l.strip()[:200] for l in open(f.name, errors='replace') if re.search('panic|FAIL|_test.go:', l))[:900], flush=True); sys.exit(2)
def down(s):
    open(STOP, 'w').close()
    try: s.wait(60)
    except subprocess.TimeoutExpired: os.killpg(s.pid, signal.SIGKILL); s.wait()
LAST = [None]
def ask(route, when, who):
    target = route + ('?' + U.urlencode(dict(as_of=when)) if when else ''); t = time.monotonic()
    try: r = urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{PORT}{target}', headers={'Z-As': who}), timeout=120); code = r.status; body = r.read(); head = r.headers
    except urllib.error.HTTPError as e: code, body, head = e.code, e.read(), e.headers
    ms = (time.monotonic() - t) * 1000; LAST[0] = (code, body)
    try: a = json.loads(body); n = len(a if isinstance(a, list) else a.get('items') or a.get('asks') or [])
    except ValueError: a, n = {}, -1
    return dict(ms=ms, code=code, items=n, bytes=len(body), said=(a.get('code') or a.get('error') or '') if isinstance(a, dict) and code != 200 else '', statements=head.get('Z-Statements', ''))
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = [['z_places']]
SMALL = opt.get('small') == 'yes'
if (psql('show debug_io_direct') or [['']])[0][0] != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql('checkpoint;'); psql(f'select {where[0][0]}.pg_buffercache_evict_all();')
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]
other = opt['beside']; place = lambda n: (opt.get('bin', f'/work/tmp/bins/own{n}.test'), opt.get('dir', f'/work/tmp/own{n}/packages/envoy/internal/dispatch/api/tests/ztester'))
rows = json.load(open(sys.argv[1])); texts = sorted({r['query'] for r in rows if r.get('kinds', 'all') == 'all' and 2 <= len(r['query'].split()) <= 4 and '"' not in r['query'] and '-' not in r['query']}); random.Random(73771).shuffle(texts); texts = texts[:int(opt.get('texts', 12))]
newest = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from public.document_search")[0][0]; most = psql("select a.project_key from public.artifacts a join public.document_search d on d.artifact_id = a.id where a.project_key is not null group by 1 order by count(*) desc limit 1")[0][0]; base = datetime.datetime.fromisoformat(newest.replace('Z', '+00:00')); asked = []
for i, t in enumerate(texts):
    for j, (name, back) in enumerate((('an hour', 3600), ('six hours', 21600), ('a day', 86400), ('nine days', 9 * 86400))): asked.append(dict(n=len(asked), back=name, one=bool((i + j) % 2), target='/api/v1/search/results?' + U.urlencode(dict(q=t, keywords_only='true', as_of=(base - datetime.timedelta(seconds=back)).strftime('%Y-%m-%dT%H:%M:%S.%fZ'), **(dict(project=most) if (i + j) % 2 else {})))))
print(f"DATABASE {DB}: {psql('select count(*), max(version) from public.schema_migrations')[0]} migrations; {len(asked)} searches of {len(texts)} texts, {sum(x['one'] for x in asked)} in one project, five at once", flush=True)
OWN = re.compile(rb'"took_ms":[0-9]+,?|"search_id":"[^"]*",?')  # the two parts of an answer that are its own each time
took = collections.defaultdict(list); bodies = {}; sent = collections.defaultdict(list); pids = collections.defaultdict(list)
def one(x):
    t = time.monotonic()
    try: r = urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{PORT}{x["target"]}', headers={'Z-As': 'alice'}), timeout=120); code, body, head = r.status, OWN.sub(b'', r.read()), r.headers
    except urllib.error.HTTPError as e: code, body, head = e.code, e.read(), e.headers
    return dict(ms=(time.monotonic() - t) * 1000, code=code, body=body, statements=head.get('Z-Statements', ''), spans=head.get('Z-Spans', ''))
def whole(name, how, count):
    with Pool(5) as p: got = list(p.map(one, asked))
    if count:
        for x, g in zip(asked, got):
            took[name, how, x['n']].append(g['ms'] if g['code'] == 200 else 120000.0); sent[name].append(g['statements']); pids[name].append(len({v.split(':')[1] for v in g['spans'].split() if v.count(':') >= 3 and not v.startswith('embed')})); b = (g['code'], hashlib.md5(g['body']).hexdigest()); bodies.setdefault((name, x['n']), set()).add(b); out.write(json.dumps(dict(side=name, how=how, n=x['n'], back=x['back'], one=x['one'], ms=g['ms'], code=g['code'], md5=b[1], bytes=len(g['body']), statements=g['statements'], spans=g['spans'])) + '\n')
            if (name, x['n']) not in whole.kept: whole.kept[name, x['n']] = g['body']
        v = [g['ms'] for g in got]; print(f"PASS {name}, {how}: middle {at(v, .5):.0f}, 95 of 100 {at(v, .95):.0f}, largest {max(v):.0f} ms, over 1 s {sum(a > 1000 for a in v)}, answered 200 {sum(g['code'] == 200 for g in got)} of {len(got)}", flush=True); out.flush()
whole.kept = {}
for turn in range(int(opt.get('rounds', 2))):
    for name in (other, side, side, other):
        s = serve(f'{name}{turn}', *place(name))
        try: emptied(); whole(name, 'emptied', True); whole(name, 'from memory', False); whole(name, 'from memory', True)
        finally: down(s)
for how in ('emptied', 'from memory'):
    for part, pick in (('all', lambda x: True), ('one project', lambda x: x['one']), ('every project', lambda x: not x['one']), ('an hour', lambda x: x['back'] == 'an hour'), ('six hours', lambda x: x['back'] == 'six hours'), ('a day', lambda x: x['back'] == 'a day'), ('nine days', lambda x: x['back'] == 'nine days')):
        xs = [x for x in asked if pick(x)]; b, a = ([S.median(took[n, how, x['n']]) for x in xs] for n in (other, side)); print(f"ALONE, {how}, {part} ({len(xs)}), before -> with two connections: middle {at(b, .5):.0f} -> {at(a, .5):.0f} ({at(a, .5) / at(b, .5):.2f}), 95 of 100 {at(b, .95):.0f} -> {at(a, .95):.0f} ({at(a, .95) / at(b, .95):.2f}), largest {max(b):.0f} -> {max(a):.0f}, over 1 s {sum(v > 1000 for v in b)} -> {sum(v > 1000 for v in a)}, over 2.5 s {sum(v > 2500 for v in b)} -> {sum(v > 2500 for v in a)} | slower by 15 % and 50 ms {sum(y > 1.15 * x and y > x + 50 for x, y in zip(b, a))}, faster {sum(y < x / 1.15 for x, y in zip(b, a))}", flush=True)
def parts(t):
    try: v = json.loads(t); return v if isinstance(v, dict) else {'list': v}
    except ValueError: return {'text': hashlib.md5(t).hexdigest()}
same = sum(bodies[other, x['n']] == bodies[side, x['n']] and len(bodies[side, x['n']]) == 1 for x in asked); keys = collections.Counter()
for x in asked:
    u, v = parts(whole.kept[other, x['n']]), parts(whole.kept[side, x['n']])
    for k in set(u) | set(v): keys[k] += u.get(k) != v.get(k)
count = lambda n: collections.Counter(re.sub(r'[^0-9].*', '', t) for t in sent[n]).most_common(4)
print(f"ANSWERS: {same} of {len(asked)} the same byte for byte, each program steady over its rounds | parts that differ: {', '.join(f'{k} {n}' for k, n in keys.items() if n) or 'none'}", flush=True); print(f"STATEMENTS of a request, count and how often: before {count(other)}, with two connections {count(side)}; one example each: {sent[other][0][:90]} | {sent[side][0][:90]}", flush=True)
two = {n: collections.Counter(pids[n]) for n in (other, side)}; print(f"CONNECTIONS of a request, how many and how often: before {sorted(two[other].items())}, with the change {sorted(two[side].items())}", flush=True)
if not SMALL and sum(k >= 2 and v or 0 for k, v in two[side].items()) < .9 * len(pids[side]): print('PROVES LITTLE: the change read on one connection in more than a tenth of its requests'); sys.exit(2)
sys.exit(0 if same == len(asked) else 1)
