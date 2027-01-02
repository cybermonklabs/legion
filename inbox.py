"""inbox.py <not read> <out dir> db=<database> side=<built side> [times=5] [limit=1000] [log=<server log>] [dir=<where the program runs>] [bin=<program>]: a person's Inbox at a past time.
It starts the built program on the database and asks GET /api/v1/inbox, which answers every open ask, and GET /api/v2/me/inbox as the person on whom the most open asks wait (asked_of, else the assignee of the issue), at an hour, a day, seven days and thirty days before the newest version of a document (planted events can be later), each <times> times in a row. Before each row of requests the server's memory is emptied, so the first of them reads from disk.
Kept: each answer is 200 within <limit> ms. Then the slowest request is asked once more with auto_explain, and its slowest statements are told with their plans; that request's own time does not count."""
import collections, datetime, json, os, re, signal, subprocess, sys, time, urllib.error, urllib.parse as U, urllib.request
opt = dict(a.split('=', 1) for a in sys.argv[3:]); OUT = sys.argv[2]; out = open(os.path.join(OUT, 'near.jsonl'), 'w'); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); DB = opt['db']; dsn = U.urlunsplit(p._replace(path='/' + DB)); side = opt['side']
BIN = opt.get('bin', f'/work/tmp/bins/own{side}.test'); DIR = opt.get('dir', f'/work/tmp/own{side}/packages/envoy/internal/dispatch/api/tests/ztester'); LOG = opt.get('log', os.environ.get('RESTORED', '/work/tmp/restored') + '/server.log'); PORT = int(opt.get('port', 18207)); TIMES, LIMIT = int(opt.get('times', 5)), float(opt.get('limit', 1000)); STOP = os.path.join(OUT, 'stop-serving')
def psql(text):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\x1f'], input=text, capture_output=True, text=True)
    if g.returncode: print('PROVES NOTHING: a statement failed:', re.sub(r"'[^']{24,}'", "'…'", g.stderr)[:300], flush=True); sys.exit(2)
    return [l.split('\x1f') for l in g.stdout.split('\n') if l]
def serve(name):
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
def ask(route, when, who):
    target = route + ('?' + U.urlencode(dict(as_of=when)) if when else ''); t = time.monotonic()
    try: r = urllib.request.urlopen(urllib.request.Request(f'http://127.0.0.1:{PORT}{target}', headers={'Z-As': who}), timeout=120); code = r.status; body = r.read(); head = r.headers
    except urllib.error.HTTPError as e: code, body, head = e.code, e.read(), e.headers
    ms = (time.monotonic() - t) * 1000
    try: a = json.loads(body); n = len(a if isinstance(a, list) else a.get('items') or a.get('asks') or [])
    except ValueError: a, n = {}, -1
    return dict(ms=ms, code=code, items=n, bytes=len(body), said=(a.get('code') or a.get('error') or '') if isinstance(a, dict) and code != 200 else '', statements=head.get('Z-Statements', ''))
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = [['z_places']]
def emptied(): psql('checkpoint;'); psql(f'select {where[0][0]}.pg_buffercache_evict_all();')
people = psql("select who, count(*) from (select coalesce(a.asked_of, i.assignee) as who from public.asks a left join public.issues i on i.key = a.issue_key where a.state = 'open') x where who is not null group by 1 order by 2 desc, 1 limit 5") or ([['alice', '0']] if opt.get('small') == 'yes' else []); newest = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from public.document_search")[0][0]
print(f"DATABASE {DB}: {psql('select count(*), max(version) from public.schema_migrations')[0]} migrations; asks {psql(chr(32).join(['select count(*), count(*) filter (where state =', chr(39) + 'open' + chr(39) + ') from public.asks']))[0]} in all and open; the newest document {newest}; open asks of the five with the most {[int(n) for _, n in people]}", flush=True)
if not people: print('PROVES NOTHING: no open ask waits on a person'); sys.exit(2)
ROUTES = ('/api/v1/inbox', '/api/v2/me/inbox'); s = serve('program'); held = []
try:
    now = [(ask(ROUTES[1], '', w), w) for w, _ in people]; first, who = max(now, key=lambda x: (x[0]['code'] == 200, x[0]['items'])); every = ask(ROUTES[0], '', who); print(f"THE PERSON: number {[w for w, _ in people].index(who) + 1} of these; now {ROUTES[1]} answers the person {first['items']} entries (the five: {[x['items'] for x, _ in now]}, codes {[x['code'] for x, _ in now]}), {ROUTES[0]}, which holds every open ask, {every['items']} entries, code {every['code']}", flush=True)
    if first['code'] != 200 or every['code'] != 200 or every['items'] < 1 or first['items'] < 1 and opt.get('small') != 'yes': print('PROVES NOTHING: no Inbox with an entry in it'); sys.exit(2)
    base = datetime.datetime.fromisoformat(newest.replace('Z', '+00:00')); bad = 0
    for route in ROUTES:
        for name, back in (('an hour', 3600), ('a day', 86400), ('seven days', 7 * 86400), ('thirty days', 30 * 86400)):
            when = (base - datetime.timedelta(seconds=back)).strftime('%Y-%m-%dT%H:%M:%S.%fZ'); emptied(); got = [ask(route, when, who) for _ in range(TIMES)]; held.append((route, name, when, got)); over = [x for x in got if x['code'] != 200 or x['ms'] > LIMIT]; bad += bool(over)
            for k, x in enumerate(got): out.write(json.dumps(dict(route=route, back=name, turn=k + 1, **x)) + '\n')
            out.flush(); print(f"INBOX {route}, {name} ago: {' '.join(format(x['ms'], '.0f') for x in got)} ms (the first from emptied memory) | codes {sorted({x['code'] for x in got})} {sorted({x['said'] for x in got} - {''})} | {got[-1]['items']} entries, {got[-1]['bytes'] / 1024:.0f} kB | {'KEPT' if not over else f'MISSED in {len(over)} of {len(got)}'}", flush=True)
    for k in (False, True): v = [x['ms'] for *_, got in held for x in (got[1:] if k else got[:1])]; print(f"ALL {'after the first' if k else 'first, from emptied memory'}: largest {max(v):.0f} ms, over {LIMIT:.0f} ms {sum(y > LIMIT for y in v)} of {len(v)}", flush=True)
    print(f"THE INBOX AT A PAST TIME, EACH ANSWER 200 WITHIN {LIMIT:.0f} ms: {'YES' if not bad else f'NO, {bad} of {len(held)} rows of requests miss'}", flush=True)
finally: down(s)
# THE PLANS of the slowest request of each route
psql(f"alter database {DB} set session_preload_libraries = 'auto_explain';"); psql(f"alter database {DB} set auto_explain.log_min_duration = 20; alter database {DB} set auto_explain.log_analyze = on; alter database {DB} set auto_explain.log_buffers = on; alter database {DB} set auto_explain.log_format = 'json'; alter database {DB} set auto_explain.log_parameter_max_length = 0; alter database {DB} set track_io_timing = on;")
def walk(n, depth=0):
    yield n, depth
    for c in n.get('Plans', []): yield from walk(c, depth + 1)
try:
    s = serve('explained')
    try:
        for route in ROUTES:
            _, name, when, got = max((h for h in held if h[0] == route), key=lambda h: max(x['ms'] for x in h[3])); emptied(); at = os.path.getsize(LOG); x = ask(route, when, who); time.sleep(1); text = open(LOG, errors='replace'); text.seek(at); text = text.read(); plans = []
            for m in re.finditer(r'duration: ([\d.]+) ms  plan:\n', text):
                try: plan, _ = json.JSONDecoder().raw_decode(text[m.end():].lstrip()); plans.append((float(m.group(1)), plan))
                except ValueError: print('  a plan of', m.group(1), 'ms could not be read')
            plans.sort(key=lambda v: -v[0]); print(f"PLANS {route}, {name} ago, with auto_explain and from emptied memory: {x['ms']:.0f} ms, {len(plans)} statements over 20 ms, together {sum(v for v, _ in plans):.0f} ms", flush=True)
            for ms, plan in plans[:3]:
                out.write(json.dumps(dict(route=route, back=name, plan_ms=ms, plan=plan)) + '\n'); words = re.sub(r'\s+', ' ', plan.get('Query Text', '')); top = plan['Plan']; print(f"  STATEMENT of {ms:.0f} ms, blocks {top.get('Shared Hit Blocks', 0) + top.get('Shared Read Blocks', 0):,}, {top.get('Shared Read Blocks', 0):,} of them from disk in {top.get('Shared I/O Read Time', 0):.0f} ms, rows {top.get('Actual Rows')}: {words[:260]}", flush=True)
                nodes = sorted(((n['Actual Total Time'] * n['Actual Loops'] - sum(c['Actual Total Time'] * c['Actual Loops'] for c in n.get('Plans', [])), n) for n, _ in walk(top)), key=lambda v: -v[0])[:6]
                for own, n in nodes: print(f"    {own:.0f} ms of its own: {n['Node Type']} {n.get('Relation Name', '')} {n.get('Index Name', '')} {n.get('Function Name', '')} {n.get('CTE Name', '')} | rows {n['Actual Rows']} x {n['Actual Loops']} loops, expected {n['Plan Rows']}, removed {n.get('Rows Removed by Filter', 0)} | blocks {n.get('Shared Hit Blocks', 0) + n.get('Shared Read Blocks', 0):,} | {str(n.get('Index Cond') or n.get('Recheck Cond') or n.get('Filter') or n.get('Hash Cond') or '')[:170]}", flush=True)
            out.flush()
    finally: down(s)
finally: psql(''.join(f'alter database {DB} reset {v};' for v in ('session_preload_libraries', 'auto_explain.log_min_duration', 'auto_explain.log_analyze', 'auto_explain.log_buffers', 'auto_explain.log_format', 'auto_explain.log_parameter_max_length', 'track_io_timing')))
sys.exit(0)
