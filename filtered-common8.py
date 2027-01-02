"""filtered-common.py <list> <folder> db= head=<prefix of the new statement's files> [base=] [against=<prefix>] [limit=60] [turns=2] [inside=240] [small=600]: searches in a project together with an author, with a status, or with "changed since", in the largest project and in a small one, each for a word that stands in nearly every document, a rare word, and six words that stand together (documents-filtered). PostgreSQL has no statistics for the author and expects about one row, so a step that reads the documents by their words can be run again for each document of the project.
Told for each: whether a scan of the documents, of the rows of words or of the artifacts ran more than once (look-ups by key are counted apart), expected and found, the time. RULE: no such scan more than once, and at most 15 % slower at the middle and at the slowest, emptied and from memory. Then the answers, with a control (the filter left out). No author's name, no status and no project's name is printed."""
import collections, hashlib, json, os, re, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); LIMIT = float(opt.get('limit', '60')); PART = opt.get('part', 'show'); bad = 0
def psql(text, may=False, hide=()):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off'})
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        m = re.search(r'ERROR: +(.{0,160})', g.stderr); t = m[1] if m else g.stderr[:160]
        for h in hide: t = t.replace(h, '…')
        print('PROVES NOTHING: a statement failed:', t if not hide else re.sub(r'"[^"]*"', '"…"', t), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda v: 'null' if v is None else str(v) if isinstance(v, int) else "'" + (v if isinstance(v, str) else json.dumps(v)).replace("'", "''") + "'"; print('JIT', psql('show jit'), flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or 'public'
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
KEEP = ('Node Type', 'Join Type', 'Relation Name', 'Index Name', 'Subplan Name', 'Parent Relationship', 'Strategy', 'Plan Rows', 'Actual Rows', 'Actual Loops', 'Shared Hit Blocks', 'Shared Read Blocks', 'Rows Removed by Join Filter', 'Total Cost')
bare = lambda n: {**{k: n[k] for k in KEEP if k in n}, 'Plans': [bare(c) for c in n.get('Plans', [])]}
SEEN = "'2026-11-15T07:01:28.123456Z'"; AT = psql("select to_char((max(created_at) - interval '10 minutes') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents_made"); TEXT = {}
NEW, BASE = opt['head'], opt.get('base', 'c113-'); FORMS = {'B': ('today' if 'against' not in opt else 'the form before', f'{BASE}base-' if 'against' not in opt else f"{opt['against']}new-"), 'S': ('the new form', f'{NEW}new-')}
for f, (_, head) in FORMS.items():
    for what in ('documents-filtered',):
        t = open(os.path.join(HERE, f'{head}{what}.sql')).read(); t = re.sub(r'(?<![\w.])(public\.)?document_search\b(?! *\()', 'z_places.documents_made', t); t, w = re.subn(r'(?<![\w.])(public\.)?document_words\b', 'z_places.words_filled', t)
        if SEEN not in t or t.count('z_places.documents_made') < 2 or (w > 0) != (f == 'S' or 'against' in opt): print('PROVES NOTHING: the statement is another:', head, what, w); sys.exit(2)
        TEXT[f, what] = t.replace(SEEN, q(AT))
if TEXT['B', 'documents-filtered'] == TEXT['S', 'documents-filtered']: print('PROVES NOTHING: both forms are the same'); sys.exit(2)
viewer = json.loads(psql("""select jsonb_build_object('person', 'alice', 'session', null, 'own_sign_in', true, 'open', true, 'all', false, 'sees', (select jsonb_agg(key order by key) from public.projects), 'private', false, 'lists', '[]'::jsonb)""")); who = {'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True}
big = psql("select a.project_key from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id group by 1 order by count(*) desc, 1 limit 1"); EVERY = int(psql('select count(*) from z_places.documents_made')); W = lambda i, n: [f'zqk{i}x{j}' for j in range(1, n + 1)]
MORE = 'set local enable_mergejoin = off;\nset local enable_hashjoin = off;\n' if opt.get('force') == 'loop' else ''
BEGIN = f"begin transaction isolation level repeatable read, read only;\nset local plan_cache_mode = force_custom_plan;\nset local work_mem = '64MB';\nset local track_io_timing = on;\nset local statement_timeout = '{LIMIT:.0f}s';\n" + MORE; TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'
ARGS = lambda text, where_: ', '.join(q(v) for v in (text, where_[0], 100, text, '{}', where_[2], where_[1], where_[3], who, viewer))
def plan(f, what, text, project, how, more=''):
    g = psql(BEGIN + more + f'prepare z_d{TYPES} as {TEXT[f, what]};\nexplain ({how}format json) execute z_d({ARGS(text, project)});\nrollback;\n', may=True, hide=[text]); return None if g is None else json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]
def again(v): return max((n.get('Actual Loops') or 0 for n in nodes(v['Plan']) if n.get('Relation Name') == 'words_filled' or n.get('CTE Name') == 'hits' or (n['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(n)))), default=0)  # the most often that a step over the rows of words, or the reading of the hits, ran
def seen(v):  # the documents by the index, and the join of the hits with the gathering of the rows of words
    ns = list(nodes(v['Plan'])); docs = next((n for n in ns if n.get('Relation Name') == 'documents_made' and n['Node Type'] != 'Seq Scan'), None) or next((n for n in ns if n.get('Relation Name') == 'documents_made'), {})
    hit = lambda n: any(c.get('CTE Name') == 'hits' and not (c.get('Subplan Name') or '').startswith('InitPlan') for c in outer(n)); gather = lambda n: next((c for c in outer(n) if c['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(c))), None)
    def outer(n):  # a branch without the parts that are worked out apart from it
        yield n
        for c in n.get('Plans', []):
            if c.get('Parent Relationship') not in ('InitPlan', 'SubPlan'): yield from outer(c)
    for n in ns:
        two = [c for c in n.get('Plans', []) if c.get('Parent Relationship') in ('Outer', 'Inner')]
        if len(two) == 2:
            for a, b in (two, two[::-1]):
                g = gather(b)
                if hit(a) and not hit(b) and g: return dict(expected=docs.get('Plan Rows'), found=docs.get('Actual Rows'), gathered=g.get('Actual Loops'), join=f"{n['Node Type']} {n.get('Join Type', '')}", removed=n.get('Rows Removed by Join Filter'), joined=(a.get('Plan Rows'), a.get('Actual Rows')), price=n.get('Total Cost'), start=n.get('Startup Cost'), gives=g.get('Plan Rows'))
    one = [n.get('Actual Loops') for n in ns if n['Node Type'] == 'Aggregate' and any(x.get('Relation Name') == 'words_filled' for x in nodes(n))]
    return dict(expected=docs.get('Plan Rows'), found=docs.get('Actual Rows'), gathered=max((x for x in one if x is not None), default=0), join='no join of hits with words', removed=None, joined=None)
TABLES = {'documents_made': 'documents', 'words_filled': 'rows of words', 'artifacts': 'artifacts'}
def walked(n, helpers=1):  # each scan of the three tables, with how often it ran; the helpers of one parallel scan are one run
    n_ = helpers
    if n['Node Type'] in ('Gather', 'Gather Merge'): n_ = 1 + (n.get('Workers Launched') or 0)
    name = n.get('Relation Name') or {'documents_made_words': 'documents_made'}.get(n.get('Index Name'))
    if name in TABLES and n['Node Type'].endswith('Scan'): yield TABLES[name], n['Node Type'].startswith('Index') and (n.get('Index Name') or '').endswith('_pkey'), -(-(n.get('Actual Loops') or 0) // helpers), n
    for c in n.get('Plans', []): yield from walked(c, n_)
def scans(v): return max((k for _, key, k, _ in walked(v['Plan']) if not key), default=0)
def projects_(v):  # how often the table of projects was read whole, and how often by its key
    w = [n for n in nodes(v['Plan']) if n.get('Relation Name') == 'projects']; whole_ = [n.get('Actual Loops') or 0 for n in w if not n['Node Type'].startswith('Index')]; return max(whole_, default=0), sum(n.get('Actual Loops') or 0 for n in w if n['Node Type'].startswith('Index'))
def told_(v):
    most_ = collections.Counter(); keys_ = collections.Counter()
    for name, key, k, n in walked(v['Plan']):
        if key: keys_[name] += k
        else: most_[name] = max(most_[name], k)
    return 'scans ran: ' + ', '.join(f'{a} {most_[a]}' for a in TABLES.values()) + ' | look-ups by key: ' + ', '.join(f'{a} {keys_[a]}' for a in TABLES.values() if keys_[a]) + ' | projects read whole {} time(s), by key {}'.format(*projects_(v))
rows_ = lambda t: [(*l.split('\t')[:-1], int(l.split('\t')[-1])) for l in psql(t).split('\n') if l]
FROM = 'from public.artifacts a join z_places.documents_made d on d.artifact_id = a.id'; sizes = rows_(f"select a.project_key, count(*) {FROM} where a.project_key is not null group by 1"); without_ = opt.get('pretend', ''); with_ = dict(rows_(f"select a.project_key, count(*) {FROM} join public.issues i on i.key = a.issue_key where a.project_key is not null group by 1")); by_ = dict(rows_(f"select a.project_key, count(*) {FROM} where a.project_key is not null and a.created_by->>'id' <> '' group by 1")); all_n = dict(sizes); WHERE = []; SINCE = psql(f"select to_char({q(AT)}::timestamptz - interval '7 days', 'YYYY-MM-DD\"T\"HH24:MI:SSOF')")
if without_ == 'nostatus': with_.pop(big, None)  # a try: the largest project without a status, as on the full copy
if opt.get('reader') == 'all': viewer['all'] = True
if opt.get('places') == 'none':  # a filter without a project, for a reader who sees every project
    a_ = rows_(f"select a.created_by->>'id', count(*) {FROM} where a.created_by->>'id' <> '' group by 1"); s_ = rows_(f"select i.status, count(*) {FROM} join public.issues i on i.key = a.issue_key group by 1"); w, k = max(s_, key=lambda x: (x[1], x[0])); WHERE.append((f'the status with most, {k} documents, no project', ('', '', w, None))); w, k = max(a_, key=lambda x: (x[1], x[0])); WHERE.append((f'the author with most, {k} documents, no project', ('', w, '', None)))
    k = rows_(f"select count(*) {FROM} where d.created_at >= {q(SINCE)}::timestamptz")[0][0]; WHERE.append((f'changed in the last 7 days, {k} documents, no project', ('', '', '', SINCE)))
def most_(have): return max((p for p in all_n if have.get(p, 0) >= 20), key=lambda p: (all_n[p], p), default=None)
def small_(have, but): return min((p for p in all_n if p != but and have.get(p, 0) >= 20), key=lambda p: (abs(all_n[p] - int(opt.get('small', '600'))), p), default=None)
def place_(p, what): return f"{what}, {all_n[p]} documents, {with_.get(p, 0)} with a status"
if opt.get('places') != 'none':
    for what in ('the largest project', 'a small project'):
        key = most_(by_) if what.startswith('the') else small_(by_, most_(by_))
        if key is None: print('LEFT OUT: no project for an author in', what, flush=True)
        else:
            a_ = rows_(f"select a.created_by->>'id', count(*) {FROM} where a.project_key = {q(key)} and a.created_by->>'id' <> '' group by 1"); aim = int(opt.get('inside', '240')) if what.startswith('the') else 20
            w, k = min(a_, key=lambda x: (abs(x[1] - aim), x[0])); WHERE.append((f'an author with {k} documents in {place_(key, what)}', (key, w, '', None)))
            if max(a_, key=lambda x: (x[1], x[0]))[0] != w: w, k = max(a_, key=lambda x: (x[1], x[0])); WHERE.append((f'the author with most, {k} documents in {place_(key, what)}', (key, w, '', None)))
        key = most_(with_) if what.startswith('the') else small_(with_, most_(with_))
        if key is None: print('LEFT OUT: no project for a status in', what, flush=True)
        else:
            s_ = rows_(f"select i.status, count(*) {FROM} join public.issues i on i.key = a.issue_key where a.project_key = {q(key)} group by 1"); w, k = max(s_, key=lambda x: (x[1], x[0])); more = '' if key == (big if what.startswith('the') else None) or not what.startswith('the') else ' among those with statuses'
            WHERE.append((f'the status with most, {k} documents in {place_(key, what + more)}', (key, '', w, None)))
            if len(s_) > 1: w, k = min(s_, key=lambda x: (x[1], x[0])); WHERE.append((f'the status with fewest, {k} documents in {place_(key, what + more)}', (key, '', w, None)))
        key = big if what.startswith('the') else small_(by_, big)
        if key: k = rows_(f"select count(*) {FROM} where a.project_key = {q(key)} and d.created_at >= {q(SINCE)}::timestamptz")[0][0]; WHERE.append((f'changed in the last 7 days, {k} documents in {place_(key, what)}', (key, '', '', SINCE)))
if opt.get('since'):  # since=1,7,30: only 'changed since', so many days back, everywhere that a reader can ask it: in the largest project, in a small one, and without a project
    at_ = lambda d: psql(f"select to_char({q(AT)}::timestamptz at time zone 'UTC' - interval '{int(d)} days', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"); WHERE = []
    for what, key in (('the largest project', big), ('a small project', small_(by_, big)), ('no project', '')):
        for d in opt['since'].split(','):
            t = at_(d); k = rows_(f"select count(*) {FROM} where {'true' if not key else 'a.project_key = ' + q(key)} and d.created_at >= {q(t)}::timestamptz")[0][0]; WHERE.append((f'changed in the last {d} day(s), {k} documents in {what}', (key, '', '', t)))
if not WHERE: print('PROVES NOTHING: no case'); sys.exit(2)
[print('CASE', name, flush=True) for name, _ in WHERE]
if opt.get('only') == 'cases': sys.exit(0)
c_ = lambda n: f'zqk{900 + n}x1'; WORDS = [('a word in 82 of 100', c_(1)), ('a rare word', c_(5)), ('six words together in 20 of 100', ' '.join(W(924, 6))), ('five words together in 5 of 100', ' '.join(W(922, 5)))]
SORTS = dict(common='a word in 82 of 100', rare='a rare word', together='six words together in 20 of 100', five='five words together in 5 of 100'); WORDS = [w for w in WORDS if w[0] in [SORTS[k] for k in opt.get('words', 'common,rare,together').split(',')]]; ASK = [(f'{w}, {a}', t, x) for a, x in WHERE for w, t in WORDS]; took = collections.defaultdict(list); cut = collections.Counter(); most = collections.Counter(); wide = collections.Counter(); TURNS = int(opt.get('turns', '2')); what = 'documents-filtered'
print('THE READER', 'may see everything' if viewer['all'] else 'sees every project by a list of them', '|', len(viewer['sees']), 'projects', flush=True); print(f'THE PAST TIME {AT} | {EVERY} documents | {len(ASK)} questions, {TURNS} turn(s), one at a time, stopped after {LIMIT:.0f} s', flush=True)
for turn in range(TURNS):
    for k, (name, text, place) in enumerate(ASK):
        for f in ('SB' if (k + turn) % 2 else 'BS'):
            told = []; v = None
            for cold in (True, False):
                if cut[name, f]: took[name, f, cold].append(LIMIT * 1000); told.append('stopped'); continue
                if cold: emptied()
                v = plan(f, what, text, place, 'analyze, buffers, timing off, '); cut[name, f] += v is None; ms = LIMIT * 1000 if v is None else v['Planning Time'] + v['Execution Time']; took[name, f, cold].append(ms); told.append('stopped' if v is None else f'{ms:.0f}')
                w = v or plan(f, what, text, place, ''); most[name, f] = max(most[name, f], scans(w)); wide[name, f] = max(wide[name, f], projects_(w)[0]); out.write(json.dumps(dict(q=name, form=f, turn=turn, cold=cold, ms=ms, stopped=v is None, scans=scans(w), plan=bare(w['Plan']))) + '\n'); out.flush()
            hits = next((n for n in nodes(w['Plan']) if n.get('Subplan Name') == 'CTE hits'), {})
            if turn == 0: print(f"FILTERED {name} | {FORMS[f][0]}: ms emptied {told[0]}, from memory {told[1]} | {told_(w)} | hits expected {hits.get('Plan Rows')}, found {hits.get('Actual Rows')} | price {w['Plan']['Total Cost']:.0f}", flush=True)
at = lambda v, x: sorted(v)[max(0, -(-int(len(v) * x * 1000) // 1000) - 1)]
for cold in (True, False):
    b, s = ([sum(took[n, f, cold]) / TURNS for n, _, _ in ASK] for f in 'BS'); ok = at(s, .5) <= 1.15 * at(b, .5) and max(s) <= 1.15 * max(b) and not any(cut[n, 'S'] and not cut[n, 'B'] for n, _, _ in ASK); ok or print('THE RULE IS BROKEN, the answers decide how this ends', flush=True)
    print(f"FILTERED RULE, {'emptied' if cold else 'from memory'}: middle {at(b, .5):.0f} -> {at(s, .5):.0f} ({at(s, .5) / at(b, .5):.2f}), slowest {max(b):.0f} -> {max(s):.0f} ({max(s) / max(b):.2f}) | {'KEPT' if ok else 'BROKEN'} | over 1 s {sum(x > 1000 for x in b)} -> {sum(x > 1000 for x in s)}, over 2.5 s {sum(x > 2500 for x in b)} -> {sum(x > 2500 for x in s)} | slower by 15 % and 50 ms: {'; '.join(f'{n} {x:.0f} {y:.0f}' for (n, _, _), x, y in zip(ASK, b, s) if y > 1.15 * x and y > x + 50) or 'none'}", flush=True)
again_ = [n for n, _, _ in ASK if most[n, 'S'] > 1]; bad |= bool(again_) and opt.get('stop') == 'scan'; print(f"PROJECTS: {psql('select count(*) from public.projects')} in the table, read whole more than once by the new form in {sum(wide[n, 'S'] > 1 for n, _, _ in ASK)} of {len(ASK)} questions, most often {max((wide[n, 'S'] for n, _, _ in ASK), default=0)} times; by the form beside it in {sum(wide[n, 'B'] > 1 for n, _, _ in ASK)}, most often {max((wide[n, 'B'] for n, _, _ in ASK), default=0)}", flush=True); print('A SCAN RAN MORE THAN ONCE in the new form: ' + ('; '.join(f'{n}: {most[n, "S"]}' for n in again_) or 'none') + ' | in the form beside it: ' + ('; '.join(f'{n}: {most[n, "B"]}' for n, _, _ in ASK if most[n, 'B'] > 1) or 'none'), flush=True)
def whole(f, text, place): g = psql(BEGIN + f"prepare z_d{TYPES} as select count(*), coalesce(md5(string_agg(x::text, ' ' order by x.r desc, x.updated_at desc, x.id)), '') from ({TEXT[f, what]}\n) x;\nexecute z_d({ARGS(text, place)});\nrollback;\n", may=True); return None if g is None else tuple(g.split('\t'))
count = collections.Counter(); seen_ = 0
for n, t, place in ASK:
    a, b = whole('B', t, place), whole('S', t, place); state_ = 'NOT COMPARED, one was stopped' if a is None or b is None else 'THE SAME' if a == b else 'ANOTHER'; count[state_] += 1; print(f"FILTERED ANSWER {n}: {state_}, rows {a and a[0]} and {b and b[0]}", flush=True)
    if b is not None: seen_ += whole('S', t, (place[0], '', '', None)) != a
print(f"FILTERED ANSWERS: {dict(count)} | CONTROL, the filter left out: another answer in {seen_} of {len(ASK)}", flush=True); bad |= count['THE SAME'] != len(ASK); sys.exit(2 if not seen_ else int(bad))
