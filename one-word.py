"""one-word.py <replay.json> <out dir> db=<database> sql=<file of production's statement> [hours=29] [words=12] [cap=120]: a past-time search for one common word, no key, no project: its words of every kind but the documents.
The statement is the one that the program of release 90.0.0 sends, unchanged but for the past time in it. It runs in psql as the tables' owner, with the program's settings, one at a time.
The words come from the copy itself and are never printed, only their place. P is held by as large a share of the comments as <comments=0.134> says. A1, A2, A4 ... are the most common ones. B1 ... are chosen for their ties: held by many comments, asks and messages and by few issues.
For each word: how many versions hold it, the 100th rank, the ties and their issues, then two timed runs and one plan with times, at most <cap> seconds each.
For P and for the most common word then three forms of the first stage alone, twice each, in the order a b c c b a: a as the program does it, b without the second look at the text, c as b with four helpers. Their rows and ranks must be the same: 1 if one differs."""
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
def shape(w):
    got = run(f"""set statement_timeout = '{CAP * 2}s'; set work_mem = '256MB';
with m as materialized (select v.kind, v.id, v.issue_key, ts_rank_cd(v.search, websearch_to_tsquery('english', {lit(w)}), 32) as r, pg_column_size(v.search) as size from public.search_text_versions v where v.search @@ websearch_to_tsquery('english', {lit(w)}) and {STANDS}),
 b as materialized (select kind, count(*) as n, sum(size) as size, (array_agg(r order by r desc))[100] as bound from m group by kind), c as materialized (select b.*, (select count(*) from m where m.kind = b.kind and m.r > b.bound) as above from b),
 t as materialized (select m.kind, coalesce(m.issue_key, case m.kind when 'comment' then (select p.issue_key from public.comments p where p.id = case when pg_input_is_valid(m.id, 'uuid') then m.id::uuid end) when 'ask' then (select p.issue_key from public.asks p where p.id = case when pg_input_is_valid(m.id, 'uuid') then m.id::uuid end) when 'message' then (select p.issue_key from public.messages p where p.id = case when pg_input_is_valid(m.id, 'uuid') then m.id::uuid end) end) as key from m join c on c.kind = m.kind where m.r = c.bound and (select count(*) from m o where o.kind = c.kind and o.r >= c.bound) > 100)
select (select sum(n) from b), (select sum(size) from b), (select string_agg(kind || ' ' || n, ', ' order by kind) from b), (select count(*) from t), (select count(distinct key) from t), (select count(distinct t.key) from t join public.issues i on i.key = t.key where i.updated_at > '{cut}'::timestamptz);""", CAP * 2 + 60)
    return got[0].strip().split('\t') if not got[1] else None
def timed(w):
    t = time.monotonic(); text, code, _ = run(SET + f"prepare z_w{TYPES} as {whole};\n\\timing on\n{call(w)};\n\\timing off\nrollback;\n"); ms = [float(x) for x in re.findall(r'(?m)^Time: ([0-9.]+) ms', text)]; return (round(ms[-1]) if ms and not code else None), code
keep = open(os.path.join(out, 'near.jsonl'), 'w'); STAGES = ('status_comment_versions', 'text_matched', 'text_standing', 'text_bounds', 'text_visible', 'text_overfull', 'text_tied', 'text_kept'); hung = []
def plan(w):
    text, code, _ = run(SET + f"prepare z_w{TYPES} as {whole};\nexplain (analyze, buffers, timing on, format json) {call(w)};\nrollback;\n"); return (json.loads(text[text.index('['):])[0] if not code else None), code
def staged(p):
    """Each stage's own time: its time to the end, less that of the stages that it was the first to read."""
    ctes = {x['Subplan Name'][4:]: x for x in nodes(p['Plan']) if x.get('Subplan Name', '').startswith('CTE ')}; total = {k: x['Actual Total Time'] * x['Actual Loops'] for k, x in ctes.items()}; own = {}
    done = set()
    for k in STAGES:
        if k not in ctes: continue
        reads = {x.get('CTE Name') for x in nodes(ctes[k])} & set(STAGES) - done - {k}; own[k] = total[k] - sum(total.get(r, 0) for r in reads); done |= {k} | reads
    return {k: round(v) for k, v in total.items() if k in STAGES}, {k: round(v) for k, v in own.items()}
print(f'WORD P is held by {int(like[3]) / max(int(like[4]), 1):.1%} of the comments in a sample; production\'s by {WANT:.1%}')
# the three forms of the first stage, for P and for the most common word
bad = 0
def forms(name, w):
  global bad
  Q = f"websearch_to_tsquery('english', {lit(w)})"; INNER = f"select v.kind, v.id, v.issue_key, v.project_key, v.search from public.search_text_versions v where v.search @@ {Q} and {STANDS}"
  FORMS = {'a': (f"select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, {Q}, 32) as r from ({INNER} offset 0) v where v.search @@ {Q}", 0), 'b': (f"select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, {Q}, 32) as r from public.search_text_versions v where v.search @@ {Q} and {STANDS}", 0), 'c': (None, 4)}; FORMS['c'] = (FORMS['b'][0], 4); got = {k: [] for k in FORMS}; same = set()
  if opt.get('spoil'): FORMS['b'] = (FORMS['b'][0].replace(', 32) as r', ', 0) as r'), 0)  # a control: another rank, which the comparison must find
  def form(k, what):
      sql, helpers = FORMS[k]; before = SET.replace(f"'{CAP}s'", f"'{CAP * 3}s'") + f"set local max_parallel_workers_per_gather = {helpers};" + (' set local parallel_setup_cost = 0; set local parallel_tuple_cost = 0; set local min_parallel_table_scan_size = 0; set local min_parallel_index_scan_size = 0;' if helpers else '') + '\n'
      return run(before + what.replace('@', sql) + '\nrollback;\n', CAP * 3 + 60)
  SUM = "select count(*), sum(hashtextextended(x.kind || ' ' || x.id || ' ' || coalesce(x.issue_key, '-') || ' ' || coalesce(x.project_key, '-') || ' ' || x.r::text, 7)) from (@) x;"; form('a', SUM)
  for k in 'abccba':
      text, code, _ = form(k, 'explain (analyze, buffers, timing off, format json) @;')
      if code: print(f'FORM {name} {k}: NO END ({code})'); got[k].append(None); continue
      p = json.loads(text[text.index('['):])[0]; top = p['Plan']; n = round(top['Actual Rows'] * top.get('Actual Loops', 1)); got[k].append(dict(ms=p['Execution Time'], n=n, helpers=sum(x.get('Workers Launched', 0) for x in nodes(top)), hit=top['Shared Hit Blocks'], read=top['Shared Read Blocks'], scan=[x['Node Type'] for x in nodes(top)][-3:]))
      print(f"FORM {name} {k}: {p['Execution Time']:,.0f} ms for {n:,} versions, {1000 * p['Execution Time'] / max(n, 1):.1f} microseconds each | helpers {got[k][-1]['helpers']}, touched {got[k][-1]['hit']:,}, disk {got[k][-1]['read']:,}, by {' < '.join(got[k][-1]['scan'])}", flush=True)
  for k in 'abc':
      text, code, _ = form(k, SUM); same.add(text.strip() if not code else f'{k} {code}')
  keep.write(json.dumps(dict(word=name, forms=got, same=len(same) == 1)) + '\n'); keep.flush(); bad += len(same) != 1
  print(f'THE THREE FORMS OF {name} GIVE', 'the same rows and ranks' if len(same) == 1 else f'{len(same)} DIFFERENT ANSWERS')
for name, (w, n, others, _, _) in P + A + B:
    s = shape(w); first, second = timed(w), timed(w); p, code = plan(w); one = dict(word=name, sample=int(n), of=of, others=int(others), shape=s, runs=[first, second], plan_error=code)
    text = f'WORD {name}: ' + (f"{int(s[0]):,} standing versions hold it ({s[2]}), {int(s[1] or 0) / 2**20:,.0f} MB of words; {int(s[3]):,} stand at a 100th rank that more than 100 reach, of {int(s[4]):,} issues, {int(s[5]):,} changed after the past time" if s else 'its shape took too long') + ' | runs ' + ' and '.join(f'{ms:,} ms' if ms is not None else f'NO END in {CAP} s ({c})' for ms, c in (first, second))
    if p:
        total, own = staged(p); top = p['Plan']; one.update(execution=p['Execution Time'], total=total, own=own, helpers=sum(x.get('Workers Launched', 0) for x in nodes(top)), hit=top.get('Shared Hit Blocks'), read=top.get('Shared Read Blocks')); text += f" | plan {p['Execution Time']:,.0f} ms: " + ', '.join(f'{k} {v:,}' for k, v in total.items()) + f" | helpers {one['helpers']}, touched {one['hit']:,}, disk {one['read']:,}, reads the versions by " + ', '.join(sorted({x['Node Type'] + ' ' + x.get('Index Name', '') for x in nodes(top) if (x.get('Relation Name') == 'search_text_versions' or x.get('Index Name', '').startswith('search_text_versions')) and x.get('Actual Loops')}))
        def bare(x): return {k: v for k, v in x.items() if k in ('Node Type', 'Relation Name', 'Index Name', 'Alias', 'Subplan Name', 'CTE Name', 'Parent Relationship', 'Join Type', 'Actual Rows', 'Actual Loops', 'Actual Total Time', 'Plan Rows', 'Rows Removed by Filter', 'Rows Removed by Join Filter', 'Rows Removed by Index Recheck', 'Shared Hit Blocks', 'Shared Read Blocks', 'Workers Launched')} | ({'Plans': [bare(y) for y in x['Plans']]} if x.get('Plans') else {})
        one['plan'] = bare(top)
    else: text += f' | NO PLAN in {CAP} s ({code})'; hung.append(name)
    keep.write(json.dumps(one) + '\n'); keep.flush(); print(text, flush=True)
    if name in ('P', A[0][0]): forms(name, w)
keep.write(json.dumps(dict(hung=hung)) + '\n'); keep.close(); print('words without an end:', ', '.join(hung) or 'none'); sys.exit(1 if bad else 0)
