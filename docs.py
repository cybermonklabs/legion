"""docs.py <replay.json> <out dir> [db=z_fill_a] [most=400] [big=20] [five=6] [aims=7350,12000,21000] [limit=60]

The documents part of the program's read of the words, for each recorded search at a past time that may find documents, in these forms:
  A  today's: the word index is asked for the query itself, phrases and all
  B  #17925's: the word index is asked for the words alone, by a CASE that PostgreSQL works out while it plans
  C  B with the CASE in a sub-select, so that the planner sees no value
  O  C, where each document's words are unpacked once, for the phrase test and the rank together
Three passes, each printed when it ends: how many documents each search finds and the way that each form takes to them; the rows of
C and their order beside today's; and for the searches with the most documents the time and blocks of each form with all in memory
(each runs two times and the second counts), with and without the rank. Then searches made of the commonest words of the copy, five for
each wanted number of documents: alone and five at once, with and without helpers. It prints numbers and ids of searches, no word.
Exit 1: a form gives other rows or another order than today's. Exit 2: it proves nothing.
"""
import collections, json, os, random, statistics as S, subprocess, sys, threading, time, traceback, urllib.parse as U
HERE = os.path.dirname(os.path.abspath(__file__)); opt = dict(a.split('=', 1) for a in sys.argv[3:]); rows = json.load(open(sys.argv[1])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
sys.excepthook = lambda *e: (traceback.print_exception(*e), sys.stdout.flush(), sys.stderr.flush(), os._exit(2))
def stop(why): print('PROVES NOTHING:', why); sys.exit(2)
def q(v): return 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"
p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt.get('db', 'z_fill_a')))
PROGRAM = '-c jit=off -c default_transaction_isolation=read\\ committed -c datestyle=ISO -c intervalstyle=postgres -c extra_float_digits=3 -c standard_conforming_strings=on'
def psql(text, may=False):
    r = subprocess.run(['psql', dsn, '-XqAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': PROGRAM})
    if r.returncode and may and 'statement timeout' in r.stderr: return None
    if r.returncode: stop('a statement failed: ' + ' '.join(w for w in r.stderr.split() if w.isalpha())[:80])
    return r.stdout
WORDS = "(case when $2 = '' or querytree(q.tsq) = 'T' then q.tsq else regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery end)"
opener, docs = open(os.path.join(HERE, 'docs-8651.sql')).read().split('\n--DOCUMENTS\n'); cut = docs.index('union all'); one, two = docs[:cut], docs[cut:]
ASKED = '     and v.search @@ q.tsq and '; RANK = 'ts_rank_cd(v.search, q.tsq, 32)'
if one.count(ASKED) != 1 or docs.count(RANK) != 2: stop('the documents part is not the one this script knows')
phrase = f"     and (case when {WORDS} = q.tsq then true when a.project_key = $2 then v.search @@ q.tsq else false end)\n     and "
FORM = {'A': one + two, 'B': one.replace(ASKED, f"     and v.search @@ {WORDS}\n" + phrase) + two, 'C': one.replace(ASKED, f"     and v.search @@ (select {WORDS} from q)\n" + phrase) + two}
JOINED = 'join projects p on p.key = a.project_key, q'; part = FORM['C'][:-len(two)]
if part.count(JOINED) != 1 or part.count(RANK) != 1 or part.count('v.search @@ q.tsq else false') != 1: stop('the join of the documents part is not the one this script knows')
FORM['O'] = part.replace(JOINED, "join projects p on p.key = a.project_key cross join lateral (select v.search || ''::tsvector as search where a.project_key = p.key and v.created_at <= '@CUT@'::timestamptz offset 0) once, q").replace(RANK, RANK.replace('v.search', 'once.search')).replace('v.search @@ q.tsq else false', 'once.search @@ q.tsq else false') + two
BROKEN = FORM['C'].replace('then v.search @@ q.tsq else false end)', 'then true else false end)', 1)
if BROKEN == FORM['C']: stop('the control breaks nothing')
for f in 'AC': FORM[f + ' without rank'] = FORM[f].replace(RANK, '0::real')
TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; LIMIT = opt.get('limit', '60')
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local statement_timeout = '{LIMIT}s';\n"
viewer = psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)""").strip()
who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
def args(r): ask = dict(U.parse_qsl(U.urlsplit(r['target']).query)); return ask.get('project', ''), ', '.join(q(v) for v in (r['query'], ask.get('project', ''), 100, r['query'], '{}', '', '', None, who, viewer))
def prepared(f, r, select): return f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\n{select} from ({(BROKEN if f == 'X' else FORM[f]).replace('@CUT@', r['as_of'])}) m;\n"
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
def planned(f, r, how):
    got = psql(BEGIN + prepared(f, r, 'select count(*), sum(r)') + f"explain ({how}format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
    return None if got is None else json.loads(got)[0]
def way(plan):
    for n in nodes(plan['Plan']):
        if n.get('Relation Name') == 'document_search' and '@@' in str(n.get('Recheck Cond', '')) + str(n.get('Filter', '')): return ('index' if n['Node Type'] == 'Bitmap Heap Scan' else 'whole table' if n['Node Type'] == 'Seq Scan' else n['Node Type'] + ' ' + n.get('Index Name', '')), n['Plan Rows'], n['Total Cost']
    return 'other', 0, 0
print('SERVER', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('random_page_cost', 'seq_page_cost', 'cpu_operator_cost', 'cpu_tuple_cost', 'effective_cache_size', 'max_parallel_workers_per_gather', 'shared_buffers', 'debug_io_direct')").strip())
print('DOCUMENTS HERE', psql("select 'pages', c.relpages, 'rows', c.reltuples::bigint, 'outside pages', t.relpages, 'outside chunks', t.reltuples::bigint, 'word index pages', (select relpages from pg_class where oid = 'public.document_search_vector'::regclass) from pg_class c join pg_class t on t.oid = c.reltoastrelid where c.oid = 'public.document_search'::regclass").strip().replace('\t', ' '))
print('THEIR SIZES', psql("select count(*), 'sum', sum(s), 'middle', percentile_cont(0.5) within group (order by s), 'p95', percentile_cont(0.95) within group (order by s), 'largest', max(s), 'outside', count(*) filter (where s > 2000) from (select pg_column_size(search) s from public.document_search) x").strip().replace('\t', ' '))
want = [r for r in rows if r.get('as_of') and (r['kinds'] == 'all' or 'document' in str(r['kinds']))][:int(opt.get('most', 400))]
if not want: stop('no recorded search may find documents')
made, bad, t0 = [], 0, time.time(); byn = {}
def passed(what): print(f'-- {what} {time.time() - t0:.0f} s', flush=True)
for r in want:
    project, a = args(r)
    size = psql(BEGIN + f"set local enable_seqscan = off;\nprepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect count(*), coalesce(sum(size), 0), count(*) filter (where mine), coalesce(sum(size) filter (where mine), 0), (select q.tsq::text ~ '<[0-9]*-?>' from q), (select q.tsq::text ~ '!' from q), (select numnode(q.tsq) from q) from (select pg_column_size(v.search) as size, ($2 = '' or a.project_key = $2) and v.created_at <= '{r['as_of']}'::timestamptz as mine from public.document_search v join public.artifacts a on a.id = v.artifact_id, q where querytree(q.tsq) <> 'T' and v.search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery offset 0) d;\nexecute z_d({a});\nrollback;\n").strip('\n').split('\t')
    m = dict(n=r['n'], mode=r['mode'], one=bool(project), found=int(size[0]), bytes=int(size[1]), mine=int(size[2]), mine_bytes=int(size[3]), phrase=size[4] == 't', minus=size[5] == 't', nodes=int(size[6] or 0), forms={})
    for f in 'ABCO': w = way(planned(f, r, '')); m['forms'][f] = dict(way=w[0], estimate=w[1], cost=w[2])
    made.append(m); byn[r['n']] = r
SHAPE = {f: collections.Counter(m['forms'][f]['way'] for m in made) for f in 'ABCO'}; KIND = lambda ms: f"{len(ms)} (one project {sum(m['one'] for m in ms)}, with a phrase {sum(m['phrase'] for m in ms)}, by meaning {sum(m['mode'] == 'meaning' for m in ms)})"
print('SEARCHES THAT MAY FIND DOCUMENTS', KIND(made))
for f in 'ABCO': print('WAY', f, dict(SHAPE[f]), '| through the whole table:', KIND([m for m in made if m['forms'][f]['way'] == 'whole table']))
v = sorted(m['mine'] for m in made); b = sorted(m['mine_bytes'] for m in made); at = lambda v, p: v[min(len(v) - 1, int(len(v) * p))]
print('FOUND DOCUMENTS of the project and the time: middle', at(v, .5), 'p75', at(v, .75), 'p95', at(v, .95), 'most', v[-1], '| MB: middle', round(at(b, .5) / 1e6), 'p75', round(at(b, .75) / 1e6), 'p95', round(at(b, .95) / 1e6), 'most', round(b[-1] / 1e6)); passed('ways')
for m in made:
    r = byn[m['n']]; got = {f: psql(BEGIN + prepared(f, r, 'select m.id, m.created_at, m.r').replace(') m;', ') m order by m.r desc, m.created_at desc, m.id;') + f"execute z_d({args(r)[1]});\nrollback;\n", may=True) for f in ('ACOX' if m['phrase'] and m['one'] else 'ACO')}
    m['rows'] = None if got['A'] is None else got['A'].count('\n'); m['same'] = None if None in (got['A'], got['C']) else got['A'] == got['C']; m['same_once'] = None if None in (got['A'], got['O']) else got['A'] == got['O']; m['control'] = got.get('X') and got['X'] != got['A']
    if m['same'] is False: bad += 1; print('DIFFERS FROM TODAY', m['n'], m['rows'], 'rows today,', got['C'].count('\n'), 'with C')
if any(m['same_once'] is False for m in made): bad += 1; print('O DIFFERS FROM TODAY in', sum(m['same_once'] is False for m in made))
print('O GIVES THE SAME ROWS IN THE SAME ORDER', sum(bool(m['same_once']) for m in made), 'of', len(made)); yes = [m for m in made if m['same']]; print('C GIVES THE SAME ROWS IN THE SAME ORDER', len(yes), 'of', len(made), '| of them with a row', KIND([m for m in yes if m['rows']]), '| rows compared', sum(m['rows'] for m in yes), '| not compared, over the limit:', sum(m['same'] is None for m in made))
print('CONTROL: C without its phrase test gives other rows than today in', sum(bool(m['control']) for m in made), 'of', sum(m['phrase'] and m['one'] for m in made), 'searches with a phrase in one project'); passed('rows and order')
big = sorted(made, key=lambda m: -m['mine_bytes'])[:int(opt.get('big', 20))]
for m in big:
    for f in FORM:
        h = 'analyze, buffers, timing off, '; r = byn[m['n']]; ran = planned(f, r, h); ran = planned(f, r, h) if ran else None
        m['forms'].setdefault(f, {}).update(ms=ran and ran['Execution Time'], blocks=ran and ran['Plan']['Shared Hit Blocks'] + ran['Plan']['Shared Read Blocks'], disk=ran and ran['Plan']['Shared Read Blocks'], helpers=max([n.get('Workers Launched', 0) for n in nodes(ran['Plan'])], default=0) if ran else None)
for m in made: out.write(json.dumps(m) + '\n')
out.flush()
ms = lambda v: 'over the limit' if v is None else f'{v:.0f}'
print('search | project | phrase | minus | found | MB | of the project and the time | MB | rows | A ms, way | B ms, way | C ms, way | A without rank | C without rank | blocks A | B | C | from disk C')
for m in big:
    F = m['forms']; print(m['n'], '|', 'one' if m['one'] else 'every', '|', 'yes' if m['phrase'] else 'no', '|', 'yes' if m['minus'] else 'no', '|', m['found'], '|', round(m['bytes'] / 1e6), '|', m['mine'], '|', round(m['mine_bytes'] / 1e6), '|', m['rows'], '|', ' | '.join(f"{ms(F[f]['ms'])}, {F[f]['way']}" for f in 'ABC'), '|', ms(F['A without rank']['ms']), '|', ms(F['C without rank']['ms']), '|', ' | '.join(str(F[f]['blocks']) for f in 'ABC'), '|', F['C']['disk'])
passed('times')
HELPED = 'set local max_parallel_workers_per_gather = 4;\nset local parallel_setup_cost = 0;\nset local parallel_tuple_cost = 0;\nset local min_parallel_table_scan_size = 0;\nset local min_parallel_index_scan_size = 0;\n'
def numbers(f, r):
    extra, f = (HELPED, f.removesuffix(', helped')) if f.endswith(', helped') else ('', f)
    got = psql(BEGIN + extra + prepared(f, r, 'select count(*), sum(r)') + f"explain (analyze, buffers, timing off, format json) execute z_d({args(r)[1]});\nrollback;\n", may=True)
    if got is None: return float(LIMIT) * 1000, None, 0
    plan = json.loads(got)[0]; return plan['Execution Time'], plan['Plan']['Shared Read Blocks'], sum(n.get('Workers Launched', 0) for n in nodes(plan['Plan']))
print('PROCESSOR. helped = four helpers allowed and their cost set to nothing.', psql("select string_agg(name || ' ' || setting, ', ' order by name) from pg_settings where name in ('max_parallel_workers', 'max_worker_processes')").strip())
words = psql("select w from (select unnest(most_common_elems::text::text[]) w, unnest(most_common_elem_freqs[:array_length(most_common_elems::text::text[], 1)]) f from pg_stats where schemaname = 'public' and tablename = 'document_search' and attname = 'search') x where w ~ '^[a-z]{3,}$' order by f desc limit 60").split(); last = max(r['as_of'] for r in want)
def sized(text, project='', phrase=False):
    r = dict(query=f'"{text}"' if phrase else text, target='/x?q=x' + ('&project=' + project if project else ''), as_of=last, n='made'); got = psql(BEGIN + f"set local enable_seqscan = off;\nselect count(*), coalesce(sum(s), 0) from (select pg_column_size(v.search) s from public.document_search v join public.artifacts a on a.id = v.artifact_id where a.kind = 'doc' and v.created_at <= '{last}'" + (f" and a.project_key = {q(project)}" if project else '') + f" and v.search @@ (select websearch_to_tsquery('english', {q(text)})) offset 0) x;\nrollback;\n").split('\t')
    return int(got[0]), int(got[1]), r
pick = random.Random(7377); pool = [w for w in words] + [' '.join(pick.sample(words, 2)) for _ in range(140)] if len(words) > 5 else []
pool = [x for x in map(sized, dict.fromkeys(pool)) if x[0]]; most = psql("select project_key from public.artifacts where kind = 'doc' group by 1 order by count(*) desc limit 1").strip(); phrased = [x for x in (sized(t, most, True) for t in dict.fromkeys(pick.sample(words, 2)[0] + ' ' + pick.sample(words, 1)[0] for _ in range(120))) if x[0]] if len(words) > 5 else []; print('made searches from the', len(words), 'commonest words here:', len(pool), ', documents', min((x[0] for x in pool), default=0), 'to', max((x[0] for x in pool), default=0)); passed('sizes')
def bytable(f, r):
    got = psql(BEGIN + 'set local max_parallel_workers_per_gather = 0;\n' + prepared(f, r, 'select count(*), sum(r)') + f"""execute z_d({args(r)[1]});
select coalesce(o.relname, 'outside part of ' || (select b.relname from pg_class b where b.reltoastrelid = coalesce(x.indrelid, c.oid))), pg_stat_get_xact_blocks_fetched(c.oid) from pg_class c left join pg_index x on x.indexrelid = c.oid left join pg_class t on t.oid = coalesce(x.indrelid, c.oid) left join pg_class o on o.oid = c.oid and t.relkind <> 't' where pg_stat_get_xact_blocks_fetched(c.oid) > 20 and c.relnamespace <> 'pg_catalog'::regnamespace order by 2 desc limit 8;
rollback;
""", may=True)
    return 'over the limit' if got is None else ', '.join(' '.join(l.split('\t')) for l in got.strip().split('\n')[1:])
for f in 'AC':
    r = dict(query='-' + words[0], target='/x?q=x', as_of=last, n='made'); w = way(planned(f, r, '')); got = [numbers(f, r) for _ in range(2)]
    print(f"ONE EXCLUSION ALONE, {f}: {w[0]}, estimate {w[1]}, cost {w[2]:.0f} | {ms(got[1][0])} ms, blocks {((planned(f, r, 'analyze, buffers, timing off, ') or {}).get('Plan') or {}).get('Shared Hit Blocks')}, helpers {got[1][2]}", flush=True)
for aim, sort, made_ in [(int(x), k, v) for x in opt.get('aims', '7350,12000,21000').split(',') for k, v in (('words alone, every project', pool), ('a phrase, one project', phrased))]:
    five = sorted(made_, key=lambda x: abs(x[0] - aim))[:5]
    if len(five) < 5: print('NO FIVE SEARCHES for', aim, sort); continue
    docs_, mb = S.mean(x[0] for x in five), S.mean(x[1] for x in five) / 1e6
    print(f"AIM {aim}, {sort}: five searches with", ', '.join(f"{x[0]} documents {x[1] / 1e6:.0f} MB" for x in five))
    for f in 'ACO': print(f'  BLOCKS BY TABLE, the first of them, {f}, no helpers:', bytable(f, five[0][2]))
    for f in ('A', 'C', 'O', 'C without rank', 'C, helped', 'O, helped'):
        alone, beside, disk, helpers = [], [], [], []
        def go(r, into, count=True):
            x = numbers(f, r)
            if count: into.append(x[0]); disk.append(x[1]); helpers.append(x[2])
        for x in five: go(x[2], alone, False)
        for _ in range(int(opt.get('five', 6))):
            for x in five: go(x[2], alone)
            T = [threading.Thread(target=go, args=(x[2], beside)) for x in five]; [t.start() for t in T]; [t.join() for t in T]
        one = S.median(alone); print(f"  {f}: alone middle {ms(one)} ms, largest {ms(max(alone))} | five at once middle {ms(S.median(beside))} ms, largest {ms(max(beside))} | alone, per 1,000 documents {one / docs_ * 1000:.1f} ms, per MB {one / mb:.2f} ms | helpers in the middle {S.median(helpers):.0f} | from disk at most {max(d or 0 for d in disk)}")
        out.write(json.dumps(dict(form=f, aim=aim, sort=sort, sizes=[x[:2] for x in five], alone=alone, five=beside, helpers=helpers)) + '\n'); out.flush()
passed('processor')
if not any(m['rows'] for m in made): stop('no search has a row')
if not any(m['control'] for m in made): stop('the control was not seen')
sys.exit(1 if bad else 0)
