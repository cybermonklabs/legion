"""one-word-rest.py <replay.json> <out dir> db=<database> sql=<file of production's statement> [asks=P,A1,A4,B2] [bin=<the program's server>] [from=<its directory>] [hours=29] [words=12] [cap=120]: what c1 and c2 do not show of a past-time search for one common word.
The words are chosen as one-word.py chooses them and are never printed.
1  THE PROGRAM ITSELF answers the search, one at a time, four times each, with and without the search by meaning. Its own clock gives each statement's time: restwords (the words of every kind but the documents), docwords, page (the statement after them, which counts every match), alone, other (each one of 20 ms or more). The vector of each word is that of another recorded search.
2  FIND: the standing versions found and counted, no text opened. Comments alone and every kind, without and with four helpers.
3  The comments ranked once, without and with four helpers. The kind is tested so that the planner takes the word index alone. Their rows and ranks must be the same: 1 if not."""
import json, os, re, subprocess, sys, time
opt = dict(x.split('=', 1) for x in sys.argv[3:]); rows = json.load(open(sys.argv[1])); out, db = sys.argv[2], opt['db']; CAP = int(opt.get('cap', 120)); HOURS = float(opt.get('hours', 29)); N = int(opt.get('words', 12))
dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + db; STATEMENT = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), opt['sql'])).read(); MARK = '2026-12-31T12:00:00.000000Z'
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def run(sql, wait=CAP + 60):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=sqlstate'], input=sql, capture_output=True, text=True, timeout=wait); code = re.search(r'ERROR:\s+(\w{5})', got.stderr); return got.stdout, code and code.group(1), got.stderr
def sure(sql, wait=1800):
    text, code, said = run(sql, wait)
    if code: stop(f'the database refuses with {code}')
    return [l.split('\t') for l in text.splitlines() if l]
lit = lambda v: "'" + v.replace("'", "''") + "'"
if STATEMENT.count(MARK) != 4: stop('the statement has another form')
newest = opt.get('newest') or max(x['as_of'] for x in rows if x.get('as_of')); cut = sure(f"select to_char((timestamptz {lit(newest)} - interval '{HOURS} hours') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")[0][0]; STANDS = f"v.started_at <= '{cut}'::timestamptz and v.ended_at > '{cut}'::timestamptz"
size = int(sure("select reltuples::bigint from pg_class where oid = 'public.search_text_versions'::regclass")[0][0]); share = min(100.0, 100 * 15000 / max(size, 1)); few = min(100.0, 100 * 3000 / max(size, 1)); me = sure("select current_user, pg_get_userbyid(relowner), row_security_active(oid) from pg_class where oid = 'public.search_text_versions'::regclass")[0]
issues = sure(f"select count(*), count(*) filter (where updated_at > '{cut}') from public.issues")[0]; held = sure(f"set max_parallel_workers_per_gather = 0; select v.kind, count(*), sum(pg_column_size(v.search)), max(pg_column_size(v.search)) from public.search_text_versions v tablesample system ({share}) repeatable (7377) where {STANDS} group by 1 order by 1")
print(f'LOGIN: {me[0]}, the table belongs to {me[1]}, a row policy applies to this login: {me[2]}')
if me[2] != 'f': stop('a row policy applies, so the word index would not be used')
print(f'COPY: {size:,} versions; the past time lies {HOURS:g} hours before the newest recorded one; {int(issues[1]):,} of {int(issues[0]):,} issues changed after it | in a sample of {share:.2f} %, standing versions and the mean and largest size of their words:', '; '.join(f'{k} {int(n):,}, {int(s) // int(n):,} and {int(m):,} bytes' for k, n, s, m in held))
of = None
found = sure(f"""set work_mem = '512MB'; with s as materialized (select v.kind, v.search from public.search_text_versions v tablesample system ({few}) repeatable (7377) where {STANDS}),
 w as (select l.lexeme, count(*) as n, count(*) filter (where s.kind <> 'issue') as others, count(*) filter (where s.kind = 'comment') as comments, (select count(*) from s where kind = 'comment') as allcomments from s cross join lateral unnest(s.search) l where l.lexeme ~ '^[a-z]{{4,14}}$' group by 1 having count(*) > 8)
 select lexeme, n, others, comments, allcomments from w where to_tsquery('english', lexeme)::text = quote_literal(lexeme) and to_tsvector('english', lexeme)::text like quote_literal(lexeme) || ':%' order by n desc, lexeme""")
if len(found) < 50: stop(f'only {len(found)} words')
WANT = float(opt.get('comments', 0.134)); like = min(found, key=lambda x: (abs(int(x[3]) / max(int(x[4]), 1) - WANT), x[0])); half = N // 2; places = [1, 2, 4, 16, 64, 256, 512, 1024][:half]; A = [(f'A{p}', found[p - 1]) for p in places if p <= len(found)]; A = [x for x in A if x[1][0] != like[0]]; P = [('P', like)]; taken = {x[1][0] for x in A + P}
most = max(int(x[2]) for x in found); B = [(f'B{k + 1}', x) for k, x in enumerate(sorted((x for x in found if x[0] not in taken and int(x[2]) >= most / 4), key=lambda x: (int(x[1]) - int(x[2])) / int(x[2]))[:N - len(A) - 1])]
SET = "begin transaction isolation level repeatable read, read only; set local jit = off; set local plan_cache_mode = force_custom_plan; set local work_mem = '64MB';" + f" set local statement_timeout = '{CAP}s';\n"
TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; VIEWER = lit(json.dumps(dict(all=True, open=True, private=False, sees=[], person='alice', session='', own_sign_in=False, lists=[], issued=[]))); AUTHOR = lit(json.dumps(dict(kind='person', id='alice')))
whole = STATEMENT.replace(MARK, cut); call = lambda w: f"execute z_w({lit(w)}, '', 100, {lit(w)}, '{{}}', '', '', null, {AUTHOR}, {VIEWER})"
def nodes(x):
    yield x
    for y in x.get('Plans', []): yield from nodes(y)

import urllib.parse as u, urllib.request as r, urllib.error, shutil, atexit
ALL = {name: x for name, x in P + A + B}; ASKS = [x for x in opt.get('asks', 'P,A1,A4,B2').split(',') if x in ALL]; vectors = [x['vector'] for x in rows if x.get('vector')]
if len(ASKS) < 2 or len(vectors) < len(ASKS): stop('too few words or vectors')
keep = open(os.path.join(out, 'near.jsonl'), 'w')
API = 'packages/envoy/internal/dispatch/api/tests/ztester'; BIN = opt.get('bin', '/work/tmp/bins/ownends.test'); HOME = opt.get('from') or next((d for d in (f'/work/tmp/ownends/{API}', f'/work/tmp/base/{API}') if os.path.isdir(d)), None)
if not HOME or not os.access(BIN, os.X_OK): stop('no program to start')
PORT, over = opt.get('port', '18209'), os.path.join(out, 'over'); mine = os.path.join(out, 'asked.json'); json.dump([dict(query=ALL[k][0], vector=vectors[i]) for i, k in enumerate(ASKS)], open(mine, 'w'))
log = open(os.path.join(out, 'server.txt'), 'w'); server = subprocess.Popen([BIN, '-test.v', '-test.timeout', '0', '-test.run', '^TestTesterServe$'], cwd=HOME, stdout=log, stderr=log, env=dict(os.environ, Z_REPLAY=mine, Z_OWN_BOUND='1', Z_SLOTS='8', Z_POOL='48', Z_DB=db, Z_PORT=PORT, Z_STOP=over, **({'DISPATCH_TEST_DATABASE_URL': opt['server']} if 'server' in opt else {})))
def close():
    open(over, 'w').close()
    try: server.wait(60)
    except subprocess.TimeoutExpired: server.kill()
    for f in (mine, over): os.path.exists(f) and os.remove(f)
atexit.register(close)
for _ in range(600):
    try: r.urlopen(f'http://127.0.0.1:{PORT}/_count', timeout=2); break
    except OSError: time.sleep(0.5)
    if server.poll() is not None: stop('the program ended at its start')
else: stop('the program does not answer')
def search(word, more):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{PORT}/api/v1/search?' + u.urlencode(dict(q=word, as_of=cut, **more))), timeout=120) as a: return a.status, a.read().decode(), a.headers
    except urllib.error.HTTPError as e: return e.code, e.read().decode(), e.headers
answered = 0
for name in ASKS if opt.get('skip') != 'program' else []:
    for how, more in (('with meaning', {}), ('words alone', dict(keywords_only='true'))):
        for turn in range(4):
            code, text, heads = search(ALL[name][0], more); spans = [x.split(':') for x in (heads.get('Z-Spans') or '').split()]; steps = []
            for x in spans:
                if x[0] in ('restwords', 'docwords', 'page', 'embed') or int(x[3]) - int(x[2]) >= 20000: steps.append((x[0], x[1], int(x[2]) // 1000, (int(x[3]) - int(x[2])) / 1000))
            conns = list(dict.fromkeys(x[1] for x in steps))
            try: got = json.loads(text); total, size = got.get('total'), len(text)
            except ValueError: total, size = None, len(text)
            answered += code == 200; keep.write(json.dumps(dict(word=name, how=how, turn=turn, code=code, ms=heads.get('Z-Elapsed'), total=total, degraded='"degraded"' in text, spans=heads.get('Z-Spans'))) + '\n'); keep.flush()
            print(f"PROGRAM {name}, {how}, time {turn + 1}: {code} in {heads.get('Z-Elapsed')} ms, total {total}{', DEGRADED' if '"degraded"' in text else ''} | " + ', '.join(f'{k} {ms:,.0f} (from {at:,}, connection {conns.index(c) + 1})' for k, c, at, ms in steps), flush=True)
close()
for name in ASKS:
    w = ALL[name][0]; told = []
    for turn in range(3):
        t = time.monotonic(); text, code, _ = run(SET + f"prepare z_w{TYPES} as {whole};\n\\timing on\n{call(w)};\n\\timing off\nrollback;\n"); told.append(code or float(re.findall(r'(?m)^Time: ([0-9.]+) ms', text)[-1]))
    cells = text[text.index('['):text.rindex('\nTime: ')].split('\t') if not code and '[' in text else []
    if len(cells) != 4: print(f'FIRST STATEMENT {name}: NO ANSWER ({code})', flush=True); continue
    others = json.loads(cells[3]); ids = {x['kind']: len(x['ids'].split()) for x in others}; kept = json.loads(cells[0]); keep.write(json.dumps(dict(word=name, first=told, bytes=[len(c.encode()) for c in cells], others=ids, kept=len(kept))) + '\n'); keep.flush()
    print(f"FIRST STATEMENT {name}: {', '.join(f'{x:,.0f} ms' if isinstance(x, float) else x for x in told)} | hands on {len(kept):,} kept in {len(cells[0].encode()):,} bytes and {sum(ids.values()):,} other ids in {len(cells[3].encode()):,} bytes ({', '.join(f'{k} {n:,}' for k, n in sorted(ids.items()))})", flush=True)
bad = 0
for name in ASKS[:2]:
    w = ALL[name][0]; Q = f"websearch_to_tsquery('english', {lit(w)})"; C = " and (v.kind || '') = 'comment'"
    FIND = lambda c: f"select count(*) from public.search_text_versions v where v.search @@ {Q} and {STANDS}{c}"
    RANK = f"select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, {Q}, 32) as r from public.search_text_versions v where v.search @@ {Q} and {STANDS}{C}"
    FORM = {'find comments': (FIND(C), 0), 'find comments, helpers': (FIND(C), 4), 'find every kind': (FIND(''), 0), 'find every kind, helpers': (FIND(''), 4), 'rank comments': (f'select count(*), sum(x.r) from ({RANK}) x', 0), 'rank comments, helpers': (f'select count(*), sum(x.r) from ({RANK}) x', 4)}
    def before(helpers): return SET.replace(f"'{CAP}s'", f"'{CAP * 3}s'") + f"set local max_parallel_workers_per_gather = {helpers}; set local enable_seqscan = off;" + (' set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; set local min_parallel_table_scan_size = 0; set local min_parallel_index_scan_size = 0;' if helpers else '') + '\n'
    run(before(0) + FORM['rank comments'][0] + ';\nrollback;\n', CAP * 3 + 60)
    for k in list(FORM) + list(FORM)[::-1]:
        sql, helpers = FORM[k]; text, code, _ = run(before(helpers) + f'explain (analyze, buffers, timing off, format json) {sql};\nrollback;\n', CAP * 3 + 60)
        if code: print(f'FORM {name}, {k}: NO END ({code})', flush=True); continue
        p = json.loads(text[text.index('['):])[0]; top = p['Plan']; began = sum(x.get('Workers Launched', 0) for x in nodes(top)); scan = [x for x in nodes(top) if x.get('Relation Name') == 'search_text_versions'][0]; n = round(scan['Actual Rows'] * scan['Actual Loops']); ways = sorted({x['Node Type'] + ' ' + x.get('Index Name', '') for x in nodes(top) if x.get('Relation Name') == 'search_text_versions' or x.get('Index Name', '').startswith('search_text_versions')})
        keep.write(json.dumps(dict(word=name, form=k, ms=p['Execution Time'], n=n, helpers=began, hit=top['Shared Hit Blocks'], read=top['Shared Read Blocks'])) + '\n'); keep.flush()
        print(f"FORM {name}, {k}: {p['Execution Time']:,.0f} ms for {n:,} versions, {1000 * p['Execution Time'] / max(n, 1):.1f} microseconds each | helpers {began}, touched {top['Shared Hit Blocks']:,}, disk {top['Shared Read Blocks']:,}, by {', '.join(ways)}", flush=True)
    other = RANK.replace(', 32) as r', ', 0) as r') if opt.get('spoil') else RANK  # spoil: a control, another rank, which the comparison must find
    SUMS = lambda inner: f"select count(*), sum(hashtextextended(x.kind || ' ' || x.id || ' ' || coalesce(x.issue_key, '-') || ' ' || coalesce(x.project_key, '-') || ' ' || x.r::text, 7)) from ({inner}) x;"
    one, two = (run(before(h) + SUMS(q) + '\nrollback;\n', CAP * 3 + 60)[0].strip() for h, q in ((0, RANK), (4, other))); bad += not one or one != two
    print(f'THE COMMENTS OF {name}, without and with helpers:', 'the same rows and ranks' if one and one == two else 'DIFFERENT ANSWERS', flush=True)
answered += opt.get('skip') == 'program'
print('PROVES NOTHING: the program answered no search' if not answered else 'AN ANSWER DIFFERS' if bad else 'DONE'); sys.exit(1 if bad else 0 if answered else 2)
