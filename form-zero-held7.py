"""form-zero-held.py: form-zero-plain.py for a server that holds search_text_versions in memory (held3.py start before it). cold=no: the memory is never emptied. After each round it tells how many blocks of the table's rows, its indexes and its word lists were read, and how many of them from disk. plans=yes: first, for each plain word, the plan of today's form and of the large reading as a statement of its own, with the blocks of each index and table; plans=only ends there.
form-zero-plain.py: form-zero-fifty.py, and beside the function two plain ways. own: three statements in one transaction, the values of the viewer, the large reading with helpers allowed, and the rest of today's statement with the result as JSON. one: all in one statement, with helpers allowed; one-marked: the same while three functions that it calls are marked safe for helpers (taken back at the end). forms= names the forms.
form-zero-phrases.py <replay.json, read for do=phrases alone> <folder> db=<database> sql=one-word-statement.sql do=answers|time|phrases|gaps [hours=29] [target=169000] [helpers=4]: form 0 of third-form.md beside today's statement for past-time searches over comments, issues, asks and messages.
Form 0 stores nothing new. The reading stands in a function of its own (z_places.zero_hot), since today's statement calls functions that forbid helper processes. In it each text is tested once, the few nodes that the reader may not see and the deleted texts are read once, and only the texts at or above the border are handed on, with a count of the rest.
Everything rare keeps today's own text: status comments in another wording, and texts without an issue (their owner is asked by today's test).
answers: kept texts, ranks, borders and the number of the others of each kind, each against today's. In each transaction some nodes get an author (this reader, or another), some texts are deleted and some become status comments, and all is taken back. Controls: form 0 without the test of the nodes, and without the deleted texts.
time: first the COUNT alone (exact, and stopped at 10,001), then form 0 whole, each five at once, in memory and from emptied memory, for P, A1 and an OR of common words that reaches <target> standing texts.
phrases: the recorded searches numbers=111,75,43,36,35, each of which has a side that is a phrase with places between its words and no neighbours. Four forms: today's, today's through the index of pairs, form 0, and form 0 through the index of pairs (z_pairs_all of pairs-build.py must be here). Answers first, with form 0 without its test of the phrase as the control, then the times, the five searches at once.
fifty: every recorded phrase search that the index of pairs can serve, as pairs-mended.py chooses them, and besides plain words of production's sizes: for each size in plain=words:comments,... that many common words of this database which stand together in about so many comments <ago=7> days before the newest text, asked over every kind and over comments alone. The four forms of do=phrases (plain words: today's and form 0), answers first, then five at once from memory (rounds= times) and from emptied memory (once).
gaps: searches that are one phrase with places between its words and no neighbours, which the pairs cannot narrow. They are made from common words of this database, the second three places behind the first, one for each size in sizes=20000,60000,120000,200000 (standing texts that hold both words), and the recorded search alone=24 beside them. Today's form and form 0, answers first, then the times, five at once of each.
No word is printed."""
import json, os, random, re, statistics as S, subprocess, sys, threading, time
opt = dict(x.split('=', 1) for x in sys.argv[3:]); HERE = os.path.dirname(os.path.abspath(__file__)); dsn = opt.get('dsn') or os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + opt['db']; HOURS = float(opt.get('hours', 29)); CAP = int(opt.get('cap', 120)); HELPERS = int(opt.get('helpers', 4)); MARK = '2026-12-31T12:00:00.000000Z'
STATEMENT = open(os.path.join(HERE, opt['sql'])).read(); keep = open(os.path.join(sys.argv[2], 'near.jsonl'), 'w')
def stop(text): print('PROVES NOTHING:', text); sys.exit(2)
def run(sql, wait=None):
    got = subprocess.run(['psql', dsn, '-XAtq', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-v', 'VERBOSITY=terse'], input=sql, capture_output=True, text=True, timeout=wait or 7000); return got.stdout, got.stderr, got.returncode
def sure(sql):
    text, said, code = run(sql)
    if code: stop('the database refuses: ' + re.sub(r"'[^']*'", "'…'", said)[:240])
    return [l.split('\t') for l in text.splitlines() if l]
lit = lambda v: 'null' if v is None else "'" + v.replace("'", "''") + "'"
def one(text, a, b=None, n=1):  # the part of today's statement between two of its lines
    if text.count(a) != n: stop(f'the statement has another form at: {a[:40]}')
    i = text.index(a); return text[i:] if b is None else text[i:text.index(b, i)]
if STATEMENT.count(MARK) != 4: stop('the statement has another form')
head = one(STATEMENT, 'with q as not materialized', 'text_matched as materialized ('); matched = one(STATEMENT, 'text_matched as materialized (', 'text_standing as materialized ('); standing = one(STATEMENT, 'text_standing as materialized (', 'text_bounds as materialized ('); visible = one(STATEMENT, 'text_visible as materialized (', 'text_overfull as materialized ('); tail = one(STATEMENT, 'text_overfull as materialized (', "select (select coalesce(json_agg(w), '[]') from text_kept w)")
status = '  select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r\n    from status_comment_versions v, q where v.search @@ q.tsq\n'
if matched.count(status) != 1: stop('the status comments stand elsewhere')
searched = one(head, "case when v.kind = 'issue' and v.spec_version is not null", ' as search,')
seen_from = 'from text_standing w join text_bounds b on b.kind = w.kind\n'
if visible.count(seen_from) != 1 or visible.count('b.r as bound') != 1: stop('the visible texts stand elsewhere')
predicate = visible[visible.index('coalesce((select visible_node.visibility'):]; mine = re.search(r"visible_node\.visibility <> 'author' or \(case when .*? else (coalesce\(case\n.*?, false\)) end\)\n\t\tfrom graph_nodes", predicate, re.S)
if not mine: stop('the test of a node stands elsewhere')
MINE = mine.group(1).replace('$9::jsonb', 'asker')
NOW = "'" + MARK + "'::timestamptz"
def body(negative, rank=True, nodes=True, deleted=True, near=None, phrase=True):
    gone = lambda k: f"v.id <> all(gone_{k}s)" if deleted else 'true'; clear = "not (v.id = any(refused_ids) and v.kind || '/' || v.id = any(refused))" if nodes else 'true'; may = '(every or v.project_key = any(sees))'
    return f"""
    select v.kind, v.id, v.issue_key, v.project_key, {'ts_rank_cd(s.search, asked, 32)' if rank else '0::real'} as r, not (v.issue_key is null and v.kind in ('comment', 'ask')) as settled
      from public.search_text_versions v cross join lateral (select {searched} as search offset 0) s
     where v.started_at <= cut and v.ended_at > cut and {'true' if negative else near or 'v.search @@ found'} and (kinds is null or (v.kind = any(kinds)) is true)
       and (project = '' or v.issue_key is null or v.project_key = project) and (v.kind <> 'comment' or v.id <> all(status_ids))
       and case when plain and (v.spec_version is null or v.ended_at = 'infinity') then true else {'s.search @@ asked' if phrase else 'true'} end
       and case v.kind when 'comment' then v.issue_key is null or {may} and {gone('comment')} and {clear}
                       when 'ask' then v.issue_key is null or {may} and {clear}
                       when 'message' then (project = '' or v.project_key = project) and {may} and {gone('message')} and {clear}
                       when 'issue' then not (v.id = any(own_keys)) and {clear}
                         and exists (select from public.issues i where i.key = v.id and (project = '' or i.project_key = project) and (every or coalesce(i.project_key = any(sees), false)))
                         and exists (select from public.events e where e.issue_key = v.id and e.type in ('issue.created', 'issue.updated', 'issue.closed'))
                       else false end"""
def body_shared(negative, near=None):  # one reading with helpers, the ranks of comments, asks and messages made in it; the issues go on with their own text, since a test on the row in hand (a correlated SubPlan) may never stand below a Gather (PostgreSQL 15.4)
    clear = "not (v.id = any(refused_ids) and v.kind || '/' || v.id = any(refused))"; may = '(every or v.project_key = any(sees))'
    rows = f"""
    select v.kind, v.id, v.issue_key, v.project_key, case when v.kind = 'issue' then null else ts_rank_cd(v.search, asked, 32) end as r, v.event_seq, v.spec_version, v.ended_at, v.spec_artifact_id, case when v.kind = 'issue' then v.search end as search
      from public.search_text_versions v
     where v.started_at <= cut and v.ended_at > cut and {'true' if negative else near or 'v.search @@ found'} and (kinds is null or (v.kind = any(kinds)) is true)
       and (project = '' or v.issue_key is null or v.project_key = project) and (v.kind <> 'comment' or v.id <> all(status_ids))
       and (v.kind = 'issue' or plain or v.search @@ asked)
       and case v.kind when 'comment' then v.issue_key is null or {may} and v.id <> all(gone_comments) and {clear}
                       when 'ask' then v.issue_key is null or {may} and {clear}
                       when 'message' then (project = '' or v.project_key = project) and {may} and v.id <> all(gone_messages) and {clear}
                       when 'issue' then not (v.id = any(own_keys)) and {clear}
                       else false end"""
    hits = f"""
    select w.kind, w.id, w.issue_key, w.project_key, w.r, not (w.issue_key is null and w.kind in ('comment', 'ask')) as settled from hot_rows w where w.kind <> 'issue'
    union all
    select v.kind, v.id, v.issue_key, v.project_key, ts_rank_cd(s.search, asked, 32), true from hot_rows v cross join lateral (select {searched} as search offset 0) s
     where v.kind = 'issue' and case when plain and (v.spec_version is null or v.ended_at = 'infinity') then true else s.search @@ asked end
       and exists (select from public.issues i where i.key = v.id and (project = '' or i.project_key = project) and (every or coalesce(i.project_key = any(sees), false)))
       and exists (select from public.events e where e.issue_key = v.id and e.type in ('issue.created', 'issue.updated', 'issue.closed'))"""
    return rows, hits
START = f"""  if coalesce(querytree(asked), '') = '' then return; end if;
  select coalesce((viewer->>'all')::boolean, false), coalesce((select array_agg(x) from jsonb_array_elements_text(case when jsonb_typeof(viewer->'sees') = 'array' then viewer->'sees' else '[]' end) x), '{{}}') into every, sees;
  select coalesce(array_agg(visible_node.id), '{{}}'), coalesce(array_agg(visible_node.kind || '/' || visible_node.id), '{{}}') into refused_ids, refused from public.graph_nodes visible_node where visible_node.visibility = 'author' and visible_node.kind in ('comment', 'ask', 'message', 'issue') and not {MINE};
  select coalesce(array_agg(id::text), '{{}}') into gone_comments from public.comments where deleted_at is not null; select coalesce(array_agg(id::text), '{{}}') into gone_messages from public.messages where deleted_at is not null;
  negative := querytree(asked) = 'T'; if not negative then found := regexp_replace(querytree(asked), '<[0-9]*-?>', '&', 'g')::tsquery; plain := found = asked; end if;
"""
ASKED = 'asked tsquery, cut timestamptz, project text, viewer jsonb, asker jsonb, own_keys text[], status_ids text[], wanted int, kinds text[]'
NAMES = "every boolean; sees text[]; refused_ids text[]; refused text[]; gone_comments text[]; gone_messages text[]; negative boolean; plain boolean := false; found tsquery;"
SETTINGS = f"set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_custom_plan set jit = off set work_mem = '64MB' set max_parallel_workers_per_gather = {HELPERS} set parallel_setup_cost = 0 set parallel_tuple_cost = 0 set min_parallel_table_scan_size = 0 set min_parallel_index_scan_size = 0"
def hot(name, **how):
    rest = """), k as materialized (select h.kind, h.r, count(*) as n from hits h where h.settled group by 1, 2),
    b as materialized (select x.kind, coalesce(max(x.r) filter (where x.upto >= wanted), min(x.r)) as r from (select k.kind, k.r, sum(k.n) over (partition by k.kind order by k.r desc) as upto from k) x group by 1)
    select h.kind, h.id, h.issue_key, h.project_key, h.r, h.settled, null::bigint from hits h left join b on b.kind = h.kind where not h.settled or h.r >= b.r
    union all select k.kind, null, null, null, null, true, sum(k.n)::bigint from k join b on b.kind = k.kind where k.r < b.r group by 1;"""
    return f"create function z_places.{name}({ASKED}) returns table (kind text, id text, issue_key text, project_key text, r real, settled boolean, below bigint) language plpgsql stable {SETTINGS} as $f$\n#variable_conflict use_column\ndeclare {NAMES} begin\n{START}  if negative then return query with hits as materialized ({body(True, **how)}\n    {rest}\n  else return query with hits as materialized ({body(False, **how)}\n    {rest}\n  end if; end $f$;\n"
def counting(name, most):
    top = f'limit {most}' if most else ''
    return f"create function z_places.{name}({ASKED}) returns table (settled boolean, n bigint) language plpgsql stable {SETTINGS} as $f$\n#variable_conflict use_column\ndeclare {NAMES} begin\n{START}  return query select h.settled, count(*) from ({body(False, rank=False)} {top}) h group by 1; end $f$;\n"
GIVES = '(tsquery, timestamptz, text, jsonb, jsonb, text[], text[], int, text[])'; ALL_ = ('zero_hot', 'zero_nodes', 'zero_deleted', 'zero_count', 'zero_stopped')
drop = ''.join(f'drop function if exists z_places.{n}{GIVES};\n' for n in ALL_)
sure('create schema if not exists z_places;\n' + drop + hot('zero_hot') + hot('zero_nodes', nodes=False) + hot('zero_deleted', deleted=False) + counting('zero_count', 0) + counting('zero_stopped', 10001))
import atexit; atexit.register(lambda: run(drop))
listed = lambda k: [k] if isinstance(k, str) else list(k)
def zero(f, kinds=None, call=None):
    call = call or f"hot as materialized (select h.* from q, z_places.{f}(q.tsq, {NOW}, $2, q.viewer, $9::jsonb, q.own_keys, (select coalesce(array_agg(x.id), '{{}}') from status_comment_versions x), $3, {'null' if not kinds else 'array[' + ', '.join(map(lit, listed(kinds))) + ']'}) h),\n"
    texts = 'text_matched as materialized (\n' + (status if not kinds or 'comment' in listed(kinds) else status.replace('where v.search', 'where false and v.search')) + '  union all\n  select h.kind, h.id, h.issue_key, h.project_key, h.r from hot h where not h.settled\n),\n'
    extra = visible.replace('text_visible as', 'extra_visible as').replace('b.r as bound', 'null::real as bound').replace(seen_from, 'from text_standing w\n')
    rows = "all_visible as materialized (select h.kind, h.id, h.issue_key, null::timestamptz as created_at, h.r from hot h where h.settled and h.id is not null union all select e.kind, e.id, e.issue_key, e.created_at, e.r from extra_visible e),\n"
    bounds = "text_bounds as materialized (select k.kind, (select min(top.r) from (select a.r from all_visible a where a.kind = k.kind order by a.r desc limit $3) top) as r from (values ('comment'), ('ask'), ('message'), ('issue')) k(kind)),\ntext_visible as materialized (select a.kind, a.id, a.issue_key, a.created_at, a.r, b.r as bound from all_visible a join text_bounds b on b.kind = a.kind),\n"
    return head + call + texts + standing + extra + rows + bounds + tail, "(select h.kind, h.below as n from hot h where h.below is not null union all select v.kind, count(*) from text_visible v where v.r < v.bound group by 1 union all select t.kind, count(*) from text_tied t where t.place > $3 group by 1)"
PUT = re.compile(r"(?<![\w.'$])(asked|cut|found|project|every|sees|refused_ids|refused|gone_comments|gone_messages|status_ids|own_keys|kinds|plain|wanted)(?![\w.'(])")
FREE = f"set local max_parallel_workers_per_gather = {HELPERS}; set local parallel_setup_cost = 0; set local parallel_tuple_cost = {opt.get('tuplecost', '0')}; set local min_parallel_table_scan_size = 0; set local min_parallel_index_scan_size = '{opt.get('indexfrom', '0')}';\n"
if opt.get('free') == 'usual': FREE = f"set local max_parallel_workers_per_gather = {HELPERS}; set local enable_seqscan = off;\n"  # the server's own prices: helpers only where much is read, and never the whole table
BOUND = ''.join(f'set local {n} to default; ' for n in ('max_parallel_workers_per_gather', 'parallel_setup_cost', 'parallel_tuple_cost', 'min_parallel_table_scan_size', 'min_parallel_index_scan_size', 'enable_seqscan')) + '\n'
array = lambda v: lit('{' + ','.join('"' + x.replace('\\', '\\\\').replace('"', '\\"') + '"' for x in v) + '}') + '::text[]'; FOUND = "regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')"; HOT = 'kind text, id text, issue_key text, project_key text, r real, settled boolean, below bigint'
VALUES = f"""coalesce((q.viewer->>'all')::boolean, false) as every, coalesce((select array_agg(x) from jsonb_array_elements_text(case when jsonb_typeof(q.viewer->'sees') = 'array' then q.viewer->'sees' else '[]' end) x), '{{}}') as sees, n.refused_ids, n.refused,
  (select coalesce(array_agg(c.id::text), '{{}}') from public.comments c where c.deleted_at is not null) as gone_comments, (select coalesce(array_agg(m.id::text), '{{}}') from public.messages m where m.deleted_at is not null) as gone_messages, (select coalesce(array_agg(x.id), '{{}}') from status_comment_versions x) as status_ids
  from q, (select coalesce(array_agg(visible_node.id), '{{}}') as refused_ids, coalesce(array_agg(visible_node.kind || '/' || visible_node.id), '{{}}') as refused from public.graph_nodes visible_node where visible_node.visibility = 'author' and visible_node.kind in ('comment', 'ask', 'message', 'issue') and not {re.sub(r'(?<![\w.])asker(?!\w)', '$9::jsonb', MINE)}) n"""
FIRST = head.rstrip().rstrip(',') + f" select row_to_json(y) from (select q.tsq::text as asked, querytree(q.tsq) = 'T' as negative, case when querytree(q.tsq) <> 'T' then {FOUND} end as found, coalesce({FOUND}::tsquery = q.tsq, false) as plain, {VALUES}) y"
def reading(names, hits, near=None, q_=False, shared=False):
    put = lambda b: PUT.sub(lambda m: names[m[1]], b).replace('NEARHERE', near or '')
    if shared:
        rows_, hits_ = body_shared(hits['negative'], 'NEARHERE' if near else None); ctes, last = reading(names, hits, near); return f"hot_rows as materialized ({put(rows_)}), hot_hits as materialized ({put(hits_)}), " + ctes[ctes.index('hot_k as materialized'):], last
    b = body(hits['negative'], near='NEARHERE' if near else None); b = b.replace('from public.search_text_versions v cross join', 'from q cross join public.search_text_versions v cross join') if q_ else b
    return f"hot_hits as materialized ({PUT.sub(lambda m: names[m[1]], b).replace('NEARHERE', near or '')}), hot_k as materialized (select h.kind, h.r, count(*) as n from hot_hits h where h.settled group by 1, 2),\n hot_b as materialized (select x.kind, coalesce(max(x.r) filter (where x.upto >= {names['wanted']}), min(x.r)) as r from (select k.kind, k.r, sum(k.n) over (partition by k.kind order by k.r desc) as upto from hot_k k) x group by 1)", "select h.kind, h.id, h.issue_key, h.project_key, h.r, h.settled, null::bigint as below from hot_hits h left join hot_b b on b.kind = h.kind where not h.settled or h.r >= b.r union all select k.kind, null, null, null, null, true, sum(k.n)::bigint from hot_k k join hot_b b on b.kind = k.kind where k.r < b.r group by 1"
def large(x, v, near=None, shared=False):  # the large reading as a statement of its own, its values written in, as the program plans it
    names = dict(asked=lit(v['asked']) + '::tsquery', found=lit(v['found']) + '::tsquery', plain=str(v['plain']).lower(), cut=f"'{x['at']}'::timestamptz", project=lit(x['project']), every=str(v['every']).lower(), own_keys="'{}'::text[]", kinds=array(listed(x['kinds'])) if x['kinds'] else 'null::text[]', wanted='100', **{n: array(v[n]) for n in ('sees', 'refused_ids', 'refused', 'gone_comments', 'gone_messages', 'status_ids')})
    ctes, last = reading(names, v, near, False, shared); return f"with {ctes}\n select coalesce(json_agg(h), '[]') from ({last}) h"
def single(x, v, near=None):  # all in one statement
    of = lambda n: f'(select a.{n} from hot_start a)'; names = dict(asked='q.tsq', found=f'{FOUND}::tsquery', plain=f'({FOUND}::tsquery = q.tsq)', cut=NOW, project='$2', every=of('every'), own_keys='q.own_keys', kinds=array(listed(x['kinds'])) if x['kinds'] else 'null::text[]', wanted='$3', **{n: of(n) + '::text[]' for n in ('sees', 'refused_ids', 'refused', 'gone_comments', 'gone_messages', 'status_ids')})
    ctes, last = reading(names, v, near, True); return zero('', x['kinds'], f'hot_start as materialized (select {VALUES}),\n{ctes},\nhot as materialized ({last}),\n')
UNSAFE = ('user_threads_login(text)', 'session_clause_visible(text, jsonb, boolean)', 'session_content_visible(text, jsonb)'); marked = [False]
def mark(to):
    if marked[0] != to: sure(''.join(f"alter function public.{f} parallel {'safe' if to else 'unsafe'};" for f in UNSAFE)); marked[0] = to
def today(kinds=None, near=None):
    t = matched
    if near:
        if t.count(WORDS_) != 1: stop('the words stand elsewhere')
        t = t.replace(WORDS_, near)
    if kinds:
        if t.count('and true\n') != 2: stop('the kinds stand elsewhere')
        t = t.replace('and true\n', (f"and (v.kind = any(array[{', '.join(map(lit, listed(kinds)))}])) is true\n" if near else f"and v.kind = any(array[{', '.join(map(lit, listed(kinds)))}])\n"))
        t = t.replace(status, status.replace('where v.search', f"where {'true' if 'comment' in listed(kinds) else 'false'} and v.search"))
    return head + t + standing + one(STATEMENT, 'text_bounds as materialized (', 'text_visible as materialized (') + visible + tail, "(select v.kind, count(*) as n from text_visible v where v.r < v.bound group by 1 union all select t.kind, count(*) from text_tied t where t.place > $3 group by 1)"
WORDS_ = "v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery"
OUT = """select 'kept', w.kind, w.id, w.r::text from text_kept w union all select 'border', b.kind, null, b.r::text from text_bounds b where b.r is not null union all select 'others', o.kind, null, sum(o.n)::text from {} o group by o.kind having sum(o.n) > 0 order by 1, 2, 3"""
SHORT = "select (select count(*) from text_kept), (select coalesce(sum(o.n), 0) from {} o)"
TYPES = '(text, text, int, text, text[], text, text, timestamptz, jsonb, jsonb)'; PRE = "set local jit = off; set local plan_cache_mode = force_custom_plan; set local work_mem = '64MB';" + f" set local statement_timeout = '{CAP}s';\n"
ASKER = json.dumps({'kind': 'user', 'id': 'alice', 'owner': None, 'service': None, 'author': {'kind': 'person', 'id': 'alice'}, 'person_scope': True})
def text_of(form, out_, cut, kinds=None): t, others = (today(kinds) if form == 'today' else zero(form, kinds)); return t.replace(MARK, cut) + out_.format(others)
def call(x, viewer): return f"execute z_s({lit(x['words'])}, {lit(x.get('project', ''))}, 100, {lit(x['words'])}, {lit(x.get('own', '{}'))}, '', '', null, {lit(ASKER)}, {lit(json.dumps(viewer))});\n"
share_ = min(100.0, 100 * 20000 / max(1.0, float(sure("select reltuples from pg_class where oid = 'public.search_text_versions'::regclass")[0][0])))
projects = [r[0] for r in sure(f"select project_key from public.search_text_versions tablesample system ({share_}) repeatable (7377) group by 1 order by count(*) desc")]; every_ = [r[0] for r in sure('select key from public.projects order by key')]
base = dict(person='alice', session='', own_sign_in=False, lists=[], issued=[]); VIEWERS = {'sees all': dict(base, all=True, open=True, private=False, sees=[]), 'all but the largest project': dict(base, all=False, open=True, private=False, sees=[p for p in every_ if p != projects[0]]), 'not open, so status comments have another wording': dict(base, all=False, open=False, private=False, sees=[p for p in every_ if p != projects[min(1, len(projects) - 1)]])}
newest = sure("select to_char(max(started_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from public.search_text_versions")[0][0]
def back(hours): return sure(f"select to_char((timestamptz '{newest}' - interval '{hours} hours') at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')")[0][0]
CUT = back(HOURS); STANDS = lambda cut: f"v.started_at <= '{cut}'::timestamptz and v.ended_at > '{cut}'::timestamptz"; size = float(sure("select greatest(1, reltuples) from pg_class where oid = 'public.search_text_versions'::regclass")[0][0]); few = min(100.0, 100 * 3000 / size)
found = sure(f"""set work_mem = '512MB'; with s as materialized (select v.kind, v.search from public.search_text_versions v tablesample system ({few}) repeatable (7377) where {STANDS(CUT)}),
 w as (select l.lexeme, count(*) as n, count(*) filter (where s.kind = 'comment') as comments, (select count(*) from s where kind = 'comment') as allcomments from s cross join lateral unnest(s.search) l where l.lexeme ~ '^[a-z]{{4,14}}$' group by 1 having count(*) > 4)
 select lexeme, n, comments, allcomments from w where to_tsquery('english', lexeme)::text = quote_literal(lexeme) and to_tsvector('english', lexeme)::text like quote_literal(lexeme) || ':%' order by n desc, lexeme""")
if len(found) < 40: stop(f'only {len(found)} words')
WANT = float(opt.get('comments', 0.134)); P = min(found, key=lambda x: (abs(int(x[2]) / max(int(x[3]), 1) - WANT), x[0])); A = [x for x in found if x[0] != P[0]]
print(f"SETTINGS {sure('select version()')[0][0][:20]}, helpers asked for each search {HELPERS}, for all together {sure('show max_parallel_workers')[0][0]} | the past time lies {HOURS:g} hours before the newest version | texts without an issue among comments and asks: {sure('select count(*) from public.search_text_versions where issue_key is null and kind in (' + lit('comment') + ', ' + lit('ask') + ')')[0][0]} versions | deleted comments and messages {sure('select (select count(*) from public.comments where deleted_at is not null) + (select count(*) from public.messages where deleted_at is not null)')[0][0]} | nodes with an author only {sure('select count(*) from public.graph_nodes where visibility = ' + lit('author'))[0][0]}", flush=True)
NODE_COLUMNS, NODE_VALUES = ', supertag, state, made_at, source_event', ", z.kind, 'live', now(), 0"; bad = 0
bad_ids = sure(f"select count(*) from public.search_text_versions v where v.kind in ('comment', 'ask', 'message') and v.id !~ '^[0-9a-f]{{8}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{4}}-[0-9a-f]{{12}}$'")[0][0]; print('VERSIONS of comments, asks and messages whose id is no uuid (today leaves them out, form 0 does not ask):', bad_ids, flush=True)
if bad_ids != '0': stop('some ids are no uuid')

word = lambda x: x[0]; A_ = lambda n: word(A[min(n, len(A)) - 1])
def standing_of(text, cut=CUT, more=''): return [int(x) for x in sure(f"set max_parallel_workers_per_gather = 8; select count(*), count(*) filter (where {STANDS(cut)}), count(*) filter (where {STANDS(cut)} and v.kind = 'issue' and v.spec_version is not null and v.ended_at < 'infinity') from public.search_text_versions v where v.search @@ websearch_to_tsquery('english', {lit(text)})")[0]]
def near(apart):  # two of the common words that stand side by side, or with one small word between them that the word list leaves out
    known = ', '.join(lit(x[0]) for x in found[:150]); gap = '' if apart == 1 else ' and not exists (select from u z where z.kind = a.kind and z.id = a.id and z.event_seq = a.event_seq and z.at = a.at + 1)'
    return [(r[0], r[1]) for r in sure(f"""set work_mem = '512MB'; with s as materialized (select v.kind, v.id, v.event_seq, v.search from public.search_text_versions v tablesample system ({few}) repeatable (7377) where {STANDS(CUT)}), u as materialized (select s.kind, s.id, s.event_seq, l.lexeme, p.at from s cross join lateral unnest(s.search) l cross join lateral unnest(l.positions) p(at)){'' if apart == 1 else ''}
 select a.lexeme, b.lexeme from u a join u b on b.kind = a.kind and b.id = a.id and b.event_seq = a.event_seq and b.at = a.at + {apart} where a.lexeme in ({known}) and b.lexeme in ({known}) and a.lexeme <> b.lexeme{gap} group by 1, 2 order by count(*) desc, 1, 2 limit 6""")]
if opt['do'] == 'answers':
    pairs_, wide = near(1), near(2)
    if not pairs_: stop('no two common words stand side by side')
    many = sure("select id, project_key from public.search_text_versions where kind = 'issue' group by 1, 2 order by count(*) desc, 1 limit 1")[0]; title = sure(f"select l.lexeme from (select search from public.search_text_versions where kind = 'issue' and id = {lit(many[0])} order by started_at desc limit 1) v cross join lateral unnest(v.search) l where 'A' = any(l.weights) and l.lexeme ~ '^[a-z]+$' order by 1 limit 1")
    C = [dict(name='P', words=word(P))] + [dict(name=f'A{n}', words=A_(n)) for n in (1, 2, 4, 16)] + [dict(name='the least common of the list', words=word(found[-1]))]
    C += [dict(name='two common words', words=f'{A_(2)} {A_(4)}'), dict(name='two common words, one project', words=f'{A_(2)} {A_(4)}', project=projects[0]), dict(name='five common words', words=' '.join(A_(n) for n in (1, 3, 5, 8, 13))), dict(name='one word or another', words=f'{word(P)} OR {A_(3)}'), dict(name='a word without another', words=f'{A_(1)} -{A_(2)}'), dict(name='only a word left out', words=f'-{A_(1)}', project=projects[min(2, len(projects) - 1)])]
    C += [dict(name='a phrase', words=f'"{pairs_[0][0]} {pairs_[0][1]}"'), dict(name='a phrase, one project', words=f'"{pairs_[-1][0]} {pairs_[-1][1]}"', project=projects[0]), dict(name='a phrase, comments alone', words=f'"{pairs_[0][0]} {pairs_[0][1]}"', kinds='comment'), dict(name='a phrase and a word', words=f'"{pairs_[min(1, len(pairs_) - 1)][0]} {pairs_[min(1, len(pairs_) - 1)][1]}" {A_(1)}'), dict(name='P, comments alone', words=word(P), kinds='comment'), dict(name='P, issues alone', words=word(P), kinds='issue')]
    if wide: C += [dict(name='a phrase with a small word between', words=f'"{wide[0][0]} the {wide[0][1]}"')]
    C += [dict(name='a number that names an issue', words=many[0].split('-')[-1] + ' OR ' + A_(4), own='{' + many[0] + '}')] + ([dict(name='a title word of the issue with the most versions', words=title[0][0])] if title else [])
    if 'only' in opt: C = [x for x in C if opt['only'] in x['name']]
    TIMES = (0.25, 24, 720, 4320); cuts = {h: back(h) for h in TIMES}; todo = [(i, x, v, TIMES[(i + j) % 4]) for i, x in enumerate(C) for j, v in enumerate(VIEWERS)] + [(0, C[0], 'sees all', h) for h in TIMES] + [(1, C[min(1, len(C) - 1)], 'all but the largest project', h) for h in TIMES]
    random.Random(7377).shuffle(todo); LANES = int(opt.get('beside', 4)); lock = threading.Lock(); results = []; rest = list(enumerate(todo)); wrong = []
    def parts(text):
        got, name = {}, None
        for l in text.splitlines():
            if l.startswith('==\t'): name = l.split('\t')[1]; got[name] = []
            elif name: got[name].append(l)
        return {k: sorted(v) for k, v in got.items()}
    def lane(k):
        while True:
            with lock:
                if not rest: return
                n, (i, x, who, hours) = rest.pop(0)
            try:
                cut = cuts[hours]; viewer = VIEWERS[who]; kinds = x.get('kinds'); share = f"abs(hashtext(z.id)) % {LANES} = {k}"
                ids = sure(f"begin; {PRE} prepare z_s{TYPES} as {text_of('zero_hot', OUT, cut, kinds)};\n{call(x, viewer)}rollback;"); kept_ = [(r[1], r[2]) for r in ids if r[0] == 'kept']; random.Random(n).shuffle(kept_)
                low = sure(f"set statement_timeout = '{CAP}s'; select v.kind, v.id from public.search_text_versions v where {STANDS(cut)} and v.search @@ nullif(regexp_replace(querytree(websearch_to_tsquery('english', {lit(x['words'])})), '<[0-9]*-?>', '&', 'g'), 'T')::tsquery limit 400"); low = [tuple(r) for r in low]; random.Random(n).shuffle(low)
                pool = list(dict.fromkeys(kept_[:200] + low)); half = [pool[a::4] for a in range(4)]; values = lambda l: ', '.join(f'({lit(a)}, {lit(b)})' for a, b in l[:60]) or "('none', 'none')"
                plant = f"""set local session_replication_role = replica;
with z as (select * from (values {values(half[0])}) z(kind, id) where {share} limit 15), y as (insert into public.graph_nodes (kind, id, visibility, made_by{NODE_COLUMNS}) select z.kind, z.id, 'author', '{{"kind": "user", "id": "bob"}}'{NODE_VALUES} from z on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by returning 1) select 'PLANTED', 'of another', count(*) from y;
with z as (select * from (values {values(half[1])}) z(kind, id) where {share} limit 15), y as (insert into public.graph_nodes (kind, id, visibility, made_by{NODE_COLUMNS}) select z.kind, z.id, 'author', '{{"kind": "user", "id": "alice"}}'{NODE_VALUES} from z on conflict (kind, id) do update set visibility = 'author', made_by = excluded.made_by returning 1) select 'PLANTED', 'of this reader', count(*) from y;
with z as (select * from (values {values(half[2])}) z(kind, id) where {share} and kind = 'comment' limit 15), y as (update public.comments c set deleted_at = now() from z where c.id::text = z.id and c.deleted_at is null returning 1) select 'PLANTED', 'deleted comments', count(*) from y;
with z as (select * from (values {values(half[2])}) z(kind, id) where {share} and kind = 'message' limit 15), y as (update public.messages c set deleted_at = now() from z where c.id::text = z.id and c.deleted_at is null returning 1) select 'PLANTED', 'deleted messages', count(*) from y;
with z as (select * from (values {values(half[3])}) z(kind, id) where {share} and kind = 'comment' limit 15), y as (update public.comments c set author = '{{"kind": "system", "id": "parent-status-rule"}}' from z where c.id::text = z.id returning 1) select 'PLANTED', 'status comments', count(*) from y;
set local session_replication_role = origin;
"""
                forms = ('today', 'zero_hot', 'zero_nodes', 'zero_deleted'); script = f"begin;\n{PRE}{plant}" + ''.join(f"select '==', '{f}';\nprepare z_s{TYPES} as {text_of(f, OUT, cut, kinds)};\n{call(x, viewer)}deallocate z_s;\n" for f in forms) + 'rollback;\n'
                text, said, code = run(script)
                if code:
                    with lock: results.append(dict(name=x['name'], who=who, hours=hours, cut=True, why='its time' if 'statement timeout' in said else re.sub(r"'[^']*'", "'…'", said)[:200]))
                    continue
                got = parts(text); planted = {l.split('\t')[1]: int(l.split('\t')[2]) for l in text.splitlines() if l.startswith('PLANTED\t')}; t = got['today']
                x_ = dict(name=x['name'], who=who, hours=hours, kept=sum(l.startswith('kept') for l in t), others=sum(int(l.split('\t')[3]) for l in t if l.startswith('others')), same=got['zero_hot'] == t, nodes=got['zero_nodes'] == t, deleted=got['zero_deleted'] == t, planted=planted, cut=False)
                with lock:
                    results.append(x_); keep.write(json.dumps(x_) + '\n'); keep.flush()
                    if not x_['same'] and len(wrong) < 6: a, b = set(t), set(got['zero_hot']); wrong.append(1); print(f"DIFFERS: {x['name']}, {who}, {hours:g} hours back | lines today alone {len(a - b)}, form 0 alone {len(b - a)} | of sort:", sorted({' '.join(l.split('\t')[:2]) for l in a ^ b})[:8], flush=True)
            except BaseException as e:
                with lock: results.append(dict(name=x['name'], who=who, hours=hours, cut=True, why=f'{type(e).__name__} {e}'[:160]))
    T = [threading.Thread(target=lane, args=(k,)) for k in range(LANES)]; [t.start() for t in T]; [t.join() for t in T]
    done = [x for x in results if not x['cut']]
    for name in dict.fromkeys(x['name'] for x in C):
        r_ = [x for x in results if x['name'] == name]; d = [x for x in r_ if not x['cut']]; print(f"ANSWERS {name}: the same {sum(x['same'] for x in d)} of {len(d)}, with kept texts {sum(x['kept'] > 0 for x in d)}, with others {sum(x['others'] > 0 for x in d)}, most others {max([x['others'] for x in d] or [0])} | not answered {len(r_) - len(d)} {sorted({x['why'] for x in r_ if x['cut']})[:2] if len(r_) > len(d) else ''}", flush=True)
    for who in VIEWERS: d = [x for x in done if x['who'] == who]; print(f"BY READER {who}: the same {sum(x['same'] for x in d)} of {len(d)}, with kept texts {sum(x['kept'] > 0 for x in d)}")
    total = {k: sum(x['planted'].get(k, 0) for x in done) for k in ('of another', 'of this reader', 'deleted comments', 'deleted messages', 'status comments')}; print('PLANTED for one transaction each:', ', '.join(f'{k} {v}' for k, v in total.items()))
    controls = [sum(not x[k] for x in done) for k in ('nodes', 'deleted')]; print(f"CONTROLS: without the test of the nodes {controls[0]} of {len(done)} answers differ from today's, without the deleted texts {controls[1]}"); bad = sum(not x['same'] for x in done)
    print(f"ALL ANSWERS: {len(done) - bad} of {len(done)} the same as today's, {sum(x['kept'] > 0 for x in done)} of them with kept texts; not answered {len(results) - len(done)}", flush=True)
    sys.exit(1 if bad else 2 if min(controls) == 0 or len(done) * 10 < len(results) * 9 else 0)
def measured(sql):
    text, said, code = run(sql)
    if code: return (None, None, None) if 'statement timeout' in said else stop('a timed search failed: ' + re.sub(r"'[^']*'", "'…'", said)[:200])
    x = json.loads(text)[0]; top = x['Plan']; return x['Planning Time'] + x['Execution Time'], top['Shared Read Blocks'], top['Shared Hit Blocks'] + top['Shared Read Blocks']
if opt['do'] in ('phrases', 'gaps', 'fifty'):
    import urllib.parse as U
    GAPS = opt['do'] == 'gaps'; FIFTY = opt['do'] == 'fifty'
    if not GAPS and not sure("select to_regclass('public.z_pairs_all')")[0][0]: stop('the index of pairs is not here')
    source = open(os.path.join(HERE, 'phrase-count.py')).read(); exec(source[source.index('TOKEN = '):source.index('quoted = [')]); unquote = lambda x: re.sub(r"(?s)^'(.*)'(:[*A-D]+)?$", r'\1', x).replace("''", "'")
    rows = {str(r['n']): r for r in json.load(open(sys.argv[1]))}; S_ = []
    def sized():  # for each size the two words that stand together in about so many texts, of those the sample names
        known = ', '.join(lit(x[0]) for x in found[:int(opt.get('of', 120))]); told = sure(f"""set work_mem = '512MB'; with s as materialized (select v.kind, v.id, v.event_seq, v.search from public.search_text_versions v tablesample system ({few}) repeatable (7377) where {STANDS(CUT)}), u as materialized (select s.kind, s.id, s.event_seq, l.lexeme, l.positions from s cross join lateral unnest(s.search) l where l.lexeme in ({known}))
 select a.lexeme, b.lexeme, count(*), count(*) filter (where exists (select from unnest(a.positions) p(at), unnest(b.positions) q(at) where q.at = p.at + 3)) from u a join u b using (kind, id, event_seq) where a.lexeme <> b.lexeme group by 1, 2 having count(*) > 2
 union all select a.lexeme, a.lexeme, count(*), count(*) filter (where exists (select from unnest(a.positions) p(at), unnest(a.positions) q(at) where q.at = p.at + 3)) from u a group by 1"""); out = []; print(f'PAIRS of common words that stand together in the sample: {len(told):,}, the most in {max([int(t[2]) for t in told] or [0]) / few * 100:,.0f} texts', flush=True)
        for size_ in map(int, opt.get('sizes', '20000,60000,120000,200000').split(',')):
            off = lambda t: abs(int(t[2]) / few * 100 - size_); by = sorted(told, key=lambda t: (off(t), -int(t[3]), t[0], t[1])); near_ = ([t for t in by if int(t[3]) and off(t) <= .3 * size_] or by)[:6]; print(f'SIZE {size_:,}: {sum(off(t) <= .3 * size_ for t in told)} pairs within 30 %, {sum(bool(int(t[3])) and off(t) <= .3 * size_ for t in told)} of them three places apart in a text of the sample', flush=True); n_ = [(standing_of(t[0] if t[0] == t[1] else f'{t[0]} {t[1]}')[1], t[0], t[1]) for t in near_]; n_ = [t for t in n_ if t not in [o[1] for o in out]]
            if n_: out.append((size_, min(n_, key=lambda t: (abs(t[0] - size_), t[1], t[2]))))
        return out
    if GAPS:
        for at_, (size_, (n_, a_, b_)) in enumerate(sized()): S_.append(dict(n=f"{'ABCDEFGH'[at_]}: {n_:,} texts hold {'the one word' if a_ == b_ else 'both words'}", words=f'"{a_} the the {b_}"', kinds=None, project='', at=CUT, gaps=1, zero=None, today=None))
        r = rows.get(opt.get('alone', '24')); S_ += [dict(n='recorded ' + str(r['n']), words=r['query'], kinds=None if r['kinds'] == 'all' else r['kinds'].split(','), project=dict(U.parse_qsl(U.urlsplit(r['target']).query)).get('project', ''), at=r['as_of'], gaps=1, zero=None, today=None)] if r else []
        sure('drop function if exists z_places.zero_open_gap' + GIVES + ';\n' + hot('zero_open_gap', phrase=False)); drop += 'drop function if exists z_places.zero_open_gap' + GIVES + ';\n'
    if FIFTY:
        quoted_ = [r for r in json.load(open(sys.argv[1])) if '"' in r['query'] and r.get('as_of') and len(re.findall(r'\w+', r['query'])) < 100 and r['kinds'] != 'issue']
    for n in [] if GAPS else [str(r['n']) for r in quoted_] if FIFTY else opt.get('numbers', '111,75,43,36,35').split(','):
        r = rows[n]; x = dict(n=n, words=r['query'], kinds=None if r['kinds'] == 'all' else r['kinds'].split(','), project=dict(U.parse_qsl(U.urlsplit(r['target']).query)).get('project', ''), at=r['as_of'])
        tsq = sure(f"prepare z_q{TYPES} as {STATEMENT[:STATEMENT.index('text_versions as not materialized')].rstrip().rstrip(',')} select tsq::text from q;\nexecute z_q({lit(r['query'])}, '', 1, '', '{{}}', '', '', null, null, null);")[0][0]; got = split(tsq)
        if got is None or not all(w for w, _ in got) or not any(p for _, p in got):
            if FIFTY: continue
            stop(f'search {n} has no pairs')
        x['gaps'] = sum(not p and len(w) > 1 for w, p in got); arms = {'v.search': [], 'v.match_search': []}
        for w, p in got:
            numbers = sorted({int(sure(f'select z_places.pair_number({lit(unquote(a))}, {lit(unquote(b))})')[0][0]) for a, b in p})
            for col, out in arms.items(): one_ = f'z_places.word_pairs({col}, v.kind)'; close = f"{one_} @> '{{{','.join(map(str, numbers))}}}'::integer[]"; close = close if x['kinds'] and 'issue' not in x['kinds'] else f"({close} or {one_} @> '{{-1}}'::integer[])"; words_ = f"{lit(' & '.join(w))}::tsquery"; out.append(f"({col} @@ (select {words_}) and {close})" if p else f"({col} @@ {words_})")
        x['zero'], x['today'] = ('(' + ' or '.join(arms[c]) + ')' for c in ('v.search', 'v.match_search')); S_.append(x)
        for name, how in (('pairs', dict(near=x['zero'])), ('open', dict(near=x['zero'], phrase=False))): f = f'zero_{name}_{n}'; drop += f'drop function if exists z_places.{f}{GIVES};\n'; sure(f'drop function if exists z_places.{f}{GIVES};\n' + hot(f, **how))
    if FIFTY:
        PHRASES_ = [x['n'] for x in S_]; print(f'PHRASES: {len(quoted_)} recorded ones, {len(S_)} of them through the pairs', flush=True); old = back(24 * float(opt.get('ago', 7))); known = ', '.join(lit(x[0]) for x in found[:int(opt.get('of', 60))])
        comments = float(sure(f"set work_mem = '512MB'; set max_parallel_workers_per_gather = 8; select count(*) from public.search_text_versions v where v.kind = 'comment' and {STANDS(old)}")[0][0]); print(f'COMMENTS that stood {opt.get("ago", 7)} days before the newest text: {comments:,.0f}', flush=True)
        sets = [r[0].split(' ') for r in sure(f"set work_mem = '512MB'; select coalesce(array_to_string(array(select l.lexeme from unnest(v.search) l where l.lexeme in ({known})), ' '), '') from public.search_text_versions v tablesample system ({min(100.0, few * 4)}) repeatable (7377) where v.kind = 'comment' and {STANDS(old)}")]; sets = [frozenset(w) for w in sets]; import itertools
        for at_, one_ in enumerate(opt['any'].split(',') if opt.get('any') else []):  # common words joined by OR until about so many comments hold one of them: the words of a copy are too rare for two together
            size_ = int(one_); by_ = [w for w, _ in __import__('collections').Counter(w for v in sets for w in v if w).most_common(80)]; where = {w: {i for i, v in enumerate(sets) if w in v} for w in by_}; best = []
            for from_ in range(0, 40):
                all_ = set()
                for k_ in range(from_, min(from_ + 30, len(by_))): all_ |= where[by_[k_]]; best.append((abs(len(all_) / max(len(sets), 1) * comments - size_), from_, k_ + 1))
            exact_ = []
            for _, f_, k_ in sorted(best)[:4]: t_ = ' OR '.join(by_[f_:k_]); exact_.append((int(sure(f"select count(*) from public.search_text_versions v where v.kind = 'comment' and {STANDS(old)} and v.search @@ websearch_to_tsquery('english', {lit(t_)})")[0][0]), k_ - f_, t_))
            n_, many_, t_ = min(exact_, key=lambda t: abs(t[0] - size_))
            for k_ in (None, ['comment']): S_.append(dict(n=f"{'ABCDEFGH'[at_]}{'c' if k_ else ''}", words=t_, kinds=k_, project='', at=old, gaps=0, zero=None, today=None, plain=True, size=n_))
            print(f"PLAIN {'ABCDEFGH'[at_]}: {many_} words joined by OR, {n_:,} comments hold one of them, wanted {size_:,}{'' if abs(n_ - size_) <= .2 * size_ else ' | TOO FAR FROM THE WANTED NUMBER'}", flush=True)
        for at_, one_ in enumerate([] if opt.get('any') else opt.get('plain', '3:13700,4:23600,1:157000').split(',')):
            many_, size_ = map(int, one_.split(':')); words_ = sorted({w for v in sets for w in v if w})[:60]; best = []
            for c_ in itertools.combinations(words_, many_) if many_ < 4 else itertools.islice(itertools.combinations([w for w, _ in __import__('collections').Counter(w for v in sets for w in v if w).most_common(26)], many_), 20000):
                n_ = sum(v.issuperset(c_) for v in sets) if many_ < 3 else None; best.append((c_, n_))
            if many_ >= 3:
                where = {w: {i for i, v in enumerate(sets) if w in v} for w in words_}; best = [(c_, len(set.intersection(*(where[w] for w in c_)))) for c_, _ in best]
            best = sorted(best, key=lambda t: (abs(t[1] / max(len(sets), 1) * comments - size_), t[0]))[:6]; exact_ = [(int(sure(f"select count(*) from public.search_text_versions v where v.kind = 'comment' and {STANDS(old)} and v.search @@ to_tsquery('simple', {lit(' & '.join(c_))})")[0][0]), c_) for c_, _ in best]; n_, c_ = min(exact_, key=lambda t: abs(t[0] - size_))
            for k_ in (None, ['comment']): S_.append(dict(n=f"{'ABCDEFGH'[at_]}{'c' if k_ else ''}", words=' '.join(c_), kinds=k_, project='', at=old, gaps=0, zero=None, today=None, plain=True))
            print(f"PLAIN {'ABCDEFGH'[at_]}: {many_} words, {n_:,} comments hold them, wanted {size_:,}", flush=True)
    atexit.register(lambda: run(drop)); FORMS = ('today', 'form 0') if GAPS else ('today', "today's with the pairs", 'form 0', 'form 0 with the pairs')
    FORMS = tuple(f.replace('_', ' ') for f in opt['forms'].split(',')) if opt.get('forms') else FORMS; atexit.register(lambda: mark(False)); first_ = {}; held_ = {}; steps_ = []
    can = lambda form, x: not (x.get('plain') and 'pairs' in form)
    def made(form, x, out_):
        t, others = today(x['kinds'], x['today'] if 'pairs' in form else None) if form.startswith('today') else zero({'form 0': 'zero_hot', 'form 0 with the pairs': f"zero_pairs_{x['n']}", 'no test of the phrase': 'zero_open_gap' if GAPS else f"zero_open_{x['n']}"}[form], x['kinds']); return f"prepare z_s{TYPES} as {t.replace(MARK, x['at'])}{out_.format(others)};\n"
    plainly = lambda form: form.split(' ')[0] in ('own', 'one', 'one-marked')
    def values(x):
        if x['n'] not in first_: first_[x['n']] = json.loads(run(f"begin;\n{PRE}prepare z_s{TYPES} as {FIRST.replace(MARK, x['at'])};\n{call(x, VIEWERS['sees all'])}rollback;\n")[0])
        return first_[x['n']]
    def script(form, x, out_, how=''):  # the statements of a plain way in their order, each with how before it
        near = x['zero'] if 'pairs' in form else None; shared = next((w for w in ('shared', 'serial') if w in form), False); free = FREE if shared != 'serial' else 'set local max_parallel_workers_per_gather = 0; set local enable_seqscan = off;\n'; v = values(x); c = call(x, VIEWERS['sees all'])
        if form.startswith('one'): t, others = single(x, v, near); return f"{FREE}prepare z_s{TYPES} as {t.replace(MARK, x['at'])}{out_.format(others)};\n{how}{c}"
        if (x['n'], near is None, shared) not in held_:
            text, said, code = run(f"begin;\n{PRE}{free}{large(x, v, near, shared)};\nrollback;\n")
            if code: stop('the large reading failed: ' + re.sub(r"'[^']*'", "'…'", said)[:240])
            held_[x['n'], near is None, shared] = text.strip()
        t, others = zero('', x['kinds'], f"hot as materialized (select h.* from json_to_recordset({lit(held_[x['n'], near is None, shared])}::json) as h({HOT})),\n"); before = f"prepare z_a{TYPES} as {FIRST.replace(MARK, x['at'])};\n{how}{c.replace('z_s', 'z_a')}{free}{how}{large(x, v, near, shared)};\n{BOUND}" if how else ''
        return before + f"prepare z_s{TYPES} as {t.replace(MARK, x['at'])}{out_.format(others)};\n{how}{c}"
    def answer(form, x):
        mark(form.startswith('one-marked'))
        if plainly(form):
            text, said, code = run(f"begin transaction isolation level repeatable read, read only;\n{PRE}{script(form, x, OUT)}rollback;\n")
            if code and 'statement timeout' not in said: stop('a search failed: ' + re.sub(r"'[^']*'", "'…'", said)[:240])
            return None if code else sorted(text.splitlines())
        text, said, code = run(f"begin;\n{PRE}{made(form, x, OUT)}{call(x, VIEWERS['sees all'])}rollback;\n")
        if code and 'statement timeout' not in said: stop('a search failed: ' + re.sub(r"'[^']*'", "'…'", said)[:240])
        return None if code else sorted(text.splitlines())
    wrong = control = 0
    for x in S_:
        t = answer('today', x); others_ = {f: answer(f, x) for f in FORMS[1:] + (() if x.get('plain') else ('no test of the phrase',)) if can(f, x)}; 
        if t is None: print(f"ANSWERS {x['n']}: today's form gives none in {CAP} s"); wrong += 1; continue
        wrong += sum(others_[f] != t for f in FORMS[1:] if f in others_); control += others_.get('no test of the phrase', t) != t
        print(f"ANSWERS {x['n']}, {x['gaps']} side with a gap alone: kept texts {sum(l.startswith('kept') for l in t)}, others {sum(int(l.split(chr(9))[3]) for l in t if l.startswith('others'))} | " + ', '.join(f"{f} {'the same' if others_[f] == t else 'no answer' if others_[f] is None else 'DIFFERS'}" for f in others_), flush=True)
    print(f'CONTROL, no test of the phrase: {control} of {len(S_)} answers differ', flush=True)
    print('PLACES FOR HELPERS on this server:', ' | '.join(' '.join(r) for r in sure("select name, setting from pg_settings where name in ('max_parallel_workers', 'max_worker_processes', 'max_parallel_workers_per_gather') order by 1")), '| prices:', opt.get('free', 'nothing'), flush=True)
    evict = sure("select p.oid::regproc from pg_proc p where p.proname = 'pg_buffercache_evict_all'"); evict = evict[0][0] if evict and opt.get('cold') != 'no' else None; got = []
    def timed(form, x, how, note=True):
        if plainly(form):
            text, said, code = run(f"begin transaction isolation level repeatable read, read only;\n{PRE}{script(form, x, SHORT, 'explain (analyze, buffers, timing off, format json) ')}rollback;\n"); docs = []; at_ = 0
            if code and 'statement timeout' not in said: stop('a timed search failed: ' + re.sub(r"'[^']*'", "'…'", said)[:200])
            while not code and at_ < len(text.rstrip()): d, at_ = json.JSONDecoder().raw_decode(text, at_ + (len(text[at_:]) - len(text[at_:].lstrip()))); docs.append(d[0])
            def workers(n): a = [n.get('Workers Planned', 0), n.get('Workers Launched', 0)]; return [sum(t) for t in zip(a, *map(workers, n.get('Plans', [])))]
            one_ = dict(form=form, n=x['n'], how=how, ms=sum(d['Planning Time'] + d['Execution Time'] for d in docs) if docs else None, disk=sum(d['Plan']['Shared Read Blocks'] for d in docs), blocks=sum(d['Plan']['Shared Read Blocks'] + d['Plan']['Shared Hit Blocks'] for d in docs), steps=[round(d['Planning Time'] + d['Execution Time'], 1) for d in docs], planned=sum(workers(d['Plan'])[0] for d in docs), started=sum(workers(d['Plan'])[1] for d in docs))
            if note: got.append(one_)
            return
        ms, disk, all_ = measured(f"begin;\n{PRE}{made(form, x, SHORT)}explain (analyze, buffers, timing off, format json) {call(x, VIEWERS['sees all'])}rollback;\n")
        if note: got.append(dict(form=form, n=x['n'], how=how, ms=ms, disk=disk, blocks=all_))
    def together(form, how): T = [threading.Thread(target=timed, args=(form, x, how)) for x in S_]; [t.start() for t in T]; [t.join() for t in T]
    if GAPS:
        at = lambda v, q: sorted(v)[max(0, -(-int(len(v) * q * 1000) // 1000) - 1)]; inf = lambda v: float('inf') if v is None else v
        def same_five(form, x, how): T = [threading.Thread(target=timed, args=(form, x, how)) for _ in range(5)]; [t.start() for t in T]; [t.join() for t in T]
        for x in S_:
            for form in FORMS:
                timed(form, x, '', False); [timed(form, x, 'alone, in memory') for _ in range(3)]; [same_five(form, x, 'five at once, in memory') for _ in range(int(opt.get('rounds', 3)) if form != 'today' else 1)]
                if evict: sure(f'checkpoint; select * from {evict}()'); timed(form, x, 'alone, emptied'); sure(f'checkpoint; select * from {evict}()'); same_five(form, x, 'five at once, emptied')
                for how in ('alone, in memory', 'five at once, in memory', 'alone, emptied', 'five at once, emptied'):
                    g = [y for y in got if y['how'] == how and y['form'] == form and y['n'] == x['n']]; v = [inf(y['ms']) for y in g]
                    if g: print(f"GAP {x['n']}, {form}, {how}: middle {S.median(v):,.0f} ms, 95 of 100 within {at(v, .95):,.0f}, largest {max(v):,.0f}, over 1 s {sum(m > 1000 for m in v)} of {len(v)} | blocks from disk {S.median(y['disk'] or 0 for y in g):,.0f} of {S.median(y['blocks'] or 0 for y in g):,.0f}", flush=True)
        keep.writelines(json.dumps(y) + '\n' for y in got); keep.flush(); sys.exit(1 if wrong else 2 if not control else 0)
    if FIFTY:
        at = lambda v, q: sorted(v)[max(0, -(-int(len(v) * q * 1000) // 1000) - 1)]; inf = lambda v: CAP * 1000.0 if v is None else v; groups_ = [('phrases', [x for x in S_ if not x.get('plain')]), ('plain', [x for x in S_ if x.get('plain')])]
        def parts_(): return [int(v or 0) for v in sure("select heap_blks_read, heap_blks_hit, idx_blks_read, idx_blks_hit, coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0), coalesce(toast_blks_hit, 0) + coalesce(tidx_blks_hit, 0) from pg_statio_user_tables where relid = 'public.search_text_versions'::regclass")[0]]
        def walk_(n):
            yield n
            for c in n.get('Plans', []): yield from walk_(c)
        def planned_(form, x, how):
            if plainly(form): text, said, code = run(f"begin transaction isolation level repeatable read, read only;\n{PRE}{script(form, x, SHORT, 'explain (analyze, buffers, format json) ')}rollback;\n")
            else: text, said, code = run(f"begin;\n{PRE}{made(form, x, SHORT)}explain (analyze, buffers, format json) {call(x, VIEWERS['sees all'])}rollback;\n")
            if code: print(f"PLAN {form}, {x['n']}, {how}: no answer in time", flush=True); return
            docs = []; at_ = 0
            while at_ < len(text.rstrip()): d, at_ = json.JSONDecoder().raw_decode(text, at_ + (len(text[at_:]) - len(text[at_:].lstrip()))); docs.append(d[0])
            keep.write(json.dumps(dict(plan=form, n=x['n'], how=how, docs=docs)) + '\n'); keep.flush(); by = {}
            g_ = [f"{n['Workers Launched']} of {n['Workers Planned']} over {(n.get('Plans') or [{}])[0].get('Node Type')} {next((m['Relation Name'] for m in walk_(n) if m.get('Relation Name')), '')}{' <' + n['Subplan Name'] + '>' if n.get('Subplan Name') else ''}" for d in docs for n in walk_(d['Plan']) if 'Workers Planned' in n and 'Workers Launched' in n]
            print(f"HELPERS STAND {form}, {x['n']}: {' | '.join(g_) or 'none planned'}", flush=True)
            for d in docs:
                for n in walk_(d['Plan']):
                    name = n.get('Index Name') if n['Node Type'] == 'Bitmap Index Scan' else n.get('Relation Name') and n['Relation Name'] + (' by ' + n['Index Name'] if n.get('Index Name') else ' (rows and word lists)')
                    if not name: continue
                    own = lambda k: max(0, n.get(k, 0) - sum(c.get(k, 0) for c in n.get('Plans', []))); y = by.setdefault(name, [0, 0, 0.0, 0]); y[0] += own('Shared Read Blocks'); y[1] += own('Shared Hit Blocks'); y[2] += n['Actual Rows'] * n['Actual Loops']; y[3] += n.get('Rows Removed by Index Recheck', 0)
            print(f"PLAN {form}, {x['n']} ({x.get('size', 0):,} comments), {how}: {sum(d['Planning Time'] + d['Execution Time'] for d in docs):,.0f} ms | " + ' | '.join(f"{k}: {v[1] + v[0]:,} blocks, {v[0]:,} from disk, {v[2]:,.0f} rows" + (f", {v[3]:,} removed by a recheck" if v[3] else '') for k, v in sorted(by.items(), key=lambda t: -t[1][0] - t[1][1])[:6]), flush=True)
        if opt.get('plans'):
            for x in [x for x in S_ if x.get('plain')]:
                for form in [f for f in FORMS if can(f, x) and (f == 'today' or plainly(f))]:
                    planned_(form, x, 'in memory as it stands')
                    if evict: sure(f'checkpoint; select * from {evict}()'); planned_(form, x, 'emptied')
            if opt['plans'] == 'only': sys.exit(1 if wrong else 2 if not control else 0)
        def counters(): time.sleep(1.2); return [int(v) for v in sure("select parallel_workers_to_launch, parallel_workers_launched from pg_stat_database where datname = current_database()")[0]]
        def round_(form, some, how, empty=False, width=5):
            mark(form.startswith('one-marked')); [script(form, x, SHORT, ' ') for x in some if plainly(form)]
            a = counters(); was_ = parts_()
            for i in range(0, len(some), width):
                if empty: sure(f'checkpoint; select * from {evict}()')
                T = [threading.Thread(target=timed, args=(form, x, how)) for x in some[i:i + width]]; [t.start() for t in T]; [t.join() for t in T]
            b = counters(); now_ = parts_(); d_ = [y - x for x, y in zip(was_, now_)]; say_ = lambda k: f'{d_[k] + d_[k + 1]:,} ({100 * d_[k] / max(1, d_[k] + d_[k + 1]):.1f} % from disk)'; print(f"BLOCKS OF THE TABLE, {form}, {how}, {len(some)} searches: rows {say_(0)}, indexes {say_(2)}, word lists {say_(4)}", flush=True); return b[0] - a[0], b[1] - a[1]
        for title, some in groups_:
            forms = [f for f in FORMS if all(can(f, x) for x in some)]; helped = {}
            for form in forms: mark(form.startswith('one-marked')); [timed(form, x, '', False) for x in some]; helped[form, 'five at once, in memory'] = [round_(form, some, 'five at once, in memory') for _ in range(int(opt.get('rounds', 2)))][-1]
            if evict:
                for form in forms[::-1]: helped[form, 'five at once, emptied'] = round_(form, some, 'five at once, emptied', True)
            for form in forms if title == 'plain' else ():
                helped[form, 'alone, in memory'] = [round_(form, some, 'alone, in memory', width=1) for _ in range(int(opt.get('rounds', 2)))][-1]
                if evict: helped[form, 'alone, emptied'] = round_(form, some, 'alone, emptied', True, 1)
            names = [x['n'] for x in some]
            for how in ('five at once, in memory', 'five at once, emptied', 'alone, in memory', 'alone, emptied'):
                for form in forms:
                    g = [y for y in got if y['how'] == how and y['form'] == form and y['n'] in names]; v = [inf(y['ms']) for y in g]
                    if v: each = {n: S.median(inf(y['ms']) for y in g if y['n'] == n) for n in names}; print(f"{title.upper()} {form}, {how}: {len(v)} searches, middle {S.median(v):,.0f} ms, 95 of 100 within {at(v, .95):,.0f}, largest {max(v):,.0f} | over 600 ms {sum(m > 600 for m in each.values())}, over 1 s {sum(m > 1000 for m in each.values())} of {len(each)} | blocks from disk, middle {S.median(y['disk'] or 0 for y in g):,.0f} | helpers asked, started in the last round {helped.get((form, how))}", flush=True); w_ = [y for y in g if 'started' in y]; w_ and print(f"  HELPERS {form}, {how}: planned for a search, middle {S.median(y['planned'] for y in w_):.0f}, started {S.median(y['started'] for y in w_):.1f}; searches with none planned {sum(not y['planned'] for y in w_)}, with none started {sum(not y['started'] for y in w_)} of {len(w_)}; its steps, ms in the middle: {', '.join(f'{S.median(y['steps'][i] for y in w_ if y['ms'] is not None):,.0f}' for i in range(max(len(y['steps']) for y in w_)))}", flush=True); print(f"  EACH {form}, {how}: " + ', '.join(f'{n} {m:,.0f}' for n, m in sorted(each.items(), key=lambda t: -t[1])[:30]), flush=True)
            for how in ('five at once, in memory', 'five at once, emptied', 'alone, in memory', 'alone, emptied'):
                for form in forms if title == 'plain' else ():
                    told_ = [(x['size'], S.median(inf(y['ms']) for y in got if y['how'] == how and y['form'] == form and y['n'] == x['n'])) for x in some if x['kinds'] and any(y['how'] == how and y['form'] == form and y['n'] == x['n'] for y in got)]
                    if told_: print(f"EACH COMMENT {form}, {how}, comments alone: " + ', '.join(f'{n_:,} comments {ms_:,.0f} ms = {ms_ * 1000 / max(n_, 1):.1f} microseconds each' for n_, ms_ in told_), flush=True)
        keep.writelines(json.dumps(y) + '\n' for y in got); keep.flush(); sys.exit(1 if wrong else 2 if not control else 0)
    for form in FORMS: [timed(form, x, '', False) for x in S_]
    for k in range(int(opt.get('rounds', 3))):
        for form in FORMS if k % 2 == 0 else FORMS[::-1]: [timed(form, x, 'alone, in memory') for x in S_]; together(form, 'five at once, in memory')
    for k in range(int(opt.get('rounds', 3))) if evict else []:
        for form in FORMS[::-1] if k % 2 == 0 else FORMS: sure(f'checkpoint; select * from {evict}()'); together(form, 'five at once, emptied')
    inf = lambda v: float('inf') if v is None else v; keep.writelines(json.dumps(x) + '\n' for x in got); keep.flush()
    for how in ('alone, in memory', 'five at once, in memory', 'five at once, emptied'):
        for form in FORMS:
            g = [x for x in got if x['how'] == how and x['form'] == form]
            if g: print(f"TIME {form}, {how}: {len(g)} runs, middle {S.median(inf(x['ms']) for x in g):,.0f} ms, largest {max(inf(x['ms']) for x in g):,.0f} | each search, ms in the middle and blocks from disk of all: " + ', '.join(f"{n} {S.median(inf(x['ms']) for x in g if x['n'] == n):,.0f} ({S.median(x['disk'] or 0 for x in g if x['n'] == n):,.0f} of {S.median(x['blocks'] or 0 for x in g if x['n'] == n):,.0f})" for n in dict.fromkeys(x['n'] for x in g)), flush=True)
    def scans(): time.sleep(1.2); return int(sure("select idx_scan from pg_stat_user_indexes where indexrelname = 'z_pairs_all'")[0][0])
    used = {}
    for form in FORMS[1:]:
        for x in S_: was = scans(); timed(form, x, '', False); used.setdefault(form, []).append(f"{x['n']} {scans() - was}")
    print('SCANS of the index of pairs in one run of each search: ' + ' | '.join(f"{form}: {', '.join(u)}" for form, u in used.items()), flush=True)
    sys.exit(1 if wrong else 2 if not control else 0)
where_ = (sure("select n.nspname from pg_extension e join pg_namespace n on n.oid = e.extnamespace where extname = 'pg_buffercache'") or [['']])[0][0]
if not where_: sure('create extension pg_buffercache schema z_places'); where_ = 'z_places'
TABLES = ('search_text_versions', 'artifact_versions', 'comments', 'messages', 'asks', 'issues', 'events', 'graph_nodes')
def io(): time.sleep(1.2); return {r[0]: [int(v or 0) for v in r[1:]] for r in sure("select relname, heap_blks_read, idx_blks_read, coalesce(toast_blks_read, 0) + coalesce(tidx_blks_read, 0) from pg_statio_user_tables where schemaname = 'public' and relname in (" + ', '.join(map(lit, TABLES)) + ')')}
def helpers(): return [int(v) for v in sure("select parallel_workers_to_launch, parallel_workers_launched from pg_stat_database where datname = current_database()")[0]]
def count_(f, text): return f"begin;\n{PRE}explain (analyze, buffers, timing off, format json) select * from z_places.{f}(websearch_to_tsquery('english', {lit(text)}), '{CUT}'::timestamptz, '', {lit(json.dumps(VIEWERS['sees all']))}, {lit(ASKER)}, '{{}}', '{{}}', 100, null);\nrollback;\n"
def whole_(f, text): return f"begin;\n{PRE}prepare z_s{TYPES} as {text_of(f, SHORT, CUT)};\nexplain (analyze, buffers, timing off, format json) {call(dict(words=text), VIEWERS['sees all'])}rollback;\n"
TARGET = float(opt.get('target', 169000)); texts = [('P', word(P)), ('A1', A_(1))]; have = {n: standing_of(t) for n, t in texts}; wide_, n_ = word(P), have['P'][1]
for x in [x for x in found if x[0] != word(P)] if n_ < TARGET else []:  # the most common ones that still fit, so that few words are needed
    guess = float(x[1]) / few * 100
    if n_ + guess * .8 <= TARGET * 1.05: wide_ += ' OR ' + x[0]; n_ += guess * .8
    if n_ >= TARGET * .97: break
if wide_ != word(P): texts.append(('an OR of common words', wide_)); have['an OR of common words'] = standing_of(wide_)
for n, _ in texts: print(f"TEXTS of {n}: the word index brings {have[n][0]:,} versions, {have[n][1]:,} stand at that time, {have[n][2]:,} of them replaced issue versions whose spec is read for the rank{'' if n[0] in 'PA' else ', ' + str(wide_.count(' OR ') + 1) + ' words'}", flush=True)
at = lambda v, p: sorted(v)[max(0, -(-int(len(v) * p * 1000) // 1000) - 1)]; show = lambda v: 'over the limit' if v is None else f'{v:,.0f}'
def five(make, f, text, rounds):
    got = []
    for _ in range(rounds): T = [threading.Thread(target=lambda: got.append(measured(make(f, text)))) for _ in range(5)]; [t.start() for t in T]; [t.join() for t in T]
    if len(got) != 5 * rounds: stop('a timed search failed')
    return got
def line(what, got, before, after):
    v = [float('inf') if x[0] is None else x[0] for x in got]; m, h = S.median(v), at(v, .95); g = [x[1] or 0 for x in got]; print(f"{what}: middle {m:,.0f} ms, 95 of 100 within {h:,.0f}, largest {max(v):,.0f} | blocks from disk in the middle {S.median(g):,.0f} of {S.median(x[2] or 0 for x in got):,.0f} | helpers asked {after[0] - before[0]}, started {after[1] - before[1]} for {len(got)} searches | {'KEEPS' if m <= 450 and h <= 600 else 'MISSES'} 450 and 600 ms", flush=True); keep.write(json.dumps(dict(what=what, got=got)) + '\n'); keep.flush()
for make, title, forms in ((count_, 'COUNT ALONE', (('zero_count', 'exact'), ('zero_stopped', 'stopped at 10,001'))), (whole_, 'WHOLE', (('zero_hot', 'form 0'), ('today', "today's form")))):
    for n, text in texts:
        for f, name in forms:
            once = [measured(make(f, text)) for _ in range(4)][1:]; print(f"{title}, {name}, {n}, alone, in memory: middle {show(S.median([float('inf') if x[0] is None else x[0] for x in once]))} ms", flush=True)
            a = helpers(); got = five(make, f, text, int(opt.get('rounds', 3)) if f != 'today' else 1); time.sleep(1.2); line(f'{title}, {name}, {n}, five at once, in memory', got, a, helpers())
            if n[0] in 'PA' or f != 'today':
                sure(f'checkpoint; select {where_}.pg_buffercache_evict_all()'); a, was = helpers(), io(); got = five(make, f, text, 1); now = io(); line(f'{title}, {name}, {n}, five at once, memory just emptied', got, a, helpers())
                print('   blocks read from disk by the five, table / its indexes / outside part: ' + ', '.join(f"{t} {' / '.join(f'{b - c:,}' for b, c in zip(now[t], was[t]))}" for t in TABLES if t in now and now[t] != was[t]), flush=True)
sys.exit(0)
