"""layout.py <replay.json> <out dir> db=<database> [loop=off] [turns=2] [rows=<replay numbers>] [evict=<database with z_places.pg_buffercache_evict_all>] [fail=<exit code>] [check=parts]

How the vectors of meaning_vectors lie, and how search_texts_copied reads them. It prints no name of a project and no word.
1. Partitions, and for each kind and each sort of project of the recorded searches (largest, other, all together): rows, the pages that
   hold them, first and last page, and how many rows of other kinds or projects stand in the same pages.
2. For one recorded search by meaning of each sort of project, asked as the program asks (the three kinds, each by its own call, for the first 1,500 issues or 6,000 texts): the plan
   inside the function with its blocks, and the blocks, reads and milliseconds of each table. loop=off gives the function
   enable_nestloop = off for each call alone, in a transaction that is rolled back.
Each call runs `turns` times; every one is printed. With evict= the server's memory is emptied right before the first turn of each call, so that turn
reads everything from disk, and the next one shows what the first left in memory. check=parts only says whether more than one partition holds rows.
Exit 2, or the code of fail=: it proves nothing.
"""
import collections, json, os, re, subprocess, sys, traceback, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); rows = json.load(open(sys.argv[1])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
sys.excepthook = lambda *e: (traceback.print_exception(*e), sys.stdout.flush(), sys.stderr.flush(), os._exit(int(opt.get('fail', 2))))
def stop(why): print('PROVES NOTHING:', why); sys.stdout.flush(); os._exit(int(opt.get('fail', 2)))
def q(v): return 'null' if v is None else "'" + str(v).replace("'", "''") + "'"
p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db']))
def psql(text, both=False, to=None):
    r = subprocess.run(['psql', to or dsn, '-XqAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off -c datestyle=ISO'})
    if r.returncode: stop('a statement failed: ' + ' '.join(w for w in r.stderr.split() if re.fullmatch(r'[a-z_]+', w))[:120])
    return (r.stdout, r.stderr) if both else r.stdout
FN = 'public.search_texts_copied(text, text, timestamptz, text, vector, bigint)'; KINDS = ('ask_part', 'issue', 'message_block')
if psql(f"select to_regprocedure({q(FN)}) is not null").strip() != 't': stop('this database has no search_texts_copied')
HEAD, TAIL = (f'begin;\nalter function {FN} set enable_nestloop = off;\n', 'rollback;\n') if opt.get('loop') == 'off' else ('', '')
print('THE FUNCTION HAS' + (', for each call here with enable_nestloop = off beside it,' if HEAD else ''), psql(f"select array_to_string(proconfig, ', ') from pg_proc where oid = {q(FN)}::regprocedure").strip())
def named(r): return (U.parse_qs(U.urlsplit(r['target']).query).get('project') or [None])[0]
pick = opt['rows'].split(',') if opt.get('rows') else []; asked = {}
for r in sorted((r for r in rows if r['mode'] == 'meaning' and r.get('vector') and r['kinds'] == 'all'), key=lambda r: r['as_of'], reverse=True):
    sort = {True: 'no project', False: r['project']}[named(r) is None]
    if (str(r['n']) in pick) if pick else sort not in asked: asked.setdefault(sort, r)
if len(asked) != 3: stop(f'recorded searches of {len(asked)} sorts of project, and three are wanted')
where = {s: '' if s == 'no project' else f" and m.project_key = {q(named(r))}" for s, r in asked.items()}
parts = psql("select count(*), count(*) filter (where pg_relation_size(c.oid) > 0) from pg_inherits i join pg_class c on c.oid = i.inhrelid where i.inhparent = 'public.meaning_vectors'::regclass").strip().split('\t'); print('PARTITIONS', parts[0], 'of which hold rows', parts[1])
if opt.get('check') == 'parts':
    if int(parts[1]) < 2: stop('the vectors lie in one partition')
    sys.exit(0)
for sort, cond in where.items():
    for kind in KINDS:
        x = psql(f"""with mine as materialized (select m.tableoid part, (m.ctid::text::point)[0]::bigint page from public.meaning_vectors m where m.kind = {q(kind)}{cond}),
 pages as materialized (select part, page, count(*) n from mine group by 1, 2),
 runs as (select count(*) n from (select page - lag(page) over (partition by part order by page) gap from pages) g where gap is distinct from 1),
 whole as (select count(*) n from public.meaning_vectors m join pages on pages.part = m.tableoid and pages.page = (m.ctid::text::point)[0]::bigint)
 select (select coalesce(sum(n), 0) from pages), (select count(distinct part) from pages), (select count(*) from pages), (select min(page) from pages), (select max(page) from pages), (select n from runs), (select n from whole),
  (select sum(pg_relation_size(part) / 8192) from (select distinct part from pages) t)""").strip().split('\t')
        print(f'LIES {sort}, {kind}: rows {x[0]} in {x[1]} partitions, pages {x[2]}, first {x[3]}, last {x[4]}, unbroken runs of pages {x[5]}, rows of every sort in these pages {x[6]}, pages of these partitions {x[7]}')
        out.write(json.dumps({'sort': sort, 'kind': kind, 'lies': x}) + '\n')
def walk(n, deep=0):
    yield n, deep
    for c in n.get('Plans', []): yield from walk(c, deep + 1)
LOAD = "load 'auto_explain'; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set auto_explain.log_nested_statements = on; set auto_explain.log_format = 'json'; set auto_explain.log_level = 'notice'; set client_min_messages = 'notice'; set auto_explain.log_min_duration = 0;\n"
COUNT = "select 'IO', backend_type, context, coalesce(sum(reads), 0), coalesce(sum(read_bytes), 0), round(coalesce(sum(read_time), 0)::numeric, 1) from pg_stat_io where object = 'relation' group by 2, 3 having sum(reads) > 0;\n"
def read(text):
    at = collections.Counter()
    for l in text.splitlines():
        c = l.split('\t')
        if c[0] == 'IO': at['reads'] += int(c[3]); at['bytes'] += int(float(c[4])); at['ms'] += float(c[5]); at['long'] += int(c[3]) if c[2] == 'bulkread' else 0
    return at
model = psql("select model from public.embeddings where kind = 'issue' and embedding is not null and model is not null limit 1").strip()
for sort, r in asked.items():
    for kind in KINDS:
        for turn in range(1, int(opt.get('turns', 2)) + 1):
            call = f"select count(*) from public.search_texts_copied({q(kind)}, {q(model)}, {q(r['as_of'])}, {q(named(r))}, {q('[' + ','.join(repr(float(v)) for v in r['vector']) + ']')}::vector, {1500 if kind == 'issue' else 6000});\n"
            if turn == 1 and opt.get('evict'): psql('select count(*) from z_places.pg_buffercache_evict_all();', to=U.urlunsplit(p._replace(path='/' + opt['evict'])))
            before = read(psql('select pg_stat_force_next_flush();\n' + COUNT)); got, told = psql('set search_path = public;\n' + LOAD + HEAD + call + TAIL, True); after = read(psql('select pg_stat_force_next_flush();\n' + COUNT))
            plans = []
            for m in re.finditer(r'duration: ([0-9.]+) ms  plan:\n', told):
                try: plans.append((float(m[1]), json.JSONDecoder().raw_decode(told[m.end():].lstrip())[0]['Plan']))
                except ValueError: stop('a plan could not be read')
            inner = [(ms, pl) for ms, pl in plans if any(n.get('Relation Name', '').startswith('meaning_vectors') and n.get('Alias', '').startswith('c') for n, _ in walk(pl))]
            if len(inner) != 1: stop(f'{len(inner)} of {len(plans)} plans read the vectors')
            ms, pl = inner[0]; d = {k: round(after[k] - before[k], 1) for k in ('reads', 'bytes', 'ms', 'long')}; table = collections.defaultdict(lambda: [0, 0, 0.0])
            print(f"ASKED {sort}, search {r['n']}, {kind}, turn {turn}: {got.strip().splitlines()[-1]} rows, {ms:.0f} ms, blocks touched {pl.get('Shared Hit Blocks', 0) + pl.get('Shared Read Blocks', 0)}, of these read {pl.get('Shared Read Blocks', 0)}; the server's own count: reads {d['reads']}, blocks {d['bytes'] // 8192:.0f}, in large-table reads {d['long']}, {d['ms']} ms")
            shape = collections.OrderedDict()
            for n, deep in walk(pl):
                kids = n.get('Plans', []); own = [n.get(k, 0) - sum(c.get(k, 0) for c in kids if c.get('Parent Relationship') != 'InitPlan' or True) for k in ('Shared Hit Blocks', 'Shared Read Blocks')]
                name = re.sub(r'^meaning_vectors_(p_[a-z0-9_]+?|default)(_(pkey|.*idx.*|.*embedding.*))?$', lambda m: 'a partition of meaning_vectors' + (', index' if m[2] else ''), n.get('Relation Name') or n.get('Index Name') or '')
                key = (deep, n['Node Type'] + (' ' + n['Join Type'] if n.get('Join Type') else '') + (' PARALLEL' if n.get('Parallel Aware') else ''), name); s = shape.setdefault(key, [0, 0, 0, 0, 0, 0]); loops = n.get('Actual Loops', 1)
                for i, v in enumerate((1, n.get('Actual Rows', 0) * loops, loops, own[0], own[1], n.get('Actual Total Time', 0) * loops)): s[i] += v
            for (deep, what, name), s in shape.items(): print(f"PLAN {sort}, {kind}, turn {turn} {'  ' * deep}{what}{' of ' + name if name else ''}{f' x{s[0]}' if s[0] > 1 else ''}: rows {s[1]:.0f}, loops {s[2]:.0f}, blocks {s[3] + s[4]}, read {s[4]}, ms over all processes {s[5]:.0f}")
            out.write(json.dumps({'sort': sort, 'n': r['n'], 'kind': kind, 'turn': turn, 'ms': ms, 'io': d, 'plan': pl}) + '\n'); out.flush()
if 'enable_nestloop' in psql(f"select array_to_string(proconfig, ', ') from pg_proc where oid = {q(FN)}::regprocedure"): stop('the setting stayed on the function')
print('LOOKED AT', len(asked), 'searches' + (', the memory emptied before the first turn of each call' if opt.get('evict') else ''))
