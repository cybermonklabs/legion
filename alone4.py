"""alone.py <list> <folder> db= [questions=6] [passes=2] [limit=30]: where a search for words alone at an old past time spends its time. It is the whole statement of the program of 92b2855f (alone-held.sql: the question stands apart as a part of its own, as the program sends it when the caller asks for keywords only; alone-open.sql: the planner sees the question, as it sends it when the kinds asked for have no meaning), with the 4 MB of working memory that the server gives it, and with the 64 MB that the same words have in a search by meaning.
Questions of two to four words of the recorded list, half in the project with the most documents and half in every project, 6, 14, 24 and 42 days before the newest version of a document. Each once after the server's memory was emptied and passes= times from memory.
PARTS: each named part of the statement with the time and the blocks of all that is under it; THE DEAREST: the nodes with the most time of their own. ANSWERS: the rows of the four ways are compared."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'
PROGRAM_ = {**os.environ, 'PGOPTIONS': '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3 -c standard_conforming_strings=on'}  # as Dispatch opens its connections (store.go)
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env=PROGRAM_)
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:400], flush=True); sys.exit(2)
    return g.stdout.strip()
if psql('show jit') != 'off': print('PROVES NOTHING: JIT is on, and Dispatch turns it off'); sys.exit(2)
print('JIT IS OFF, as on each connection of Dispatch', flush=True)
q = lambda s: 'null' if s is None else "'" + str(s).replace("'", "''") + "'"
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'")
if not where: psql('create schema if not exists z_places; create extension pg_buffercache schema z_places;'); where = 'z_places'
if psql('show debug_io_direct') != 'data' and not SMALL: print('PROVES NOTHING: the reads are not direct, so the machine would keep the pages'); sys.exit(2)
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
SEES = psql("select string_agg(key, ',' order by key) from public.projects").replace("'", ''); ROLE = opt.get('role', 'none')
if ROLE != 'none' and psql(f"select has_table_privilege('{ROLE}', 'public.search_text_versions', 'select')") != 't': print(f'PROVES NOTHING: {ROLE} may not read'); sys.exit(2)
print(f"THE ROLE: {ROLE}, its rule on the other kinds' words: {psql('select string_agg(left(coalesce(qual, chr(63)), 40), chr(32)) from pg_policies where tablename = ' + chr(39) + 'search_text_versions' + chr(39) + ' and ' + chr(39) + ROLE + chr(39) + ' = any(roles)')}", flush=True)
rows = json.load(open(sys.argv[1])); rows = rows if isinstance(rows, list) else list(rows.values())[0]; texts = sorted({r['query'] for r in rows if r.get('kinds', 'all') == 'all' and 2 <= len(r['query'].split()) <= 4 and '"' not in r['query'] and '-' not in r['query']}); random.Random(73771).shuffle(texts); N = int(opt.get('questions', 6)); texts = texts[:N]
newest = psql('select max(created_at) from public.document_search'); most = psql("select project_key from public.document_search where project_key is not null group by 1 order by count(*) desc limit 1"); viewer = psql("select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"); who = json.dumps({'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True})
SQL = {k: open(os.path.join(HERE, f'alone-{k}.sql')).read() for k in ('held', 'open')}; CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); assert all(len(CUT.findall(t)) > 3 for t in SQL.values()), 'the statement holds no past time'
WAYS = {'held, 4 MB': ('held', '4MB'), 'held, 64 MB': ('held', '64MB'), 'open, 4 MB': ('open', '4MB'), 'open, 64 MB': ('open', '64MB')}; WAYS = {k: v for i, (k, v) in enumerate(WAYS.items()) if str(i) in opt.get('ways', '0123')}; LIMIT = opt.get('limit', '30')
def sent(way, x, how):
    k, mem = WAYS[way]; cut = x['cut']; args = [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60, '{}', '', '', None, who, viewer, 'false', cut]
    return f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local track_io_timing = on;\nset local work_mem = '{mem}';\nset local statement_timeout = '{LIMIT}s';\nselect set_config('dispatch.viewer_sees', '{SEES}', true), set_config('dispatch.viewer_person', 'alice', true), set_config('dispatch.viewer_session', '', true), set_config('dispatch.viewer_project', '', true), set_config('dispatch.viewer_open', 'true', true) \\g /dev/null\nset local role {ROLE};\nprepare z_a as {CUT.sub(q(cut), SQL[k]).strip().rstrip(';')};\n{how}execute z_a({', '.join(q(a) if not isinstance(a, int) else str(a) for a in args)});\nrollback;\n"
def plan(way, x):
    t = psql(sent(way, x, 'explain (analyze, buffers, format json) '), may=True)
    return None if t is None else json.loads(t[t.index('['):])[0]
total = lambda n: n.get('Actual Total Time', 0) * n.get('Actual Loops', 0)
def walk(n, up=''):
    yield n, up
    for c in n.get('Plans', []): yield from walk(c, n.get('Subplan Name') or up)
def own(n): return total(n) - sum(total(c) for c in n.get('Plans', []) if c.get('Parent Relationship') not in ('InitPlan',))
asked = []
for i, t in enumerate(texts):
    for d in map(int, opt.get('days', '6,14,24,42').split(',')): asked.append(dict(i=i, text=t, days=d, project=most if (i + d // 2) % 2 else '', cut=psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")))
print(f'ASKED: {len(asked)} searches of {len(texts)} texts, {sum(bool(x["project"]) for x in asked)} in one project', flush=True); got = collections.defaultdict(list); bad = 0
for n, x in enumerate(asked):
    line = []; seen = {}
    for way in WAYS:
        emptied(); c = plan(way, x); w = [plan(way, x) for _ in range(int(opt.get('passes', 2)))]; w = [v for v in w if v]; w = min(w, key=lambda v: v['Execution Time']) if w else None; got[way].append((x, c, w)); out.write(json.dumps(dict(n=n, way=way, days=x['days'], one=bool(x['project']), cold=c, warm=w)) + '\n'); ms = lambda v: 'over ' + LIMIT + ' s' if v is None else f"{v['Execution Time'] + v['Planning Time']:.0f}"; line.append(f"{way} {ms(c)} / {ms(w)}"); a = psql(sent(way, x, ''), may=True); seen[way] = None if a is None else hashlib.sha256(a.encode()).hexdigest()
    same = len({v for v in seen.values() if v}) <= 1; bad += not same; out.flush()
    for way in WAYS:
        v = got[way][-1][2] or got[way][-1][1]
        if v:
            z = sorted(((own(m), m, up) for m, up in walk(v['Plan'])), key=lambda y: -y[0])[:9]; [print(f"  NODE, search {n}, {way}: {t:.0f} ms of its own | {m['Node Type']} {m.get('Relation Name') or m.get('CTE Name') or m.get('Function Name') or ''} {m.get('Alias', '')} {m.get('Index Name', '')} in {up or 'the page'} | {m.get('Actual Loops', 0):,} times, {m.get('Actual Rows', 0):,.0f} rows and {m.get('Rows Removed by Filter', 0):,.0f} left out each | blocks {m.get('Shared Hit Blocks', 0) + m.get('Shared Read Blocks', 0):,}", flush=True) for t, m, up in z]
    print(f"SEARCH {n}, {x['days']} days, {'one project' if x['project'] else 'every project'}: emptied / in memory, ms: {' | '.join(line)} | answers {'the same' if same else 'DIFFER'}", flush=True)
at = lambda v, f: sorted(v)[max(0, -(-int(len(v) * f * 1000) // 1000) - 1)]
for way in WAYS:
    for k, name in ((1, 'emptied'), (2, 'in memory')):
        v = [(g[k]['Execution Time'] + g[k]['Planning Time']) if g[k] else float(LIMIT) * 1000 for g in got[way]]; print(f"ALL, {way}, {name}: middle {at(v, .5):.0f} ms, largest but one {sorted(v)[max(0, len(v) - 2)]:.0f}, largest {max(v):.0f}, over 1 s {sum(y > 1000 for y in v)} of {len(v)} | planning, middle {at([g[k]['Planning Time'] for g in got[way] if g[k]] or [0], .5):.0f}", flush=True)
for way in WAYS:
    for k, name in ((1, 'emptied'), (2, 'in memory')):
        parts, nodes, blocks = collections.defaultdict(list), collections.defaultdict(list), collections.defaultdict(list)
        for g in got[way]:
            if not g[k]: continue
            one, each = collections.Counter(), collections.Counter()
            for v, up in walk(g[k]['Plan']):
                s = v.get('Subplan Name', '')
                if s.startswith('CTE '): one[s] += total(v); blocks[s].append(v['Shared Read Blocks'])
                each[f"{v['Node Type']} {v.get('Relation Name') or v.get('CTE Name') or v.get('Function Name') or ''} {v.get('Index Name', '')}".strip() + (f' in {up}' if up else '') + (' LOSSY' if v.get('Lossy Heap Blocks') else '')] += own(v)
            for s, t in one.items(): parts[s].append(t)
            for s, t in each.items(): nodes[s].append(t)
        n = max(1, sum(bool(g[k]) for g in got[way])); print(f'PARTS, {way}, {name}, mean ms: ' + ', '.join(f"{s[4:]} {sum(v) / n:.0f} ({sum(blocks[s]) / n:,.0f} blocks from disk)" for s, v in sorted(parts.items(), key=lambda y: -sum(y[1]))[:8]), flush=True); print(f'THE DEAREST, {way}, {name}, mean ms of their own: ' + '; '.join(f'{s} {sum(v) / n:.0f}' for s, v in sorted(nodes.items(), key=lambda y: -sum(y[1]))[:8]), flush=True)
sys.exit(1 if bad else 0)
