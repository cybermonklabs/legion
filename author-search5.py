"""author-search5.py (plans=yes writes the whole plans down) <list> <folder> db= [questions=4] [days=7,30] [passes=2] [limit=60]: a search at a past time that names an author, before and after the repair of 2 January (27c57719), which looks up no older version of another author's document.
Such a search takes one statement for every kind (author-whole). author-list is its documents' part alone, every row of it. The words come from documents that changed after the past day. The documents that a word finds by their older version get two planted authors for the time of that word, one of five and four of five, so that each search reaches the step that the repair changes and another author's documents are there to be left out; the real authors are put back; each statement once after the memory was emptied and passes= times from memory, the fastest counts.
ANSWERS: every row of both statements, before and after, as sets. CONTROL: the repaired list without its test of the author must answer otherwise."""
import collections, hashlib, json, os, random, re, statistics as S, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); HERE = os.path.dirname(os.path.abspath(__file__)); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); SMALL = opt.get('small') == 'yes'; LIMIT = opt.get('limit', '60')
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-f', '-'], input=text, capture_output=True, text=True)
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:400].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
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
    own = ['{}', '', x['author'], None]; args = [x['text'], x['project'], 100, x['text'], *own, who, viewer] if what == 'author-list' else [x['text'], x['project'], 50, x['text'], 'MaxWords=24, MinWords=12, MaxFragments=1', 0, 100, 60, *own, who, viewer, 'false', x['cut']]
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
got = collections.defaultdict(list); bad = nothing = seen = asked_ = strangers = planted = reached = 0
psql('vacuum analyze public.artifacts;'); ids_ = lambda rows: sorted({v.split('|')[0] for v in rows or [] if v}); array_ = lambda v: f"any(array[{', '.join(q(x) for x in v)}]::uuid[])"
def changed_(rows, cut, person=None):  # the found documents whose newest version is later than the cut, by author
    v = ids_(rows); return [r.split('|') for r in psql(f"select a.created_by->>'id', count(*) from public.document_search d join public.artifacts a on a.id = d.artifact_id where d.artifact_id = {array_(v)} and d.created_at > {q(cut)}{'' if person is None else ' and a.created_by->>' + q('id') + ' = ' + q(person)} group by 1 order by 2 desc, 1").split('\n') if r] if v else []
psql("create schema if not exists z_places; create table if not exists z_places.authors_before (id uuid primary key, created_by jsonb); set session_replication_role = replica; update public.artifacts a set created_by = b.created_by from z_places.authors_before b where b.id = a.id; truncate z_places.authors_before;")
def plant(ids):  # every fifth of the found changed documents goes to one author, the others to another; the real ones are kept aside
    psql(f"insert into z_places.authors_before select id, created_by from public.artifacts where id = {array_(ids)}; set session_replication_role = replica; update public.artifacts a set created_by = jsonb_build_object('id', case when x.n % 5 = 1 then 'planted-fewest' else 'planted-most' end, 'kind', 'person') from (select v.id, row_number() over (order by v.id) as n from unnest(array[{', '.join(q(x) for x in ids)}]::uuid[]) v(id)) x where x.id = a.id;")
def back(): psql("set session_replication_role = replica; update public.artifacts a set created_by = b.created_by from z_places.authors_before b where b.id = a.id; truncate z_places.authors_before;")
import atexit; atexit.register(back); everyone = psql("select md5(string_agg(id::text || coalesce(created_by::text, ''), ' ' order by id)) from public.artifacts")
for d in opt.get('days', '1,7,30').split(','):
    cut = psql(f"select to_char(('{newest}'::timestamptz - interval '{d} days') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"); taken = looked_ = 0
    words = [r.split('|')[0] for r in psql(f"with c as materialized (select d.artifact_id, d.search from public.document_search d join public.artifacts a on a.id = d.artifact_id where d.created_at > {q(cut)} and a.created_at <= {q(cut)} order by md5(d.artifact_id::text) limit 3000), w as materialized (select l.lexeme, count(*) as n from c cross join lateral unnest(c.search) l where l.lexeme ~ '^[a-z]{{4,12}}$' group by 1 having count(*) between 6 and 60 order by md5(l.lexeme) limit 400) select w.lexeme, w.n, t.n from w cross join lateral (select count(*) as n from public.document_search d where d.search @@ quote_literal(w.lexeme)::tsquery) t where t.n between 6 and 95 order by w.n::float8 / t.n desc, w.lexeme limit 12").split('\n') if r]
    print(f"WORDS, {d} days: {len(words)} that stand in 6 to 95 documents, 6 or more of them changed since", flush=True)
    for i, t in enumerate(words):
        if taken >= int(opt.get('cases', 3)): break
        looked_ += 1; free = rows_('now', 'author-list', dict(text=t, project='', author='', cut=cut)); found = [v for v in psql(f"select d.artifact_id from public.document_search d where d.artifact_id = {array_(ids_(free))} and d.created_at > {q(cut)} order by 1").split('\n') if v] if free and ids_(free) else []
        if len(found) < 6: continue
        taken += 1; plant(found); by = [['planted-most', sum(k % 5 != 0 for k in range(len(found)))], ['planted-fewest', sum(k % 5 == 0 for k in range(len(found)))]]
        for name, (person, many) in (('most', by[0]), ('fewest', by[-1])):
            x = dict(text=t, project='', author=person, cut=cut); line = []
            for what in opt.get('parts', 'author-list,author-whole').split(','):
                two = {}
                for form in (('before', 'now') if taken % 2 else ('now', 'before')):
                    emptied(); c = plan(form, what, x); w = plan(form, what, x); n_ = max([m['Actual Loops'] for v in [w or c] if v for m in nodes(v['Plan']) if m.get('Relation Name') == 'artifact_versions' and m.get('Index Name') == 'artifact_versions_artifact_id_number_key' and m['Node Type'] == 'Index Scan'] or [0]); two[form] = (ms(c), ms(w), read(c), n_); opt.get('plans') == 'yes' and form == 'now' and w is not None and out.write(json.dumps(dict(plan=what, n=i, days=d, author=name, cold=c, warm=w)) + '\n'); got[name, d, what, form].append(two[form]); out.write(json.dumps(dict(n=i, days=d, author=name, what=what, form=form, cold=ms(c), warm=ms(w), disk=read(c), lookups=n_)) + '\n')
                a, b = rows_('before', what, x), rows_('now', what, x); asked_ += 1; nothing += a is None or b is None; bad += a is not None and b is not None and a != b
                line.append(f"{what[7:]}: before {two['before'][0]:.0f} / {two['before'][1]:.0f}, now {two['now'][0]:.0f} / {two['now'][1]:.0f}, versions looked up {two['before'][3]:,} and {two['now'][3]:,}, answers {'no answer' if a is None or b is None else 'THE SAME' if a == b else 'ANOTHER'} ({len([r for r in a or [] if r])} rows, {sum(len(r) for r in a or []):,} characters)")
                if what == 'author-list' and b is not None:
                    k = rows_('control', what, x); seen += k is not None and k != b; other = lambda rows: 0 if not ids_(rows) else int(psql(f"select count(*) from public.artifacts where id = {array_(ids_(rows))} and created_by->>'id' is distinct from {q(person)}")); wrong = other(b); strangers += wrong; more = other(k); planted += more; old_ = sum(int(n) for _, n in changed_(b, cut, person)); reached += old_ > 0; line.append(f"found by an older version: {old_} of {len(ids_(b))} documents | rows of another author: now {wrong}, in the control {more}")
            out.flush(); print(f"SEARCH {i}, {d} days, planted author with the {name} changed documents ({many}): emptied / in memory, ms: " + ' | '.join(line), flush=True)
        back()
    print(f"CASES, {d} days: {taken} words of the {looked_} looked at are in six or more documents that changed since", flush=True)
for (name, d, what, form), v in sorted(got.items()): print(f"ALL, author with the {name}, {d} days, {what}, {form}: emptied middle {at([y[0] for y in v], .5):.0f}, largest {max(y[0] for y in v):.0f} | in memory middle {at([y[1] for y in v], .5):.0f}, largest {max(y[1] for y in v):.0f} | blocks from disk, middle {at([y[2] for y in v], .5):,}", flush=True)
back(); same_ = everyone == psql("select md5(string_agg(id::text || coalesce(created_by::text, ''), ' ' order by id)) from public.artifacts"); print(f"THE REAL AUTHORS ARE BACK: {same_}", flush=True)
half = asked_ // len(opt.get('parts', 'author-list,author-whole').split(',')); print(f"ANSWERS: {asked_} asked, another in {bad}, none in time in {nothing} | {reached} of {half} reach a document by its older version | CONTROL, the author untested for changed documents: another answer in {seen} of {half} | ROWS OF ANOTHER AUTHOR: now {strangers}, in the control {planted}", flush=True); sys.exit(2 if not seen or not planted or not reached else 1 if bad or strangers else 0)
