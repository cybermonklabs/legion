"""one-word-parts.py <replay.json> <out dir> db=<database> sql=<file of production's statement> [hours=29] [words=12] [cap=120] [cold=yes]: where the first stage of a past-time search for one common word spends its time.
The words are chosen as one-word.py chooses them, so P and A1 are the same ones. They are never printed.
Forms, each of them alone and in the order written here and then backwards, after one run that is not counted:
  s    the program's own first stage, cut out of its statement with nothing changed
  sr   s for the issue versions alone whose spec's words the program puts together anew: replaced ones with a spec and the mark of the present fill;  sn  s for the other issue versions alone
  sc   s for the comments alone: the test and the rank each open the stored words;  cb  the comments without the second test;  hc  cb with four helpers;  hsc  sc with four helpers
  b    the stored words of every kind, ranked once: no spec put together, no second look;  hb  b with four helpers;  hs  s with four helpers. With helpers the server may not read the whole table
The rows and ranks of s and hs, of b and hb, of sc, cb, hc and hsc, and of s and b without the issues must be the same, and sr and sn together must be the issues: 1 if not."""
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

CUTAT = 'text_standing as materialized ('; assert whole.count(CUTAT) == 1; FIRST = whole[:whole.index(CUTAT)].rstrip().rstrip(','); at = FIRST.index('text_matched as materialized ('); stage = FIRST[at:]
if stage.count(' and true\n') != 2: stop('the first stage has another form')
only = lambda c: FIRST[:at] + stage.replace(' and true\n', f' and v.kind {c}\n')
SUMS = "select count(*), coalesce(sum(hashtextextended(x.kind || ' ' || x.id || ' ' || coalesce(x.issue_key, '-') || ' ' || coalesce(x.project_key, '-') || ' ' || x.r::text, 7)), 0) from text_matched x"; PLAIN = 'select count(*), sum(x.r) from text_matched x'
if opt.get('cold'): sure('create schema if not exists z_places; create extension if not exists pg_buffercache schema z_places;')
bad = 0; keep = open(os.path.join(out, 'near.jsonl'), 'w')
for name, (w, *_) in P + A[:1]:
    Q = f"websearch_to_tsquery('english', {lit(w)})"; B_ = f"with text_matched as materialized (select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, {Q}, 32) as r from public.search_text_versions v where v.search @@ {Q} and {STANDS}@)"
    ANEW = "exists (select from public.search_text_versions e join public.search_text_versions_spec m on m.id = e.id and m.event_seq = e.event_seq and m.spec_vector = 'version' and m.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1) where e.kind = 'issue' and e.id = v.id and e.event_seq = v.event_seq and e.spec_version is not null and e.ended_at < 'infinity')"
    stored = lambda c='': B_.replace('@)', c + ')'); C = " and v.kind = 'comment'"
    FORM = {'s': (FIRST, 0), 'sr': (only("= 'issue' and " + ANEW), 0), 'sn': (only("= 'issue' and not " + ANEW), 0), 'sc': (only("= 'comment'"), 0), 'cb': (stored(C), 0), 'hc': (stored(C), 4), 'hsc': (only("= 'comment'"), 4), 'b': (stored(), 0), 'hb': (stored(), 4), 'hs': (FIRST, 4),
            'so': (only("<> 'issue'"), 0), 'bo': (stored(" and v.kind <> 'issue'"), 0), 'si': (only("= 'issue'"), 0)}
    if opt.get('spoil'): FORM['hc'] = (FORM['hc'][0].replace(', 32) as r', ', 0) as r'), 4)  # a control: another rank, which the comparison must find
    def form(k, what, explain=''):
        text, helpers = FORM[k]; before = SET.replace(f"'{CAP}s'", f"'{CAP * 3}s'") + f"set local max_parallel_workers_per_gather = {helpers}; set local enable_seqscan = {'off' if helpers else 'on'};" + (' set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; set local min_parallel_table_scan_size = 0; set local min_parallel_index_scan_size = 0;' if helpers else '') + '\n'
        return run(before + f'prepare z_w{TYPES} as {text}\n{what};\n{explain}{call(w)};\nrollback;\n', CAP * 3 + 60)
    t = sure(f"""select count(*), count(*) filter (where v.kind = 'issue'), coalesce(sum(pg_column_size(v.search)), 0) from public.search_text_versions v where v.search @@ {Q} and {STANDS}""")[0]
    sizes = sure(f"""select v.kind, count(*), round(avg(pg_column_size(v.search))), percentile_cont(0.5) within group (order by pg_column_size(v.search)), max(pg_column_size(v.search)), round(avg(octet_length(v.search::text))), count(*) filter (where pg_column_size(v.search) > 2000) from public.search_text_versions v where v.search @@ {Q} and {STANDS} group by 1 order by 1""")
    print(f'SIZES OF {name}, bytes as stored: ' + '; '.join(f'{k} {int(n):,} versions, mean {int(a):,}, middle {float(m):,.0f}, largest {int(x):,}, mean as text {int(l):,}, over 2,000 {int(o):,}' for k, n, a, m, x, l, o in sizes), flush=True)
    again = sure(f"""select count(*), count(distinct (v.spec_artifact_id, v.spec_version)), coalesce(sum(pg_column_size(a.search)), 0), coalesce(max(pg_column_size(a.search)), 0) from public.search_text_versions v join public.search_text_versions_spec s on s.id = v.id and s.event_seq = v.event_seq and s.spec_vector = 'version' and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)
      join public.artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version where v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity' and v.search @@ {Q} and {STANDS}""")[0]
    print(f'WORD {name}: {int(t[0]):,} standing versions hold it, {int(t[1]):,} of them of issues, {int(t[2]) / 2**20:,.0f} MB of words | the program puts the words of a spec together anew for {int(again[0]):,} of them, of {int(again[1]):,} different spec versions, {int(again[2]) / 2**20:,.0f} MB, the largest {int(again[3]) / 1024:,.0f} kB', flush=True)
    got = {k: [] for k in FORM}; KEYS = ['s', 'sr', 'sn', 'sc', 'cb', 'hc', 'hsc', 'b', 'hb', 'hs']; form('s', PLAIN)
    def one(k, where):
        text, code, _ = form(k, PLAIN, 'explain (analyze, buffers, timing off, format json) ')
        if code: print(f'FORM {name} {k}{where}: NO END ({code})', flush=True); got[k].append(None); return
        p = json.loads(text[text.index('['):])[0]; top = p['Plan']; n = max([round(x['Actual Rows'] * x['Actual Loops']) for x in nodes(top) if x.get('CTE Name') == 'text_matched'] or [0]); helpers = max([x.get('Workers Launched', 0) for x in nodes(top)] or [0]); got[k].append(dict(ms=p['Execution Time'], n=n, helpers=helpers, hit=top['Shared Hit Blocks'], read=top['Shared Read Blocks'], where=where))
        ways = sorted({x['Node Type'] + ' ' + x.get('Index Name', '') for x in nodes(top) if (x.get('Relation Name') == 'search_text_versions' or x.get('Index Name', '').startswith('search_text_versions')) and x.get('Actual Loops')})
        print(f"FORM {name} {k}{where}: {p['Execution Time']:,.0f} ms for {n:,} versions, {1000 * p['Execution Time'] / max(n, 1):.1f} microseconds each | helpers {helpers}, touched {top['Shared Hit Blocks']:,}, disk {top['Shared Read Blocks']:,}, by {', '.join(ways)}", flush=True)
    for k in KEYS + KEYS[::-1]: one(k, '')
    if opt.get('cold'):
        for k in ['s', 'sr', 'sc', 'cb', 'hc', 'hc', 'cb', 'sc', 'sr', 's']: sure('select * from z_places.pg_buffercache_evict_all();'); one(k, ', memory emptied before it')
    sums = {k: form(k, SUMS)[0].strip() for k in FORM}; pairs = [('s', 'hs'), ('b', 'hb'), ('so', 'bo'), ('sc', 'cb'), ('cb', 'hc'), ('sc', 'hsc')]; odd = [f'{a} and {b}' for a, b in pairs if not sums[a] or sums[a] != sums[b]]; bad += len(odd)
    count = lambda k: int((sums[k] or '0').split('\t')[0]); bad += count('si') + count('so') != count('s') or count('sr') + count('sn') != count('si')
    print(f'THE ANSWERS OF {name}:', 'every pair that must be the same is' if not odd else 'DIFFERENT: ' + '; '.join(odd), '| s and b', 'the same' if sums['s'] == sums['b'] else 'differ, as the ranks of specs do', f"| versions s {count('s'):,}, issues {count('si'):,} = anew {count('sr'):,} + not {count('sn'):,}, others {count('so'):,}, comments {count('sc'):,}", flush=True)
    keep.write(json.dumps(dict(word=name, held=t, sizes=sizes, again=again, forms=got, same=not odd)) + '\n'); keep.flush()
print('THE PAIRS GIVE THE SAME ANSWERS' if not bad else 'AN ANSWER DIFFERS'); sys.exit(1 if bad else 0)
