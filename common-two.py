"""common-two.py <list> <folder> db= [head=c113-] [limit=300] [questions=c5,c8] [once=c0,c5,c8]: very common words once more, two things.
RULE: each question of questions= once in the new form and once in today's, as printed, memory emptied before each, the order changing from question to question.
ONCE: the access test of text_visible. As printed it runs for each row once per kind, five times. Here it stands in a part of its own, so it runs once per row, and the join with the bounds comes after it. So that this step is not lost beside the reading of the word lists, both sides carry the higher price of the lists (a measuring aid, no proposal). Each question emptied and from memory, in turn; then the whole answer of both is compared, and a control that refuses every document must give another one."""
import collections, json, os, re, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); LIMIT = opt.get('limit', '300'); HEAD = opt.get('head', 'c113-')
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off'})
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:300].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda v: 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"; print('JIT', psql('show jit'), flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or 'public'
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
SEEN = "'2026-11-15T07:01:28.123456Z'"; AT = psql("select to_char((max(created_at) - interval '10 minutes') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents_made"); OLD = "to_tsvector('english', v.number::text)::text else '' end"; NEW = '(select count(*) from generate_series(1, v.number)) else 0 end'; TEXT = {}
for side in ('new', 'base'):
    t = open(os.path.join(HERE, f'{HEAD}{side}-words-documents.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t = re.sub(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
    if t.count(OLD) != 1 or SEEN not in t: print('REFUSED the statement is another'); sys.exit(2)
    TEXT[side, 'as printed'] = t.replace(SEEN, q(AT)); dear = t.replace(OLD, NEW).replace(SEEN, q(AT)); TEXT[side, 'five times'] = dear
    i = dear.index('text_visible as materialized ('); j = dear.index('),\ntext_overfull as materialized ('); part = dear[i:j]; w = '    from text_standing w join text_bounds b on b.kind = w.kind\n   where '
    if part.count(w) != 1 or ' b.' in part[part.index(w) + len(w):]: print('REFUSED text_visible is another'); sys.exit(2)
    k = part.index(w); test = part[k + len(w):].rstrip(); put = lambda seen: dear[:i] + part[:k] + '    from (select w.*, ' + seen + ' as seen from text_standing w offset 0) w join text_bounds b on b.kind = w.kind\n   where w.seen\n' + dear[j:]; TEXT[side, 'once'] = put('(' + test + ')'); TEXT[side, 'control'] = put("(w.kind <> 'document' and (" + test + '))')
viewer = psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)"""); who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
big, small = (psql(f"select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by count(*) {o}, 1 offset {n} limit 1") for o, n in (('desc', 0), ('desc', 8)))
c = lambda n: f'zqk{900 + n}x1'; ASK = [(f'c{k}', x) for k, x in enumerate([c(1), c(2), c(3), c(4)] + [f'{c(a)} OR {c(b)}' for a, b in ((1, 2), (2, 3), (3, 4), (1, 4))] + [f'{c(1)} {c(2)}', f'{c(3)} {c(4)}'])] + [(f'g{k}', x) for k, x in enumerate(('zqk29x1', 'zqk901x1 zqk902x1 zqk29x1', 'zqk903x1 zqk13x2', 'zqk904x1 zqk57x2 zqk57x3', 'zqk29x1 OR zqk57x1'), 1)] + [('r1', c(5)), ('r2', f'{c(1)} {c(5)}'), ('o1', f'{c(1)} OR {c(2)} OR {c(3)} OR {c(4)}'), ('ph', f'"{c(1)} {c(2)}"'), ('x1', f'-{c(5)}')]
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local track_io_timing = on;\nset local statement_timeout = '{LIMIT}s';\n"
def plan(side, price, words, project, how='format json', more=''):
    g = psql(BEGIN + more + 'prepare z_d(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb) as ' + TEXT[side, price] + f";\nexplain ({how}) execute z_d({', '.join(q(v) for v in (words, project, 100, words, '{}', '', '', None, who, viewer))});\nrollback;\n", may=True); return None if g is None else json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]
def first(v):  # the reading of the documents inside hits
    hits = next((n for k in ('CTE hits', 'CTE document_matched') for n in nodes(v['Plan']) if n.get('Subplan Name') == k), v['Plan']); return next((n for n in nodes(hits) if n.get('Relation Name') == 'documents_made'), {})
def way(n): return n.get('Node Type', '?') + ' ' + (n.get('Index Name') or ' '.join(c.get('Index Name', '') for c in nodes(n) if c.get('Index Name')))
shape = lambda n: (n['Node Type'], n.get('Join Type'), n.get('Relation Name'), n.get('Index Name'), n.get('Parent Relationship'), tuple(shape(c) for c in n.get('Plans', []) if not (n.get('Relation Name') == 'documents_made' and any(x.get('Function Name') == 'generate_series' for x in nodes(c)))))
print(f'THE PAST TIME {AT} | the statements of {HEAD}', flush=True); WORDS = dict(ASK); BOTH = 'analyze, buffers, timing off, format json'
def tell(v, what, n, cold): print(f"{what}, {n}, {'emptied' if cold else 'from memory'}: " + (f'not in {LIMIT} s' if v is None else f"{v['Execution Time']:.0f} ms, planning {v['Planning Time']:.0f} | blocks from disk {v['Plan']['Shared Read Blocks']:,}, hit {v['Plan']['Shared Hit Blocks']:,} | first step {way(first(v))}, rows {first(v).get('Actual Rows')}"), flush=True)
def answer(side, form, words):
    g = psql(BEGIN + 'prepare z_d(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb) as ' + TEXT[side, form] + f";\nexecute z_d({', '.join(q(v) for v in (words, '', 100, words, '{}', '', '', None, who, viewer))});\nrollback;\n"); return [sorted(json.dumps({**y, 'ids': sorted(y['ids'].split(' '))} if isinstance(y, dict) and isinstance(y.get('ids'), str) else y, sort_keys=True) for y in json.loads(v)) for v in g.split('\t')]
took = {}
for k, n in enumerate(x for x in opt.get('questions', 'c5,c8').split(',') if x):
    for side in (('new', 'base') if k % 2 else ('base', 'new')):
        emptied(); v = plan(side, 'as printed', WORDS[n], '', BOTH); took[side, n] = None if v is None else v['Execution Time'] + v['Planning Time']; out.write(json.dumps(dict(part='rule', n=n, side=side, plan=v)) + '\n'); out.flush(); tell(v, f'RULE, {side}', n, True)
    a, b = took['new', n], took['base', n]; print(f"RULE, {n} ({'two by OR' if ' OR ' in WORDS[n] else 'together' if ' ' in WORDS[n] else 'one word'}), emptied: new {a and round(a)} ms, today's {b and round(b)} ms" + (f' = {a / b:.2f} | {"KEPT" if a <= 1.15 * b else "BROKEN"}' if a and b else ''), flush=True)
bad = 0
for k, n in enumerate(x for x in opt.get('once', 'c0,c5,c8').split(',') if x):
    for side in ('new', 'base'):
        ms = {}
        for turn in range(2):
            for form in (('five times', 'once') if (k + turn) % 2 else ('once', 'five times')):
                for cold in (True, False):
                    if cold: emptied()
                    v = plan(side, form, WORDS[n], '', BOTH); ms.setdefault((form, cold), []).append(v['Execution Time'] if v else LIMIT * 1000); out.write(json.dumps(dict(part='once', n=n, side=side, form=form, cold=cold, plan=v)) + '\n'); out.flush()
        five, once, control = (answer(side, f, WORDS[n]) for f in ('five times', 'once', 'control')); same = five == once; bad += not same or control == five; two = lambda f, c: ' and '.join(f'{x:.0f}' for x in ms[f, c])
        print(f"ONCE, {side}, {n}: emptied {two('five times', True)} ms five times, {two('once', True)} once | from memory {two('five times', False)} five times, {two('once', False)} once | answers {'THE SAME' if same else 'ANOTHER'}, {sum(len(x) for x in five)} entries | the control gives {'another answer' if control != five else 'THE SAME ANSWER, so it proves nothing'}", flush=True)
sys.exit(1 if bad else 0)
