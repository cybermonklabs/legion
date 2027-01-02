"""inbox-plans.py <not read> <out dir> db=<database> side=<built side>: which steps of the Inbox bring in the pages, when its first read at a past time comes from disk. GET /api/v1/inbox as the person with the most open asks, in the series' order: memory emptied once, an hour back, then a day back; after that once more with memory emptied before the day back.
Each statement of the request is explained by the server itself (auto_explain), and its pages from disk are summed by table and index and told for its largest steps. A request's own time with the explaining is not its time without."""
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
ROUTE = '/api/v1/inbox'; NAMES = {'session_preload_libraries': "'auto_explain'", 'auto_explain.log_min_duration': '2', 'auto_explain.log_analyze': 'on', 'auto_explain.log_buffers': 'on', 'auto_explain.log_format': "'json'", 'auto_explain.log_parameter_max_length': '0', 'track_io_timing': 'on'}
def walk(n, sub=''):
    sub = n.get('Subplan Name') or sub; yield n, sub
    for c in n.get('Plans', []): yield from walk(c, sub)
s = serve('first')
try: now = [(ask('/api/v2/me/inbox', '', w), w) for w, _ in people]; first, who = max(now, key=lambda x: (x[0]['code'] == 200, x[0]['items'])); base = datetime.datetime.fromisoformat(newest.replace('Z', '+00:00'))
finally: down(s)
psql('set statement_timeout = 0; ' + ' '.join(f'alter database {DB} set {k} = {v};' for k, v in NAMES.items()))
try:
    s = serve('explained')
    try:
        for clear, name, back in ((True, 'an hour', 3600), (False, 'a day', 86400), (True, 'a day, by itself', 86400)):
            if clear: emptied()
            when = (base - datetime.timedelta(seconds=back)).strftime('%Y-%m-%dT%H:%M:%S.%fZ'); at = os.path.getsize(LOG); x = ask(ROUTE, when, who); time.sleep(1.5); text = open(LOG, errors='replace'); text.seek(at); text = text.read(); plans = []
            for m in re.finditer(r'duration: ([\d.]+) ms  plan:\n', text):
                try: plan, _ = json.JSONDecoder().raw_decode(text[m.end():].lstrip()); plans.append((float(m.group(1)), plan))
                except ValueError: print('  a plan of', m.group(1), 'ms could not be read')
            pages = collections.defaultdict(lambda: [0, 0.0, 0, 0]); steps = []
            for k, (ms, plan) in enumerate(sorted(plans, key=lambda v: -v[0])):
                for n, sub in walk(plan['Plan']):
                    kids = n.get('Plans', []); own = lambda key: n.get(key, 0) - sum(c.get(key, 0) for c in kids); r, io = own('Shared Read Blocks'), own('Shared I/O Read Time'); e = pages[n.get('Relation Name', '-'), n.get('Index Name', '')]; e[0] += max(r, 0); e[1] += max(io, 0); e[2] += n['Actual Loops'] if n.get('Relation Name') or n.get('Index Name') else 0; e[3] += max(own('Shared Hit Blocks'), 0)
                    steps.append((r, io, k + 1, sub, n))
            print(f"REQUEST {name} back, memory {'emptied before it' if clear else 'as the read before it left it'}: {x['ms']:.0f} ms with the explaining, code {x['code']}, {x['items']} entries | {len(plans)} statements over 2 ms, together {sum(v for v, _ in plans):.0f} ms, {sum(p['Plan'].get('Shared Read Blocks', 0) for _, p in plans):,} blocks from disk in {sum(p['Plan'].get('Shared I/O Read Time', 0) for _, p in plans):.0f} ms", flush=True)
            for k, (ms, plan) in enumerate(sorted(plans, key=lambda v: -v[0])[:4]): top = plan['Plan']; print(f"  STATEMENT {k + 1}: {ms:.0f} ms, from disk {top.get('Shared Read Blocks', 0):,} blocks in {top.get('Shared I/O Read Time', 0):.0f} ms, hit {top.get('Shared Hit Blocks', 0):,} | " + re.sub(r'\s+', ' ', plan.get('Query Text', ''))[:120], flush=True)
            for (t, i), (r, io, loops, hit) in sorted(pages.items(), key=lambda v: -v[1][0])[:10]: print(f"  PAGES {t} {i or '(no index)'}: {r:,} from disk in {io:.0f} ms, hit {hit:,}, {loops:,} loops", flush=True)
            for r, io, k, sub, n in sorted(steps, key=lambda v: -v[0])[:8]: print(f"  STEP of statement {k}, {r:,} blocks from disk in {io:.0f} ms: {n['Node Type']} {n.get('Relation Name', '')} {n.get('Index Name', '')} {('in ' + sub) if sub else ''} | rows {n['Actual Rows']} x {n['Actual Loops']} loops, planned {n['Plan Rows']}, removed {n.get('Rows Removed by Filter', 0)} + {n.get('Rows Removed by Index Recheck', 0)} | {str(n.get('Index Cond') or n.get('Recheck Cond') or n.get('Filter') or '')[:150]}", flush=True)
            out.write(json.dumps(dict(back=name, emptied=clear, ms=x['ms'], plans=[dict(ms=v, plan=p) for v, p in plans])) + '\n'); out.flush()
            if x['code'] != 200 or not plans: bad = True; print('PROVES NOTHING: no answer or no plan'); sys.exit(2)
    finally: down(s)
finally: psql(''.join(f'alter database {DB} reset {v};' for v in NAMES))
sys.exit(0)
