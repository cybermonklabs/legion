"""fnpair.py <replay.json> <out dir> db=<database> new=<file beside this one> [turns=6] [rows=<replay numbers>] [name=search_texts_copied] [queued=<owners>]: the function as it stands in the database against another text of it.
The other text gets a name of its own (z_other_<name>), and everything it makes is rolled away at the end. For each recorded search and each of the three kinds it gives
1. the answers of both: ids, what they cover, distances to the last digit, and their order;
2. the plan inside both: the same nodes on the same tables, whether the copies are joined by a hash join, read by a bitmap scan, and whether a vector goes through the join;
3. the time and the blocks of both, alone and five at once, in memory, the order of the two turned round from turn to turn.
4. with queued=: the same answers and times once more while so many owners of each kind wait in meaning_vectors_owner_repairs. Their rows are removed after it.
It prints no name of a project and no word. Exit 0: the same answers and plans. 1: one differs. 2: it proves nothing."""
import collections, hashlib, json, os, re, statistics as S, subprocess, sys, threading, time, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); rows = json.load(open(sys.argv[1])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); NAME = opt.get('name', 'search_texts_copied'); OTHER = 'z_other_' + NAME; KINDS = ('ask_part', 'issue', 'message_block')
p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); q = lambda v: 'null' if v is None else "'" + str(v).replace("'", "''") + "'"
def stop(why): print('PROVES NOTHING:', why); sys.stdout.flush(); os._exit(2)
def psql(text, both=False):
    r = subprocess.run(['psql', dsn, '-XqAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off -c datestyle=ISO -c statement_timeout=120s'})
    if r.returncode: stop('a statement failed: ' + re.sub(r"'[^']{20,}'", "'..'", r.stderr)[-300:])
    return (r.stdout, r.stderr) if both else r.stdout
text = open(os.path.join(HERE, opt['new'])).read(); assert re.search(r'\b' + NAME + r'\b', text); had = set(psql("select oid::regprocedure::text from pg_proc where pronamespace = 'public'::regnamespace").split('\n'))
text = re.sub(r'(?im)^\s*drop function[^;]*;', '', text); text = re.sub(r'\b' + NAME + r'\b', OTHER, text); text = re.sub(r'(?i)create function', 'create or replace function', text)
was = [l for l in psql(f"select oid::regprocedure::text from pg_proc where proname = '{NAME}'").split('\n') if l]
if len(was) != 1: stop(f'{len(was)} functions have the name')
kept = {n: psql(f"select pg_get_functiondef(oid) from pg_proc where oid::regprocedure::text = {q(n)}") for n in had if n and re.search(r'(?i)function\s+(public\.)?' + re.escape(n.split('(')[0].replace('public.', '')) + r'\s*\(', text)}
if kept: print('THE OTHER TEXT ALSO REPLACES', len(kept), 'function(s) that stand here; they are put back at the end')
psql('begin;\n' + text + '\ncommit;'); made = [n for n in psql("select oid::regprocedure::text from pg_proc where pronamespace = 'public'::regnamespace").split('\n') if n and n not in had]; print('MADE', len(made), 'function(s):', ', '.join(n.split('(')[0] for n in made))
def away():
    for n in made: subprocess.run(['psql', dsn, '-Xq', '-c', f'drop function if exists {n} cascade'], capture_output=True)
    for d in kept.values(): subprocess.run(['psql', dsn, '-Xq'], input=d + ';', capture_output=True, text=True)
named = lambda r: (U.parse_qs(U.urlsplit(r['target']).query).get('project') or [None])[0]; pick = opt['rows'].split(',') if opt.get('rows') else None
ok = [r for r in rows if r['mode'] == 'meaning' and r.get('vector') and r.get('as_of')]
if pick: asked = [r for r in ok if str(r['n']) in pick]
else: none = [r for r in ok if not named(r)]; one = [r for r in ok if named(r)]; asked = none[::max(1, len(none) // 5)][:5] + one[::max(1, len(one) // 5)][:5]
if len(asked) < 3: stop('too few searches')
model = psql("select model from public.embeddings where kind = 'issue' and embedding is not null and model is not null limit 1").strip()
def call(f, r, kind, what): return f"select {what} from public.{f}({q(kind)}, {q(model)}, {q(r['as_of'])}, {q(named(r))}, {q('[' + ','.join(repr(float(v)) for v in r['vector']) + ']')}::vector, {1500 if kind == 'issue' else 6000}) with ordinality x(id, covers, distance, o)"
WHOLE = "count(*), count(*) filter (where distance = 'NaN'), md5(coalesce(string_agg(id || ' ' || covers::text || ' ' || distance::text, ',' order by o), ''))"
LOAD = "load 'auto_explain'; set auto_explain.log_analyze = on; set auto_explain.log_buffers = on; set auto_explain.log_verbose = on; set auto_explain.log_timing = off; set auto_explain.log_nested_statements = on; set auto_explain.log_format = 'json'; set auto_explain.log_level = 'notice'; set client_min_messages = 'notice'; set auto_explain.log_min_duration = 0;\n"
def walk(n):
    yield n
    for c in n.get('Plans', []): yield from walk(c)
def planned(f, r, kind):
    _, told = psql('set search_path = public;\n' + LOAD + call(f, r, kind, 'count(*)') + ';\n', True); got = []
    for m in re.finditer(r'duration: ([0-9.]+) ms  plan:\n', told): got.append(json.JSONDecoder().raw_decode(told[m.end():].lstrip())[0]['Plan'])
    got = [x for x in got if any(n.get('Relation Name', '').startswith('meaning_vectors') and n.get('Alias', '').startswith('c') for n in walk(x))]
    if not got: stop('the plan inside the function was not seen')
    x = max(got, key=lambda g: g.get('Shared Hit Blocks', 0) + g.get('Shared Read Blocks', 0)); nodes = list(walk(x)); part = lambda n: 'meaning_vectors' if n.get('Relation Name', '').startswith('meaning_vectors') else n.get('Relation Name', '')
    shape = []
    for n in nodes:
        s = (n['Node Type'] + (' ' + n['Join Type'] if 'Join Type' in n else '') + (' on ' + part(n) if n.get('Relation Name') else '')).strip()
        if n['Node Type'] not in ('Gather', 'Gather Merge') and (not shape or shape[-1] != s): shape.append(s)
    joins = [n for n in nodes if 'Join' in n['Node Type'] or n['Node Type'] == 'Nested Loop']; through = any('item_vector' in o and '<=>' not in o for n in joins for c in n.get('Plans', []) for o in c.get('Output', []))
    return dict(shape=shape, hash=any(n['Node Type'] == 'Hash Join' for n in nodes), bitmap=any(n['Node Type'] == 'Bitmap Heap Scan' and part(n) == 'meaning_vectors' for n in nodes), vector_through_join=through, blocks=x.get('Shared Hit Blocks', 0) + x.get('Shared Read Blocks', 0), disk=x.get('Shared Read Blocks', 0), workers=max([n.get('Workers Launched', 0) for n in nodes]))
F = {'as it stands': NAME, 'the other': OTHER}; bad = 0; worst = {}; disk = 0; TURNS = int(opt.get('turns', 6))
def compared(title):
    global bad
    same = rows_ = nans = 0; shapes = collections.Counter(); seen_ = collections.Counter()
    for r in asked:
        for kind in KINDS:
            a, b = (psql('set search_path = public;\n' + call(f, r, kind, WHOLE)).strip().split('\t') for f in F.values()); same += a == b; rows_ += int(a[0]); nans += int(a[1]) + int(b[1]); bad += a != b
            if a != b: print('THE ANSWERS DIFFER', r['n'], kind, 'rows', a[0], b[0], 'distances that are no number', a[1], b[1])
            x, y = (planned(f, r, kind) for f in F.values()); alike = x['shape'] == y['shape']; shapes[alike] += 1; shapes['helpers'] += x['workers'] == y['workers']; [seen_.update([w + ': ' + k]) for w, z in (('as it stands', x), ('the other', y)) for k in ('hash', 'bitmap', 'vector_through_join') if z[k]]; out.write(json.dumps(dict(n=r['n'], kind=kind, same=a == b, plans=[x, y])) + '\n')
            if not alike or any(x[k] != y[k] for k in ('hash', 'bitmap', 'vector_through_join')): bad += 1; print('PLAN', r['n'], kind, '| as it stands:', ' > '.join(x['shape']), '| the other:', ' > '.join(y['shape']), '| of the other: hash join', y['hash'], 'bitmap scan of the copies', y['bitmap'], 'a vector through the join', y['vector_through_join'], '(as it stands', str(x['vector_through_join']) + ')')
    print(f'{title} | ANSWERS the same in {same} of {len(asked) * 3}, texts in them {rows_}, distances that are no number {nans} | PLANS of the same nodes, helpers aside, in {shapes[True]} of {shapes[True] + shapes[False]}, with the same number of helpers in {shapes['helpers']}'); print(title, '| THE PLANS, how many have a hash join, a bitmap scan of the copies, a vector through the join:', dict(seen_))
def one(f, r, kind):
    got = psql(f"set search_path = public;\nselect 1 from {'public.' + F[f] + '(' + q(kind) + ', ' + q('none') + ', now(), null, ' + q('[' + ','.join(['0.1'] * len(r['vector'])) + ']') + '::vector, 1)'} limit 0;\nexplain (analyze, buffers, timing off, format json) " + call(f and F[f], r, kind, 'count(*)') + ';\n'); d = json.loads(got)[0]; return d['Execution Time'], d['Plan']['Shared Read Blocks'], d['Plan']['Shared Hit Blocks'] + d['Plan']['Shared Read Blocks']
def timed(title):
    global disk; times = collections.defaultdict(list)
    for r in asked:
        for kind in KINDS: [one(f, r, kind) for f in F]
    for t in range(TURNS):
        for r in asked:
            for kind in KINDS:
                for f in (list(F) if t % 2 == 0 else list(F)[::-1]): v = one(f, r, kind); times['alone', kind, f, r['n']].append(v[0]); disk += v[1]
    for t in range(TURNS):
        for i in range(len(asked)):
            for kind in KINDS:
                for f in (list(F) if t % 2 == 0 else list(F)[::-1]):
                    got = []; T = [threading.Thread(target=lambda r=asked[(i + k) % len(asked)]: got.append((r['n'], one(f, r, kind)))) for k in range(5)]; [x.start() for x in T]; [x.join() for x in T]
                    for n, v in got: times['five at once', kind, f, n].append(v[0]); disk += v[1]
    for how in ('alone', 'five at once'):
        for kind in KINDS + (None,):
            m = {f: [S.median(v) for k, v in sorted(times.items()) if k[0] == how and k[2] == f and kind in (None, k[1])] for f in F}; a, b = m['as it stands'], m['the other']; ratio = sum(b) / sum(a); turn = [y / x for x, y in zip(a, b)]; worst[title, how] = ratio if kind is None else 0
            print(f"{title} | TIME {how}, {kind or 'the three kinds together'} | middle ms: as it stands {S.median(a):.1f}, the other {S.median(b):.1f} | sum of the searches' middles {sum(a):.0f} and {sum(b):.0f}: {100 * (ratio - 1):+.1f} % | search by search, middle {100 * (S.median(turn) - 1):+.1f} %, from {100 * (min(turn) - 1):+.1f} to {100 * (max(turn) - 1):+.1f} %")
compared('NO OWNER WAITS'); timed('NO OWNER WAITS'); waits = int(opt.get('queued', 0))
if waits:
    low = psql("select coalesce(max(id), 0) from public.meaning_vectors_owner_repairs").strip(); put = psql(f"insert into public.meaning_vectors_owner_repairs (kind, owner_id) select kind, owner from unnest(array{list(KINDS)}) kind cross join lateral (select distinct split_part(c.id, '#', 1) as owner from public.meaning_vectors c where c.kind = kind.kind order by 1 limit {waits}) o; analyze public.meaning_vectors_owner_repairs; select kind, count(*) from public.meaning_vectors_owner_repairs group by 1 order by 1;").strip().replace('\n', ', ').replace('\t', ' ')
    title = f'{waits} OWNERS WAIT'; print(title, '| in the queue now:', put); compared(title); timed(title); psql(f"delete from public.meaning_vectors_owner_repairs where id > {low}"); psql('vacuum (analyze) public.meaning_vectors_owner_repairs'); print('THE QUEUE again:', psql('select count(*) from public.meaning_vectors_owner_repairs').strip(), 'rows')
print('BLOCKS FROM DISK in all the timed calls', disk, '| turns', TURNS, '| searches', len(asked)); print('; '.join(f'{a}, {b}: {100 * (v - 1):+.1f} %' for (a, b), v in worst.items()), '|', 'OVER 5 % MORE' if max(worst.values()) > 1.05 else 'WITHIN 5 %'); away()
left = psql(f"select count(*) from pg_proc where proname like 'z_other_%'").strip(); print('EVERY ANSWER AND PLAN THE SAME' if not bad else 'SOMETHING DIFFERS', '| left behind', left); sys.exit(1 if bad else 0)
