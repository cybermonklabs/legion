"""old-repairs.py <list> <folder> db= [questions=6] [passes=2] [limit=30] [days=2,9,26,42]: what the two repairs of a document's older versions do for searches at an old past time.
The statements are those of the program, printed from its source: before (the main that the repairs start from), one (the changed documents read in one pass), both (and the version found by number and time in one index; that index is built before its first use and dropped at the end).
left=yes adds a fourth form: both repairs, and only those changed documents are opened that a table of the words that left would name: every word of the search stood in some version of the document. They are found before the timed run and stand in z_places.left_docs, so its time is the best that such a table could give; its index and its own reading are not in it.
Each is read as the program reads for a person from whom nothing is hidden: as the tables' owner (the role none, which a build of step 1 gets while row security is off and nobody is limited; role=dispatch_app or dispatch_open for the other two), one viewer, the settings of a search at a past time, custom plans. The documents' words get 64 MB as in the program, a search by words alone 4 MB.
For each search: the documents' words, the texts nearest in meaning (two statements, as the program sends them at the same time), the words of the other kinds, and the whole statement of a search by words alone. Each once after the server's memory was emptied, and then passes= times from memory; the fastest of these counts.
ANSWERS: the rows of before, one and both are compared. Two kinds of cases are planted for it and taken back: documents whose row is later than their first version, and versions whose times run against their numbers. CONTROL: one, with a condition that leaves documents out, must answer otherwise."""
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
CUT = re.compile(r"'2026-11-15T07:01:28\.123456Z'"); FORMS = ('before', 'one', 'both') + (('left',) if opt.get('left') == 'yes' else ()); PRINTED = ('before', 'one', 'both'); SHARED = ('words-others', 'nearest-every-0', 'nearest-every-1', 'nearest-one-0', 'nearest-one-1')
SQL = {(f, s): open(os.path.join(HERE, f'repairs-{f}-{s}.sql')).read().strip().rstrip(';') for f in PRINTED for s in ('words-documents', 'alone-held')} | {('before', s): open(os.path.join(HERE, f'repairs-before-{s}.sql')).read().strip().rstrip(';') for s in SHARED}
MAY = re.compile(r"(changed\.created_at <= '2026-11-15T07:01:28\.123456Z'(?:::timestamptz)?) \+ interval '1 hour'"); assert all(len(MAY.findall(SQL['one', s])) >= 1 for s in ('words-documents', 'alone-held')), 'the statement with one repair holds no condition on the changed documents'
for s in ('words-documents', 'alone-held'): SQL['control', s] = MAY.sub(r"\1 - interval '20 days'", SQL['one', s])
for s in ('words-documents', 'alone-held'):
    a = 'join public.artifacts changed on changed.id = d.artifact_id'; assert SQL['both', s].count(a) == 1, 'the statement joins the changed documents in another way'; SQL['left', s] = SQL['both', s].replace(a, 'join z_places.left_docs l on l.question = 777001 and l.artifact_id = d.artifact_id ' + a)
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
    base = [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60]; own = ['{}', '', '', None]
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
asked = []
ago = lambda d: f'{d:g} days' if d >= 1 else f'{d * 24:.0f} h'
for i, t in enumerate(texts):
    for k, d in enumerate(opt.get('days', '2,9,26,42').split(',')): asked.append(dict(i=i, text=t, days=float(d), project=most if (i + k) % 2 else '', cut=psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")))
print(f'ASKED: {len(asked)} searches of {len(texts)} texts, {sum(bool(x["project"]) for x in asked)} in one project, {opt.get("days", "2,9,26,42")} days before the newest document', flush=True); got = collections.defaultdict(list); told = collections.defaultdict(dict)
if 'left' in FORMS:
    for n, x in enumerate(asked): x['n'] = n
    L = "case when querytree(t) in ('T', '') then null else regexp_replace(querytree(t), '<[0-9]*-?>', '&', 'g')::tsquery end"; v = ', '.join(f"({x['n']}, websearch_to_tsquery('english', {q(x['text'])}), {q(x['cut'])}::timestamptz)" for x in asked)
    said = psql(f"""set max_parallel_workers_per_gather = 8; set max_parallel_workers = 16; set work_mem = '256MB'; drop table if exists z_places.left_docs, z_places.left_words;
create table z_places.left_words as with w as materialized (select word, (quote_literal(word))::tsquery as one from (select distinct replace(m[1], '''''', '''') as word from (values {v}) a(question, t, cut) cross join lateral regexp_matches(({L})::text, '''((?:[^'']|'''')*)''', 'g') m) y)
 select y.artifact_id, array_agg(distinct y.word) as words from (select v.artifact_id, w.word from public.artifact_versions v join public.document_search d on d.artifact_id = v.artifact_id cross join lateral (select strip(v.search) as held offset 0) x join w on x.held @@ w.one where v.markdown is not null) y group by 1;
create table z_places.left_docs as select a.question, d.artifact_id from (select question, {L} as t, cut from (values {v}) a(question, t, cut)) a join public.document_search d on d.created_at > a.cut left join z_places.left_words e on e.artifact_id = d.artifact_id where a.t is null or array_to_tsvector(coalesce(e.words, '{{}}')) @@ a.t;
alter table z_places.left_docs add primary key (question, artifact_id); analyze z_places.left_docs; {'' if ROLE == 'none' else f'grant usage on schema z_places to {ROLE}; grant select on z_places.left_docs to {ROLE};'}
select string_agg(question || ': ' || named || ' of ' || changed, ', ' order by question) from (select a.question, (select count(*) from z_places.left_docs l where l.question = a.question) as named, (select count(*) from public.document_search d where d.created_at > a.cut) as changed from (values {v}) a(question, t, cut)) y;"""); print('THE WORDS THAT LEFT would name, for each search, of the changed documents:', said, flush=True)
def timed(form, what, x, n):
    emptied(); c = plan(form, what, x); w = [v for v in (plan(form, what, x) for _ in range(int(opt.get('passes', 2)))) if v]; w = min(w, key=ms) if w else None; name = what.replace('-every', '').replace('-one', ''); got[form, name].append((x, c, w)); told[n][form, name] = (ms(c), ms(w)); out.write(json.dumps(dict(n=n, form=form, what=name, days=x['days'], one=bool(x['project']), cold=c, warm=w)) + '\n'); out.flush()
for n, x in enumerate(asked):
    for what in ('words-others', f"nearest-{'one' if x['project'] else 'every'}-0", f"nearest-{'one' if x['project'] else 'every'}-1"): timed('before', what, x, n)
    for form in ('before', 'one'):
        for what in ('words-documents', 'alone-held'): timed(form, what, x, n)
checks = [(x, what) for x in asked for what in ('words-documents', 'alone-held')]; first = {f: [answer(f, w, x) for x, w in checks] for f in ('before', 'one', 'control')}
print(psql(f"create index {NAME} on public.artifact_versions (artifact_id, number, created_at); vacuum analyze public.artifact_versions; select 'THE INDEX: ' || pg_size_pretty(pg_relation_size('public.{NAME}'))"), flush=True)
for n, x in enumerate(asked):
    for form in FORMS[2:]:
        for what in ('words-documents', 'alone-held'): timed(form, what, x, n)
    t = told[n]; print(f"SEARCH {n}, {ago(x['days'])}, {'one project' if x['project'] else 'every project'}: emptied / in memory, ms: " + ' | '.join(f"{w}: " + ', '.join(f"{f + ' ' if w in ('words-documents', 'alone-held') else ''}{t[f, w][0]:.0f} / {t[f, w][1]:.0f}" for f in FORMS if (f, w) in t) for w in ('words-documents', 'nearest-0', 'nearest-1', 'words-others', 'alone-held')), flush=True)
for form in FORMS[2:]: first[form] = [answer(form, w, x) for x, w in checks]
for what in ('words-documents', 'alone-held'):
    for form in FORMS[1:]:
        r = sorted(ms(b[2]) / ms(a[2]) for a, b in zip(got['before', what], got[form, what])); d = sorted(ms(b[2]) - ms(a[2]) for a, b in zip(got['before', what], got[form, what])); print(f"BESIDE TODAY, {what}, {form}, in memory: middle {at(r, .5):.2f} of its time, the worst {r[-1]:.2f} | middle {at(d, .5):+.0f} ms, the worst {d[-1]:+.0f} ms | slower by more than 10 % in {sum(y > 1.1 for y in r)} of {len(r)}", flush=True)
for (form, what), v in sorted(got.items(), key=lambda y: (y[0][1], FORMS.index(y[0][0]))):
    for k, name in ((1, 'emptied'), (2, 'in memory')):
        m = [ms(g[k]) for g in v]; print(f"ALL, {what}, {form}, {name}: middle {at(m, .5):.0f} ms, largest but one {sorted(m)[-2]:.0f}, largest {max(m):.0f}, over 1 s {sum(y > 1000 for y in m)}, over 2.5 s {sum(y > 2500 for y in m)} of {len(m)} | planning, middle {at([g[k]['Planning Time'] for g in v if g[k]] or [0], .5):.0f} | pages from disk, middle {at([read(g[k]) for g in v], .5):,}, largest {max(read(g[k]) for g in v):,}", flush=True)
for form in FORMS:
    v = [(looked(g[1]), newer(g[1])) for g in got[form, 'words-documents'] if g[1]]; v = [y for y in v if y[0]]
    if v: print(f"THE WAY, {form}: index {dict(collections.Counter(y[0]['index'] for y in v))} | look-ups of a version, middle {at([y[0]['loops'] for y in v], .5):,}, largest {max(y[0]['loops'] for y in v):,} | their time emptied, middle {at([y[0]['ms'] for y in v], .5):.0f} ms, largest {max(y[0]['ms'] for y in v):.0f} | the table of documents opened by key, middle {at([y[1] for y in v], .5):,}, largest {max(y[1] for y in v):,}", flush=True)
alike = {f: sum(a == b and a is not None for a, b in zip(first['before'], first[f])) for f in (*FORMS[1:], 'control')}; print(f"ANSWERS, {len(checks)} statements: one repair the same in {alike['one']}, both in {alike['both']}{', the words that left in ' + str(alike['left']) if 'left' in alike else ''}, without an answer {sum(a is None for f in first for a in first[f])} | CONTROL, documents left out: the same in {alike['control']}", flush=True)
late = [r.split('\t') for r in psql("copy (select a.id, v.created_at, w.word from public.artifacts a join public.artifact_versions v on v.artifact_id = a.id and v.number = 1 join public.document_search d on d.artifact_id = a.id cross join lateral (select word from unnest(v.search) u(word, positions, weights) where length(word) between 6 and 20 and word ~ '^[a-z]+$' order by md5(word) limit 1) w where a.kind = 'doc' and v.search is not null and a.created_at < '" + newest + "'::timestamptz - interval '5 days' and d.created_at > v.created_at + interval '2 hours' order by md5(a.id::text) limit 5) to stdout").split('\n') if r]
turned = [r.split('\t') for r in psql("copy (select v.artifact_id, v.number, v.created_at, n.created_at, w.word from public.artifact_versions v join public.artifact_versions n on n.artifact_id = v.artifact_id and n.number = v.number + 1 join public.artifacts a on a.id = v.artifact_id join public.document_search d on d.artifact_id = a.id cross join lateral (select word from unnest(n.search) u(word, positions, weights) where length(word) between 6 and 20 and word ~ '^[a-z]+$' order by md5(word) limit 1) w where a.kind = 'doc' and n.search is not null and v.number > 2 and n.created_at > v.created_at + interval '1 minute' and d.created_at > n.created_at + interval '2 hours' order by md5(v.artifact_id::text || v.number) limit 5) to stdout").split('\n') if r]
turned = list({r[0]: r for r in turned}.values()); undo = []
for d, one_at, _ in late: undo.append(f"update public.artifacts set created_at = '{psql(f'select created_at from public.artifacts where id = {q(d)}')}' where id = '{d}'"); psql(f"begin; set local session_replication_role = replica; update public.artifacts set created_at = '{one_at}'::timestamptz + interval '40 minutes' where id = '{d}'; commit;")
for d, n, a, b, _ in turned: undo += [f"update public.artifact_versions set created_at = '{a}' where artifact_id = '{d}' and number = {n}", f"update public.artifact_versions set created_at = '{b}' where artifact_id = '{d}' and number = {int(n) + 1}"]; psql(f"begin; set local session_replication_role = replica; update public.artifact_versions set created_at = case when number = {n} then '{b}'::timestamptz else '{a}'::timestamptz end where artifact_id = '{d}' and number in ({n}, {int(n) + 1}); commit;")
cut_of = lambda t, more: psql(f"select to_char(('{t}'::timestamptz + interval '{more}') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"); cases = [('late', dict(text=w, project='', cut=cut_of(t, '10 minutes')), d) for d, t, w in late] + [('turned', dict(text=w, project='', cut=cut_of(b, '1 second')), d) for d, n, a, b, w in turned]
try:
    for kind in ('late', 'turned'):
        v = [[answer(f, 'words-documents', x) for f in ('before', 'one', 'both', 'control')] + [d in psql(sent('before', 'words-documents', x)), d in psql(sent('both', 'words-documents', x))] for k, x, d in cases if k == kind]; print(f"PLANTED, {kind}, {len(v)} documents: one repair the same in {sum(y[0] == y[1] for y in v)}, both in {sum(y[0] == y[2] for y in v)} | the document itself is found before in {sum(y[4] for y in v)}, with both in {sum(y[5] for y in v)} | CONTROL the same in {sum(y[0] == y[3] for y in v)}", flush=True); alike['planted ' + kind] = sum(y[0] == y[1] == y[2] for y in v) - len(v)
finally: psql('begin; set local session_replication_role = replica; ' + '; '.join(undo) + f'; commit; drop index public.{NAME};' if undo else f'drop index public.{NAME};')
psql('drop table if exists z_places.left_docs, z_places.left_words;')
sys.exit(0 if all(alike[f] == len(checks) for f in FORMS[1:]) and alike['control'] < len(checks) and not alike['planted late'] and not alike['planted turned'] else 1)
