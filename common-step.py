"""common-step.py <list> <folder> db= [limit=300]: the first step of a search for very common words by itself: which documents have the words. Real words of public.document_search (the commonest, never printed) and made words of z_places.documents_made.
free: the planner chooses. word index: only the word index may serve the test (seq scan and plain index scan are switched off for the table of documents, which is read in a part of its own; the join with the artifacts comes after it under the planner's own settings in `free` alone).
count: the documents only. with the list: the rank is asked too, as today's form does, so each matching word list is read."""
import json, os, subprocess, sys, urllib.parse as U
opt = dict(a.split('=', 1) for a in sys.argv[3:]); p = U.urlsplit(os.environ['DISPATCH_TEST_DATABASE_URL']); dsn = U.urlunsplit(p._replace(path='/' + opt['db'])); out = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w'); LIMIT = opt.get('limit', '300')
def psql(text, may=False):
    g = subprocess.run(['psql', dsn, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-F', '\t'], input=text, capture_output=True, text=True, env={**os.environ, 'PGOPTIONS': '-c jit=off'})
    if g.returncode:
        if may and 'statement timeout' in g.stderr: return None
        print('REFUSED', g.stderr[:300].replace('\n', ' '), flush=True); sys.exit(2)
    return g.stdout.strip()
q = lambda s: "'" + str(s).replace("'", "''") + "'"; print('JIT', psql('show jit'), flush=True)
where = psql("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or 'public'
def emptied(): psql(f'checkpoint; select count(*) from {where}.pg_buffercache_evict_all();')
def nodes(n):
    yield n
    for c in n.get('Plans', []): yield from nodes(c)
T = {'real words': 'public.document_search', 'made words': 'z_places.documents_made'}; W = {}
T = {k: t for k, t in T.items() if psql(f"select to_regclass({q(t)}) is not null") == 't'}
for name, t in T.items():
    print(f"TABLE {name}, {t}: {psql(f'select relpages, reltuples::bigint, relallvisible from pg_class where oid = {q(t)}::regclass')} (pages, rows, pages all visible) | indexes {psql(f'select count(*) from pg_indexes where schemaname || chr(46) || tablename = {q(t)}')} | settings of the column {psql(f'select attstorage, attstattarget, attcompression from pg_attribute where attrelid = {q(t)}::regclass and attname = {q(chr(115) + chr(101) + chr(97) + chr(114) + chr(99) + chr(104))}')}", flush=True)
n_ = int(psql('select count(*) from public.document_search')); W['real words'] = [l.split('\t') for l in psql("select u.x, count(*)::numeric / (select count(*) from s) from s cross join lateral unnest(tsvector_to_array(s.search)) u(x) group by 1 order by 2 desc limit 2".join(('with s as materialized (select search from public.document_search tablesample system (3) repeatable (7377) where search is not null) ', ''))).split('\n')]
W['made words'] = [(w, '-') for w in ('zqk901x1', 'zqk29x1')]
for name, t in T.items():
    for k, (w, share) in enumerate(W[name]):
        tsq = q("'" + w.replace("'", "''") + "'") + '::tsquery'; cut = psql(f'select max(created_at) - interval {q("1 hour")} from {t}'); told = []
        for what, ask in (('count', 'count(*)'), ('with the list', f'count(*), sum(ts_rank_cd(v.search, {tsq}, 32))')):
            for way, more in (('free', ''), ('word index', 'set local enable_seqscan = off; set local enable_indexscan = off; set local enable_indexonlyscan = off;')):
                text = f"begin read only; set local statement_timeout = '{LIMIT}s'; set local work_mem = '64MB'; set local max_parallel_workers_per_gather = 0; set local track_io_timing = on; {more}\nexplain (analyze, buffers, format json) select {ask} from {t} v where v.search @@ {tsq} and v.created_at <= {q(cut)};\nrollback;\n"; r = []
                for cold in (True, False):
                    if cold: emptied()
                    g = psql(text, may=True); v = None if g is None else json.JSONDecoder().raw_decode(g[g.index('['):])[0][0]; r.append(v); out.write(json.dumps(dict(words=name, k=k, what=what, way=way, cold=cold, plan=v)) + '\n'); out.flush()
                scan = next((n for n in nodes((r[0] or r[1])['Plan']) if n.get('Relation Name')), {}) if r[0] or r[1] else {}; ms = lambda v: 'not in time' if v is None else f"{v['Execution Time']:.0f}"
                print(f"STEP ALONE, {name} {k + 1} (in {share} of a sample), {what}, {way}: emptied {ms(r[0])}, from memory {ms(r[1])} ms | {scan.get('Node Type')} {scan.get('Index Name', '')}, rows {scan.get('Actual Rows')}, planned {scan.get('Plan Rows')}, cost {scan.get('Total Cost')} | blocks from disk {r[0]['Plan']['Shared Read Blocks'] if r[0] else '-'}, in all {r[1]['Plan']['Shared Hit Blocks'] + r[1]['Plan']['Shared Read Blocks'] if r[1] else '-'}", flush=True)
