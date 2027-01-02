"""author-search5.py (plans=yes writes the whole plans down) <list> <folder> db= [questions=4] [days=7,30] [passes=2] [limit=60]: a search at a past time that names an author, before and after the repair of 2 January (27c57719), which looks up no older version of another author's document.
Such a search takes one statement for every kind (author-whole). author-list is its documents' part alone, every row of it. The words come from documents that changed after the past day. The documents that a word finds by their older version get two planted authors for the time of that word, one of five and four of five, so that each search reaches the step that the repair changes and another author's documents are there to be left out; the real authors are put back; each statement once after the memory was emptied and passes= times from memory, the fastest counts.
ANSWERS: every row of both statements, before and after, as sets. CONTROL: the repaired list without its test of the author must answer otherwise."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'; LIMIT = opt.get('limit', '60')
PROGRAM_ = {**os.environ, 'PGOPTIONS': '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3 -c standard_conforming_strings=on'}  # as Dispatch opens its connections (store.go)
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-f', '-'], input=text, capture_output=True, text=True, env=PROGRAM_)
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:400].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
if psql('show jit') != 'off': print('PROVES NOTHING: JIT is on, and Dispatch turns it off'); sys.exit(2)
print('JIT IS OFF, as on each connection of Dispatch', flush=True)
q = lambda s: 'null' if s is None else str(s) if isinstance(s, int) else "'" + str(s).replace("'", "''") + "'"
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = 'z_places'
if psql('show debug_io_direct') != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); FORMS = ('before', 'one', 'both') + (('left',) if opt.get('left') == 'yes' else ()); PRINTED = ('before', 'one', 'both'); SHARED = ('words-others', 'nearest-every-0', 'nearest-every-1', 'nearest-one-0', 'nearest-one-1')
SQL = {(f, s): open(os.path.join(HERE, f'{f}-{s}.sql')).read().strip().rstrip(';') for f in ('before', 'now') for s in ('author-whole', 'author-list')}
TEST = "changed.created_by->>'id' = q.author_filter"; assert SQL['now', 'author-list'].count(TEST) == 1 and SQL['before', 'author-list'].count(TEST) == 0, 'the repair is not where it was'
SQL['control', 'author-list'] = SQL['now', 'author-list'].replace(TEST, 'true')
NAME = 'artifact_versions_number_time'; psql(f'drop index if exists public.{NAME};')
SEES = psql("select string_agg(key, ',' order by key) from public.projects").replace("'", ''); ROLE = opt.get('role', 'none')
if ROLE != 'none' and psql(f"select has_table_privilege('{ROLE}', 'public.search_text_versions', 'select')") != 't': print(f'PROVES NOTHING: {ROLE} may not read'); sys.exit(2)
print(f"THE ROLE: {ROLE}, its rule on the other kinds' words: {psql('select string_agg(left(coalesce(qual, chr(63)), 40), chr(32)) from pg_policies where tablename = ' + chr(39) + 'search_text_versions' + chr(39) + ' and ' + chr(39) + ROLE + chr(39) + ' = any(roles)')}", flush=True)
rows = json.load(open(sys.argv[1])); rows = rows if isinstance(rows, list) else list(rows.values())[0]; held = {}
for r in rows:
    if r.get('mode') == 'meaning' and r.get('vector') and r.get('kinds', 'all') == 'all' and '-' not in r['query']: held.setdefault(r['query'], r['vector'])
size = int(psql("select vector_dims(embedding) from public.embeddings where embedding is not null limit 1", may=True) or 0) if psql("select to_regclass('public.embeddings')") else 0
texts = sorted(held); random.Random(73772).shuffle(texts); texts = texts[:int(opt.get('questions', 24))] or opt.get('words', 'wake').split(','); vector = {t: '[' + ','.join(map(str, held[t])) + ']' if t in held else '[' + ','.join(['0.02'] * (size or 1536)) + ']' for t in texts}
newest = psql('select max(created_at) from public.document_search'); most = psql("select project_key from public.document_search where project_key is not null group by 1 order by count(*) desc limit 1")
viewer = psql("select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"); who = json.dumps({'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True})
identity = psql("select coalesce((select model from public.embeddings limit 1), '')", may=True) if psql("select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'embeddings' and column_name = 'model'") == '1' else opt.get('identity', ''); print(f'VECTORS: {size} numbers each, {"a model is named" if identity else "NO MODEL IS NAMED"}', flush=True)
READ = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local hnsw.ef_search = 400;\nset local hnsw.iterative_scan = relaxed_order;\nset local statement_timeout = '{LIMIT}s';\nselect set_config('dispatch.viewer_sees', '{SEES}', true), set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', 'true', true) \\g /dev/null\nset local role {ROLE};\n"
TYPED = lambda text, n: ', '.join('unknown' if re.search(rf'\${k}(?!\d)', text) else 'text' for k in range(1, n + 1))  # an argument that a statement leaves out has no type of its own
def sent(form, what, x, how=''):
    own = ['{}', x['status'], x['author'], x['since']]; args = [x['text'], x['project'], 100, x['text'], *own, who, viewer] if what == 'author-list' else [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60, *own, who, viewer, 'false', x['cut']]
    most_used = max(int(v) for v in re.findall(r'\$(\d+)', SQL[form, what])); args = args[:most_used]; assert len(args) == most_used, (what, most_used, len(args))
    return READ + f"prepare z_a({TYPED(SQL[form, what], most_used)}) as {CUT.sub(q(x['cut']), SQL[form, what])};\n{how}execute z_a({', '.join(q(a) for a in args)});\nrollback;\n"
def plan(form, what, x):
    t = psql(sent(form, what, x, 'explain (analyze, buffers, format json) '), may=True); return None if t is None else json.loads(t[t.index('['):])[0]
def answer(form, what, x): a = psql(sent(form, what, x), may=True); return None if a is None else hashlib.sha256(a.encode()).hexdigest()[:16]
ms = lambda v: float(LIMIT) * 1000 if v is None else v['Execution Time'] + v['Planning Time']; read = lambda v: 0 if v is None else v['Plan'].get('Shared Read Blocks', 0); at = lambda v, f: sorted(v)[max(0, -(-int(len(v) * f * 1000) // 1000) - 1)]
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
def looked(v):  # the look-ups of an older version: how many, by which index, pages read from disk below them
    got = [n for n in nodes(v['Plan']) if n.get('Alias') == 'n' and 'Index Scan' in n['Node Type'] and n.get('Relation Name') == 'artifact_versions']; n = max(got, key=lambda m: m['Actual Loops'], default=None)
    return dict(loops=n['Actual Loops'], index=n.get('Index Name'), read=n.get('Shared Read Blocks', 0), ms=n['Actual Total Time'] * n['Actual Loops']) if n else {}
def newer(v): return max((n['Actual Loops'] for n in nodes(v['Plan']) if n.get('Relation Name') == 'artifacts' and n.get('Index Name') == 'artifacts_pkey'), default=0)
def rows_(form, what, x): a = psql(sent(form, what, x), may=True); return None if a is None else sorted(a.split('\n'))
TOP = int(opt.get('top', 7)); psql('vacuum analyze public.artifacts;'); print('WHICH FILTER COSTS THE TIME: the one statement that a search takes as soon as it names an author, a status or a time, after the repair of 2 January; the same words with each filter alone and with none', flush=True)
def steps(v):
    for n in nodes(v['Plan']):
        kids = [c for c in n.get('Plans', []) if c.get('Parent Relationship') not in ('InitPlan',)]; yield max(0, n['Actual Total Time'] * n['Actual Loops'] - sum(c['Actual Total Time'] * c['Actual Loops'] for c in kids)), n
def name(n): return ' '.join(str(v) for v in (n['Node Type'], n.get('Relation Name') or n.get('CTE Name') or n.get('Function Name') or '', n.get('Alias', ''), 'by ' + n['Index Name'] if n.get('Index Name') else '', 'of ' + n['Subplan Name'] if n.get('Subplan Name') else '') if v)
author = psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by count(*) desc, 1 limit 1"); few = psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by abs(count(*) - 50), 1 limit 1"); states = psql("select status from public.issues group by 1 order by count(*) desc, 1").split('\n'); got = collections.defaultdict(list)
for d in opt.get('days', '1,7').split(','):
    cut, near, far = psql(f"select " + ", ".join(f"to_char(('{newest}'::timestamptz - interval '{k} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')" for k in (int(d), int(d) + 1, int(d) + 30))).split('|')
    words = psql(f"with c as materialized (select d.search from public.document_search d where d.created_at <= {q(cut)} order by md5(d.artifact_id::text) limit 3000), w as materialized (select l.lexeme, count(*) as n from c cross join lateral unnest(c.search) l where l.lexeme ~ '^[a-z]{{4,12}}$' group by 1) select lexeme from w where n between {opt.get('from', '6')} and {opt.get('to', '30')} order by md5(lexeme) limit {int(opt.get('cases', 2))}").split('\n')
    for i, t in enumerate(words):
        for what, more in (('no filter', {}), ('an author of many', dict(author=author)), ('an author of few', dict(author=few)), ('the commonest status', dict(status=states[0])), ('a rare status', dict(status=states[-1])), ('changed in the day before', dict(since=near)), ('changed in the 30 days before', dict(since=far))):
            x = dict(dict(text=t, project='', author='', status='', since=None, cut=cut), **more); emptied(); c = plan('now', opt.get('statement', 'author-whole'), x); w = plan('now', opt.get('statement', 'author-whole'), x); got[what].append((ms(c), ms(w))); out.write(json.dumps(dict(word=i, days=d, what=what, cold=c, warm=w)) + '\n'); out.flush()
            print(f"FILTER {what}, word {i}, {d} days: emptied {ms(c):.0f}, from memory {ms(w):.0f} ms, planning {0 if w is None else w['Planning Time']:.0f} | blocks {0 if w is None else w['Plan']['Shared Hit Blocks'] + read(w):,}", flush=True)
            for own, n in sorted(steps(w), key=lambda v: -v[0])[:TOP] if w else []: print(f"   STEP {name(n)}: its own {own:.0f} ms, rows {n['Actual Rows'] * n['Actual Loops']:,.0f} in {n['Actual Loops']:,}, taken out {n.get('Rows Removed by Filter', 0) * n['Actual Loops'] + n.get('Rows Removed by Join Filter', 0) * n['Actual Loops']:,}, blocks {n.get('Shared Hit Blocks', 0) + n.get('Shared Read Blocks', 0):,}", flush=True)
for what, v in got.items(): print(f"ALL, {what}: {len(v)} searches, emptied middle {at([y[0] for y in v], .5):.0f}, largest {max(y[0] for y in v):.0f} | from memory middle {at([y[1] for y in v], .5):.0f}, largest {max(y[1] for y in v):.0f}", flush=True)
