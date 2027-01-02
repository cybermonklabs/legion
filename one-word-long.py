"""one-word-long.py <replay.json> <out dir> db=<database> sql=<file of production's statement> [asks=P,A1,A4,B2] [bin=<the program's server>] [from=<its directory>] [hours=29] [words=12] [cap=120]: what c1 and c2 do not show of a past-time search for one common word.
The words are chosen as one-word.py chooses them and are never printed.
1  CONTROL: the program with its own limits answers a RARE word (R), four times each with and without the search by meaning, and then the word P once. If R gets no answer, the server was set up wrong and nothing here counts: 2.
2  The program WITHOUT its limits answers each common word, four times each way, one search at a time. Its own clock gives each statement's time: restwords (the words of every kind but the documents), docwords, page (the statement after them, which counts every match), alone, other (each one of 20 ms or more). The vector of each word is that of another recorded search."""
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
# a rare word: one text of the sample holds it, and 3 to 50 texts of all that stand at the past time; the least common word of the list above stands in thousands and is the word L
seldom = sure(f"""set work_mem = '512MB'; set enable_seqscan = off; with s as materialized (select v.search from public.search_text_versions v tablesample system ({few}) repeatable (7377) where {STANDS}),
 w as materialized (select l.lexeme from s cross join lateral unnest(s.search) l where l.lexeme ~ '^[a-z]{{4,14}}$' group by 1 having count(*) = 1 order by md5(l.lexeme) limit 400)
 select w.lexeme, y.n from w cross join lateral (select count(*) as n from (select 1 from public.search_text_versions v where v.search @@ quote_literal(w.lexeme)::tsquery and {STANDS} limit 51) z) y
 where y.n between 3 and 50 and to_tsquery('english', w.lexeme)::text = quote_literal(w.lexeme) and to_tsvector('english', w.lexeme)::text like quote_literal(w.lexeme) || ':%' order by w.lexeme limit 1""")
if not seldom: stop('no rare word was found')
rare = seldom[0]; print(f'RARE WORD: {rare[1]} standing texts hold it; the word L stood in {found[-1][1]} texts of the sample', flush=True)
ALL = {name: x for name, x in P + A + B + [('L', found[-1]), ('R', rare)]}; ASKS = [x for x in opt.get('asks', 'P,A1,A4,B2,L').split(',') if x in ALL]; vectors = [x['vector'] for x in rows if x.get('vector')]
NAMES = ASKS + ['R']
if len(ASKS) < 2 or len(vectors) < len(NAMES): stop('too few words or vectors')
keep = open(os.path.join(out, 'near.jsonl'), 'w')
API = 'packages/envoy/internal/dispatch/api/tests/ztester'; BIN = opt.get('bin', '/work/tmp/bins/ownends.test'); HOME = opt.get('from') or next((d for d in (f'/work/tmp/ownends/{API}', f'/work/tmp/base/{API}') if os.path.isdir(d)), None)
if not HOME or not os.access(BIN, os.X_OK): stop('no program to start')
PORT, over = opt.get('port', '18209'), os.path.join(out, 'over'); mine = os.path.join(out, 'asked.json'); json.dump([dict(query=ALL[k][0], vector=vectors[i]) for i, k in enumerate(NAMES)], open(mine, 'w'))
log = open(os.path.join(out, 'server.txt'), 'w'); server = None
def begin(own):
    global server
    os.path.exists(over) and os.remove(over); server = subprocess.Popen([BIN, '-test.v', '-test.timeout', '0', '-test.run', '^TestTesterServe$'], cwd=HOME, stdout=log, stderr=log, env=dict(os.environ, Z_REPLAY=mine, Z_SLOTS='8', Z_POOL='48', Z_DB=db, Z_PORT=PORT, Z_STOP=over, **({'Z_OWN_BOUND': '1'} if own else {}), **({'DISPATCH_TEST_DATABASE_URL': opt['server']} if 'server' in opt else {})))
    for _ in range(600):
        try: r.urlopen(f'http://127.0.0.1:{PORT}/_count', timeout=2); return
        except OSError: time.sleep(0.5)
        if server.poll() is not None: stop('the program ended at its start')
    stop('the program does not answer')
def end():
    if server is None or server.poll() is not None: return
    open(over, 'w').close()
    try: server.wait(60)
    except subprocess.TimeoutExpired: server.kill(); server.wait()
def close(): end(); [os.remove(f) for f in (mine, over) if os.path.exists(f)]
atexit.register(close)
def search(word, more):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{PORT}/api/v1/search?' + u.urlencode(dict(q=word, as_of=cut, **more))), timeout=900) as a: return a.status, a.read().decode(), a.headers
    except urllib.error.HTTPError as e: return e.code, e.read().decode(), e.headers
WORDS_GOOD = {}
def ask(name, turns, limits):
    good = 0
    for how, more in ((('with meaning', {}),) if opt.get('meaning') != 'no' else ()) + (('words alone', dict(keywords_only='true')),):
        for turn in range(turns):
            code, text, heads = search(ALL[name][0], more); spans = [x.split(':') for x in (heads.get('Z-Spans') or '').split()]; steps = []
            for x in spans:
                if x[0] in ('restwords', 'docwords', 'page', 'embed') or int(x[3]) - int(x[2]) >= 20000: steps.append((x[0], x[1], int(x[2]) // 1000, (int(x[3]) - int(x[2])) / 1000))
            conns = list(dict.fromkeys(x[1] for x in steps))
            try: total = json.loads(text).get('total')
            except ValueError: total = None
            good += code == 200; WORDS_GOOD[name] = (WORDS_GOOD.get(name, 0) if turn else 0) + (code == 200); keep.write(json.dumps(dict(word=name, how=how, turn=turn, limits=limits, code=code, ms=heads.get('Z-Elapsed'), total=total, degraded='"degraded"' in text, spans=heads.get('Z-Spans'))) + '\n'); keep.flush()
            print(f"PROGRAM {name}, {how}, {limits}, time {turn + 1}: {code} in {heads.get('Z-Elapsed')} ms, total {total}{', DEGRADED' if '"degraded"' in text else ''} | " + ', '.join(f'{k} {ms:,.0f} (from {at:,}, connection {conns.index(c) + 1})' for k, c, at, ms in steps), flush=True)
    return good, turns * (1 if opt.get('meaning') == 'no' else 2)
begin(True); ask('R', 1, 'its own limits, NOT COUNTED, memory just emptied'); good, of_ = ask('R', 4, 'its own limits'); print(f"CONTROL: the rare word was answered {good} times of {of_} within the limits, and {WORDS_GOOD['R']} of 4 with words alone", flush=True)
if WORDS_GOOD['R'] < 4: stop('the program with its own limits does not even answer a rare word with words alone: wrong set-up, or the server is not at rest')
ask('P', 1, 'its own limits'); ask('L', 1, 'its own limits'); end()
begin(False); good = [ask(name, int(opt.get('turns', 4)), 'no limits') for name in ASKS + ['R']]; end()
g, n = sum(x[0] for x in good), sum(x[1] for x in good); print(f'WITHOUT LIMITS: {g} of {n} searches were answered'); sys.exit(0 if g == n else 2)
