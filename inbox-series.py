"""inbox-series.py <not read> <out dir> db=<database> side=<built side> [limit=1000]: the Inbox as version 52 of the Verification asks it: the server's memory is emptied ONCE, then GET /api/v1/inbox and GET /api/v2/me/inbox as the person with the most open asks, five times at an hour, a day, seven days and thirty days back, one after the other. Each is answered 200; of a route's 20 at most one may take over 1 s, and that one is sent again and must then keep it.
The person is counted before the memory is emptied. The program of the base, asked the same way, is the control: it must miss."""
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
def emptied(): psql('checkpoint;'); psql(f'select {where[0][0]}.pg_buffercache_evict_all();')
people = psql("select who, count(*) from (select coalesce(a.asked_of, i.assignee) as who from public.asks a left join public.issues i on i.key = a.issue_key where a.state = 'open') x where who is not null group by 1 order by 2 desc, 1 limit 5") or ([['alice', '0']] if opt.get('small') == 'yes' else []); newest = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from public.document_search")[0][0]
print(f"DATABASE {DB}: {psql('select count(*), max(version) from public.schema_migrations')[0]} migrations; asks {psql(chr(32).join(['select count(*), count(*) filter (where state =', chr(39) + 'open' + chr(39) + ') from public.asks']))[0]} in all and open; the newest document {newest}; open asks of the five with the most {[int(n) for _, n in people]}", flush=True)
if not people: print('PROVES NOTHING: no open ask waits on a person'); sys.exit(2)
ROUTES = ('/api/v1/inbox', '/api/v2/me/inbox'); s = serve('program'); bad = 0
try:
    now = [(ask(ROUTES[1], '', w), w) for w, _ in people]; first, who = max(now, key=lambda x: (x[0]['code'] == 200, x[0]['items'])); base = datetime.datetime.fromisoformat(newest.replace('Z', '+00:00')); emptied(); print(f"SERIES of {side}: the memory is emptied once, the person has {first['items']} entries now", flush=True)
    for route in ROUTES:
        got = []
        for name, back in (('an hour', 3600), ('a day', 86400), ('seven days', 7 * 86400), ('thirty days', 30 * 86400)):
            when = (base - datetime.timedelta(seconds=back)).strftime('%Y-%m-%dT%H:%M:%S.%fZ'); five = [ask(route, when, who) for _ in range(5)]; got += [(name, when, x) for x in five]; print(f"SERIES {side} {route}, {name} back: {' '.join(format(x['ms'], '.0f') for x in five)} ms, codes {sorted({x['code'] for x in five})}, {five[-1]['items']} entries", flush=True)
        over = [(n, w) for n, w, x in got if x['ms'] > LIMIT]; codes = [x['code'] for *_, x in got]; again = [ask(route, w, who)['ms'] for _, w in over]; kept = len(over) <= 1 and all(c == 200 for c in codes) and all(v <= LIMIT for v in again); bad += not kept
        for k, (n, w, x) in enumerate(got): out.write(json.dumps(dict(side=side, route=route, back=n, turn=k + 1, **x)) + '\n')
        out.flush(); print(f"SERIES {side} {route}: {len(over)} of {len(got)} over {LIMIT:.0f} ms, {codes.count(200)} answered 200, sent again {' '.join(format(v, '.0f') for v in again) or 'none'} | {'KEPT' if kept else 'MISSED'}", flush=True)
finally: down(s)
want = opt.get('want', 'kept'); print(f"THE SERIES OF {side}: {'KEPT' if not bad else 'MISSED'}, wanted {want}", flush=True); sys.exit(0 if (not bad) == (want == 'kept') else 1)
