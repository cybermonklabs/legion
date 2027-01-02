"""kept-or-new.py <list> <folder> db= [steps=<300>] [judged=<all>] [warm=<100>] [look=<40>]: is a step that keeps the document's number slower than one that gives a new number? Both with the statements of pull request 21899 (words-pushed.sql), in turns, each pair with the same kind of edit on two different documents, by one writer, in the same state of memory as the 200 steps of words-pushed.py.
KEPT: as the pull request does it: the rows of the changed words go, the new ones come, under the same number.
NEW: a new number, every row of the new version comes, then every row of the old one goes: the same two statements without their EXCEPT part, in the order of the load test before.
RULE: kept is at most 10 % slower than new, in the middle and for 95 of 100, over all pairs.
PAGES: after each step the server's own counters say how many pages of the table and of its index were read from disk. LOOK: <look> more documents, where only the deletion runs, inside a transaction that is rolled back: its time, its time of reading, pages of the index and of the table."""
import json, os, re, statistics as S, subprocess, sys, time, urllib.parse as U
HERE = os.path.dirname(os.path.abspath(__file__)); opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def psql(text, file=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True)
    if g.returncode: print('REFUSED', g.stderr[:400], flush=True); sys.exit(1)
    return g.stdout.strip()
parts = dict(re.findall(r'^-- (\w+)Query\n(.*?);\s*$', open(os.path.join(HERE, 'words-pushed.sql')).read(), re.M | re.S)); assert sorted(parts) == ['deleteDocumentWords', 'insertDocumentWords', 'numberDocumentWords', 'switchDocumentWords'], sorted(parts)
def named(t):
    for a, b in (('artifact_versions', 'z_places.versions'), ('document_search', 'z_places.documents'), ('document_words_no', 'z_places.next_words_no'), ('document_words', 'z_places.document_words'), ('artifact_version_search', 'z_places.artifact_version_search')): t = re.sub(r'(?<![\w.])' + a + r'\b', b, t)
    return t
N, D, I, W = (named(parts[k + 'DocumentWords']) for k in ('number', 'delete', 'insert', 'switch'))
cut_ = lambda t, end: re.sub(r'\n\s*except\n.*?(?=' + end + ')', '', t, count=1, flags=re.S)
DN, IN = cut_(D, r'\) changed\n'), cut_(I, r'\) u\s+cross join lateral generate_series'); assert D.count('except') == I.count('except') == 1 and 'except' not in DN + IN and DN.count('artifact_version_search') == IN.count('artifact_version_search') == 1 and 'words_version' in DN and 'words_version' not in IN, (DN, IN)
NN = "select nextval('z_places.next_words_no')::integer from z_places.documents d join z_places.versions v on v.artifact_id = d.artifact_id and v.number = d.number where d.artifact_id = $1::uuid and d.number = $2 and d.words_version is distinct from d.number and v.search is not null"
packed = psql("select attstorage::text || ' ' || coalesce(nullif(attcompression::text, ''), 'as the server says') from pg_attribute where attrelid = 'public.artifact_versions'::regclass and attname = 'search'").split(' ', 1)
psql(f"""set client_min_messages = error; create or replace function z_places.artifact_version_search(p_search tsvector) returns tsvector language sql immutable parallel safe as 'select p_search';
drop table if exists z_places.versions, z_places.tried, z_places.pages; create table z_places.versions (artifact_id uuid not null, number int not null, search tsvector, unique (artifact_id, number)) with (autovacuum_enabled = off); alter table z_places.versions alter column search set storage {dict(x='extended', e='external', m='main', p='plain')[packed[0]]};
create table z_places.pages (o int generated always as identity, what text, heap bigint, index bigint);
create table z_places.tried (o int generated always as identity, at timestamptz, artifact_id uuid, kind text, sort text, words int, wrote int, gone int, number_ms float8, first_ms float8, second_ms float8, switch_ms float8, commit_ms float8, log bigint);
create or replace procedure z_places.tried_step(doc uuid, i bigint, v_kind text, v_sort text) language plpgsql as $p$
declare old z_places.documents; fresh tsvector; saves int := 1; v_no int; v_old int; v_number int; t timestamptz[]; l pg_lsn; n int; gone int; r record; begin
  select * into old from z_places.documents where artifact_id = doc; if old.words_version is distinct from old.number then raise exception 'a document without its rows'; end if;
  insert into z_places.versions values (doc, old.number, old.search) on conflict (artifact_id, number) do update set search = excluded.search; fresh := z_places.edit_at(old.search, i, v_kind = 'at the top'); if v_kind = 'several versions' then saves := 2 + floor(random() * 3)::int; end if; commit;
  if v_kind = 'removed' then
    delete from z_places.documents where artifact_id = doc; delete from z_places.versions where artifact_id = doc; perform z_places.step_rows(old.words_no, old.search, ''::tsvector); commit;
    insert into z_places.documents (artifact_id, number, created_at, search, project_key, owner, parties) values (doc, old.number + 1, old.created_at, fresh, old.project_key, old.owner, old.parties); insert into z_places.versions values (doc, old.number + 1, fresh); commit;
  else for k in 1..saves loop if k > 1 then fresh := z_places.edit_at(fresh, i + k, false); end if; update z_places.documents set search = fresh, number = number + 1 where artifact_id = doc; insert into z_places.versions values (doc, old.number + k, fresh) on conflict (artifact_id, number) do update set search = excluded.search; commit; end loop; end if;
  v_number := old.number + saves;
  for again in reverse (v_kind = 'rolled back')::int..0 loop
    t[1] := clock_timestamp(); l := pg_current_wal_insert_lsn(); if not pg_try_advisory_xact_lock(7377, hashtext(doc::text)) then raise exception 'held'; end if;
    if v_sort like 'new%' then select words_no into v_old from z_places.documents where artifact_id = doc; execute $n${NN}$n$ into v_no using doc, v_number; else execute $n${N}$n$ into v_no using doc, v_number; end if; if v_no is null then raise exception 'no number'; end if; t[2] := clock_timestamp();
    if v_sort like 'new%' then
      execute $n${IN}$n$ using doc, v_number, v_no; get diagnostics n = row_count; t[3] := clock_timestamp();
      if v_old is null then gone := 0; else execute $n${DN}$n$ using doc, v_number, v_old; get diagnostics gone = row_count; end if; t[4] := clock_timestamp();
    else
      execute $n${D}$n$ using doc, v_number, v_no; get diagnostics gone = row_count; t[3] := clock_timestamp();
      execute $n${I}$n$ using doc, v_number, v_no; get diagnostics n = row_count; t[4] := clock_timestamp();
    end if;
    execute $n${W}$n$ using doc, v_number, v_no; if not found and false then null; end if; t[5] := clock_timestamp(); if again = 1 then rollback; else commit; end if; t[6] := clock_timestamp();
  end loop;
  insert into z_places.tried (at, artifact_id, kind, sort, words, wrote, gone, number_ms, first_ms, second_ms, switch_ms, commit_ms, log) select t[1], doc, v_kind, v_sort, length(fresh), n, gone, extract(epoch from t[2] - t[1]) * 1000, extract(epoch from t[3] - t[2]) * 1000, extract(epoch from t[4] - t[3]) * 1000, extract(epoch from t[5] - t[4]) * 1000, extract(epoch from t[6] - t[5]) * 1000, pg_current_wal_insert_lsn() - l; commit;
  if (select words_version is distinct from number or words_no is distinct from v_no from z_places.documents where artifact_id = doc) then raise exception 'the version was not switched'; end if;
end $p$;""")

steps, warm, look = (int(opt.get(k, v)) for k, v in (('steps', 300), ('warm', 100), ('look', 40))); need = 2 * steps + warm + look
docs = psql(f"select artifact_id from (select t.artifact_id, min(md5(t.turn || 'kept or new')) as place from z_places.turns t join z_places.documents d using (artifact_id) where d.words_version = d.number and d.search is not null group by 1) x order by place limit {need}").split(); print(f'KEPT OR NEW: {len(docs)} different documents of {need}, each used once; the word lists are kept as {packed} | full_page_writes {psql("show full_page_writes")}', flush=True)
if len(docs) < need: print('TOO FEW DOCUMENTS'); sys.exit(2)
import random; draw = random.Random(73772); kind = lambda: (lambda c: 'at the top' if c < .15 else 'several versions' if c < .23 else 'rolled back' if c < .26 else 'removed' if c < .27 else 'at a random place')(draw.random())
TABLE = "'z_places.document_words'::regclass"; note = lambda what: f"select pg_stat_force_next_flush();\ninsert into z_places.pages (what, heap, index) select '{what}', heap_blks_read, idx_blks_read from pg_statio_all_tables where relid = {TABLE};"
step = lambda d, j, k, s: f"call z_places.tried_step('{d}', {j}, '{k}', '{s}');\n" + note(s)
psql("alter table z_places.document_words set (autovacuum_enabled = off);")
try:
    psql('checkpoint;'); psql('\n'.join(step(docs.pop(), 9400000 + j, kind(), ('kept', 'new')[j % 2] + ' warming') for j in range(warm)))
    text = [note('begin')]
    for j in range(steps): k = kind(); pair = [step(docs.pop(), 9500000 + j, k, 'kept'), step(docs.pop(), 9600000 + j, k, 'new')]; text += pair if j % 2 else pair[::-1]
    psql('\n'.join(text).replace('select pg_stat_force_next_flush();', 'select pg_stat_force_next_flush() \\g /dev/null')); looks = []
    for j in range(look):
        d = docs.pop(); psql(note('look')); got = psql(f"begin;\nexplain (analyze, buffers, format json) delete from z_places.document_words w using (select u.lexeme, u.positions, u.weights from z_places.documents d cross join lateral unnest(d.search) u where d.artifact_id = '{d}' except select u.lexeme, u.positions, u.weights from z_places.documents d cross join lateral unnest(z_places.edit_at(d.search, {9700000 + j}, false)) u where d.artifact_id = '{d}') changed where w.word = changed.lexeme collate \"C\" and w.no = (select words_no from z_places.documents where artifact_id = '{d}');\nrollback;")
        plan = json.loads(got)[0]; psql(note('looked')); c = [list(map(int, l.split('\t'))) for l in psql('select heap, index from z_places.pages order by o desc limit 2').splitlines()]; nodes = []
        def walk(n): nodes.append(n); [walk(m) for m in n.get('Plans', [])]
        walk(plan['Plan']); scan = [n for n in nodes if n.get('Alias') == 'w']; looks.append(dict(step='look', ms=plan['Execution Time'], read_ms=plan['Plan'].get('Shared I/O Read Time', 0), rows=int(max(n['Actual Rows'] * n['Actual Loops'] for n in scan)), probes=max(n['Actual Loops'] for n in scan), how=scan[-1]['Node Type'] + ' ' + scan[-1].get('Index Name', ''), heap=c[0][0] - c[1][0], index=c[0][1] - c[1][1], all_read=plan['Plan']['Shared Read Blocks'], hit=plan['Plan']['Shared Hit Blocks']))
finally: psql("alter table z_places.document_words reset (autovacuum_enabled);")
owed = psql("select count(*) from z_places.documents where words_version is distinct from number"); counted = [l.split('\t') for l in psql("select what, heap - lag(heap) over (order by o), index - lag(index) over (order by o) from z_places.pages where o >= (select o from z_places.pages where what = 'begin') and o < coalesce((select min(o) from z_places.pages where what = 'look'), 2147483647) order by o").splitlines()][1:]
rows = [json.loads(x) for x in psql("select to_jsonb(x) from (select *, number_ms + first_ms + second_ms + switch_ms + commit_ms as ms from z_places.tried where sort in ('kept', 'new') order by o) x").splitlines()]; assert len(rows) == len(counted) == 2 * steps and all(r['sort'] == c[0] for r, c in zip(rows, counted)), (len(rows), len(counted))
for n, (r, c) in enumerate(zip(rows, counted)): r.update(pair=n // 2, heap=int(c[1]), index=int(c[2])); out.write(json.dumps(dict(r, step='tried')) + '\n')
for l in looks: out.write(json.dumps(l) + '\n')
out.flush(); at = lambda v, q: sorted(v)[max(0, -(-int(len(v) * q * 1000) // 1000) - 1)]; told = {}
def line(name, g, key=None):
    if not g: return
    m = lambda k: S.median(r[k] for r in g); v = [r['ms'] for r in g]; a = ('delete', 'insert') if g[0]['sort'] == 'kept' else ('insert', 'delete')
    print(f"{name}: {len(g)} steps | middle {S.median(v):.1f} ms, 95 of 100 within {at(v, .95):.1f}, largest {max(v):.1f} | middles: number {m('number_ms'):.1f}, {a[0]} {m('first_ms'):.1f}, {a[1]} {m('second_ms'):.1f}, switch {m('switch_ms'):.1f}, commit {m('commit_ms'):.1f} | words {S.mean(r['words'] for r in g):.0f}, written {S.mean(r['wrote'] for r in g):.0f}, gone {S.mean(r['gone'] for r in g):.0f} | read from disk, middle: index {m('index'):.0f} pages, table {m('heap'):.0f} | log with whole pages {S.mean(r['log'] for r in g) / 1048576:.2f} MB", flush=True)
    if key: told[key] = (S.median(v), at(v, .95))
for w in ('kept', 'new'):
    line(w.upper(), [r for r in rows if r['sort'] == w], w); line(f'  {w}, the first 100', [r for r in rows if r['sort'] == w][:100])
    for k in ('at a random place', 'at the top', 'several versions', 'rolled back', 'removed'): line(f'  {w}, {k}', [r for r in rows if r['sort'] == w and r['kind'] == k])
plain = lambda w: [r for r in rows if r['sort'] == w and r['kind'] not in ('rolled back', 'removed')]; line('KEPT, without those rolled back or removed', plain('kept')); line('NEW, without those rolled back or removed', plain('new'))
draw2 = random.Random(1); by = {w: [r['ms'] for r in rows if r['sort'] == w] for w in ('kept', 'new')}; often = [[draw2.randrange(steps) for _ in range(steps)] for _ in range(2000)]; again = [(S.median([by['kept'][i] for i in o]) / S.median([by['new'][i] for i in o]), at([by['kept'][i] for i in o], .95) / at([by['new'][i] for i in o], .95)) for o in often]; span = lambda n: ' to '.join(f'{at([x[n] for x in again], q):.2f}' for q in (.025, .975))
a, b_ = told['kept'][0] / told['new'][0], told['kept'][1] / told['new'][1]; print(f'KEPT OVER NEW: middle {a:.2f} ({span(0)} when the pairs are drawn again), 95 of 100 {b_:.2f} ({span(1)}) | at most 1.10 in both: {"yes" if a <= 1.1 and b_ <= 1.1 else "NO"}')
if looks: m = lambda k: S.median(l[k] for l in looks); print(f"THE DELETION ALONE, {len(looks)} documents, {looks[0]['how']}: middle {m('ms'):.1f} ms, of these {m('read_ms'):.1f} reading from disk | rows that go {m('rows'):.0f}, one look into the index for each of {m('probes'):.0f} words | read from disk: index {m('index'):.0f} pages, table {m('heap'):.0f}, in memory already {m('hit'):.0f} | a page read takes {1000 * sum(l['read_ms'] for l in looks) / max(1, sum(l['all_read'] for l in looks)):.0f} microseconds")
print('DOCUMENTS BEHIND AFTERWARDS', owed); sys.exit(0 if owed == '0' else 2)
