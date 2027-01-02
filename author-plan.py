"""author-plan.py <list> <folder> db= [days=7,30] [questions=2]: where a search that names an author of many documents takes longer with the repair of a document's older versions (#22400), from memory.
Each text and day: the statement before and the one with the repair, three times each from memory, in turn; of the middle one each step with its own time, its rows and its blocks, side by side."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'; LIMIT = opt.get('limit', '30')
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
CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); FORMS = ('before', 'one'); PRINTED = FORMS; SHARED = ()
SQL = {(f, s): open(os.path.join(HERE, f'repairs-{f}-{s}.sql')).read().strip().rstrip(';') for f in PRINTED for s in ('words-documents', 'alone-held')} | {('before', s): open(os.path.join(HERE, f'repairs-before-{s}.sql')).read().strip().rstrip(';') for s in SHARED}
MAY = re.compile(r"(changed\.created_at <= '2026-11-15T07:01:28\.123456Z'(?:::timestamptz)?) \+ interval '1 hour'"); assert all(len(MAY.findall(SQL['one', s])) >= 1 for s in ('words-documents', 'alone-held')), 'the statement with one repair holds no condition on the changed documents'
for s in ('words-documents', 'alone-held'): SQL['control', s] = MAY.sub(r"\1 - interval '20 days'", SQL['one', s])
SQL |= {(f, 'author-whole'): open(os.path.join(HERE, f'{g}-author-whole.sql')).read().strip().rstrip(';') for f, g in (('before', 'before'), ('one', 'now'))}
NAME = 'artifact_versions_number_time'; psql(f'drop index if exists public.{NAME};')
SEES = psql("select string_agg(key, ',' order by key) from public.projects").replace("'", ''); ROLE = opt.get('role', 'none')
if ROLE != 'none' and psql(f"select has_table_privilege('{ROLE}', 'public.search_text_versions', 'select')") != 't': print(f'PROVES NOTHING: {ROLE} may not read'); sys.exit(2)
print(f"THE ROLE: {ROLE}, its rule on the other kinds' words: {psql('select string_agg(left(coalesce(qual, chr(63)), 40), chr(32)) from pg_policies where tablename = ' + chr(39) + 'search_text_versions' + chr(39) + ' and ' + chr(39) + ROLE + chr(39) + ' = any(roles)')}", flush=True)
rows = json.load(open(sys.argv[1])); rows = rows if isinstance(rows, list) else list(rows.values())[0]; held = {}
for r in rows:
    if r.get('mode') == 'meaning' and r.get('vector') and r.get('kinds', 'all') == 'all' and '-' not in r['query']: held.setdefault(r['query'], r['vector'])
size = int(psql("select vector_dims(embedding) from public.embeddings where embedding is not null limit 1", may=True) or 0) if psql("select to_regclass('public.embeddings')") else 0
texts = sorted(held); random.Random(73772).shuffle(texts); texts = sorted(texts[:int(opt.get('questions', 6))]) or ['wake']; vector = {t: '[' + ','.join(map(str, held[t])) + ']' if t in held else '[' + ','.join(['0.02'] * (size or 1536)) + ']' for t in texts}
newest = psql('select max(created_at) from public.document_search'); most = psql("select project_key from public.document_search where project_key is not null group by 1 order by count(*) desc limit 1")
viewer = psql("select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"); who = json.dumps({'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True})
identity = psql("select coalesce((select model from public.embeddings limit 1), '')", may=True) if psql("select count(*) from information_schema.columns where table_schema = 'public' and table_name = 'embeddings' and column_name = 'model'") == '1' else opt.get('identity', ''); print(f'VECTORS: {size} numbers each, {"a model is named" if identity else "NO MODEL IS NAMED"}', flush=True)
READ = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local hnsw.ef_search = 400;\nset local hnsw.iterative_scan = relaxed_order;\nset local statement_timeout = '{LIMIT}s';\nselect set_config('dispatch.viewer_sees', '{SEES}', true), set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', 'true', true) \\g /dev/null\nset local role {ROLE};\n"
TYPED = lambda text, n: ', '.join('unknown' if re.search(rf'\${k}(?!\d)', text) else 'text' for k in range(1, n + 1))  # an argument that a statement leaves out has no type of its own
def sent(form, what, x, how=''):
    base = [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60]; own = ['{}', x.get('status', ''), x.get('author', ''), None]
    args = [x['text'], x['project'], 100, x['text'], *own, who, viewer] if what.startswith('words') else base + [vector[x['text']], '0.25', identity] + own + [who, viewer, 'false', x['cut']] if what.startswith('nearest') else base + own + [who, viewer, 'false', x['cut']]
    most_used = max(int(v) for v in re.findall(r'\$(\d+)', SQL[form, what])); args = args[:most_used]; assert len(args) == most_used, (what, most_used, len(args))
    return READ + (f"set local work_mem = '64MB';\n" if what.startswith('words') else '') + f"prepare z_a({TYPED(SQL[form, what], most_used)}) as {CUT.sub(q(x['cut']), SQL[form, what]).replace('777001', str(x.get('n', -1)))};\n{how}execute z_a({', '.join(q(a) for a in args)});\nrollback;\n"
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

AUTHORS = {'an author of many': psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by count(*) desc, 1 limit 1"), 'an author of few': psql("select created_by->>'id' from public.artifacts where created_by->>'id' <> '' group by 1 order by abs(count(*) - 50), 1 limit 1")}
DAYS = [float(d) for d in opt.get('days', '7,30').split(',')]; CUTS = {d: psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')") for d in DAYS}
def own(v):  # a step's own time, blocks and rows; an InitPlan or a CTE is counted once, where it stands
    L = {}
    def go(n, sub):
        sub = n.get('Subplan Name') or sub; kids = n.get('Plans', []); t = n['Actual Total Time'] * n['Actual Loops'] - sum(c['Actual Total Time'] * c['Actual Loops'] for c in kids if not (c.get('Subplan Name') or '').startswith('CTE'))
        key = (re.sub('[0-9]+', '', sub or ''), n['Node Type'], n.get('Relation Name') or n.get('CTE Name') or n.get('Function Name') or '', n.get('Index Name') or ''); e = L.setdefault(key, [0, 0, 0, 0]); e[0] += max(t, 0); e[1] += n['Actual Loops']; e[2] += n['Actual Rows'] * n['Actual Loops']; e[3] += n['Shared Hit Blocks'] + n['Shared Read Blocks'] - sum(c['Shared Hit Blocks'] + c['Shared Read Blocks'] for c in kids)
        for c in kids: go(c, sub)
    go(v['Plan'], ''); return L
for t_, t in enumerate(texts):
    for d in DAYS:
        for who_ in AUTHORS:
            x = dict(text=t, cut=CUTS[d], project='', author=AUTHORS[who_]); got = {'before': [], 'one': []}; plan('before', 'author-whole', x); plan('one', 'author-whole', x)
            for k in range(3):
                for f in (('before', 'one') if k % 2 else ('one', 'before')): got[f].append(plan(f, 'author-whole', x))
            pick = {f: sorted(v, key=ms)[1] for f, v in got.items()}; out.write(json.dumps(dict(text=t_, days=d, who=who_, **pick)) + '\n'); out.flush()
            print(f"AUTHOR PLAN, text {t_}, {d:g} days, {who_}: " + ', '.join(f"{'before' if f == 'before' else 'with the repair'} {' '.join(f'{ms(v):.0f}' for v in got[f])} ms, planning {pick[f]['Planning Time']:.0f}, blocks {pick[f]['Plan']['Shared Hit Blocks'] + pick[f]['Plan']['Shared Read Blocks']:,} ({pick[f]['Plan']['Shared Read Blocks']:,} from disk)" for f in pick), flush=True)
            a, b = own(pick['before']), own(pick['one']); none = [0, 0, 0, 0]
            for k in sorted(set(a) | set(b), key=lambda k: -abs(b.get(k, none)[0] - a.get(k, none)[0]))[:9]: u, w = a.get(k, none), b.get(k, none); print(f"   {' '.join(p for p in k if p)[:110]}: {u[0]:.0f} -> {w[0]:.0f} ms | loops {u[1]:,} -> {w[1]:,} | rows {u[2]:,.0f} -> {w[2]:,.0f} | blocks {u[3]:,} -> {w[3]:,}", flush=True)
