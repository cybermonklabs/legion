"""matrix.py <dsn> <out.jsonl> <name=port> ...: one typical and the worst-size request of every route and read shape that production
read at a past time without a search (past-time-reads.tsv), and every kind of issue list, at a recent and at the oldest past time."""
import datetime, json, os, subprocess, sys, urllib.parse as u, urllib.request as r
DEADLINE = 10; SPAN = 74 * 86_400; OLDEST = 2_462_568
dsn, dry = sys.argv[1], '--facts' in sys.argv
def sql(text):
    done = subprocess.run(['psql', dsn, '-v', 'ON_ERROR_STOP=1', '-At', '-F', '\t', '-c', text], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:300]} in {text[:120]}')
    return [line.split('\t') for line in done.stdout.splitlines()]
def held(*sizes): return {size: values for size, values in picked(*sizes).items() if values}
def picked(sizes, *more):
    """The item of median size, then the largest, of the rows (columns..., size) of a query; each further query adds its largest."""
    n = len((sql(f'select * from ({sizes}) s limit 1') or [[]])[0]) - 1; chosen = {}
    if n > 0:
        cols = ', '.join(f'c{index}' for index in range(1, n + 1))
        named = f"with s({cols}, size) as ({sizes})"
        chosen['typical'] = sql(f"{named} select {cols} from (select *, row_number() over (order by size, {cols}) as place, count(*) over () as places from s) p where place = (places + 1) / 2")[0]
        chosen['worst'] = sql(f"{named} select {cols} from s order by size desc, {cols} limit 1")[0]
    for index, one in enumerate(more, 2):
        n = len((sql(f'select * from ({one}) s limit 1') or [[]])[0]) - 1
        chosen[f'worst {index}'] = None if n <= 0 else sql(f'select * from ({one}) s order by {n + 1} desc, 1 limit 1')[0][:n]
    return chosen
newest_, oldest_ = sql("select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from events")[0]; OLD = f"to_timestamp({float(newest_ or 0) - (float(newest_ or 0) - float(oldest_ or 0)) * (OLDEST / SPAN)})"  # each item is older than the oldest past time, so every read finds it
q = lambda v: u.quote(v, safe='')
latest = "(select octet_length(v.markdown) from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1)"
old_docs = f"a.kind = 'doc' and a.created_at <= {OLD}"; docs = f"{old_docs} and a.project_key is distinct from 'PADDOC'"; added = f"{old_docs} and a.project_key = 'PADDOC'"  # the typical and the largest document are the generator's, which have asks and blocks; the largest of those that documents.sql adds, which have a text alone, is one more of the worst
ADDED = 'and t.id not in (select id from corpus.added)' if sql("select to_regclass('corpus.added') is not null")[0][0] == 't' else ''  # the comments that plant5.py adds are on issues that no read here opens, and they do not move what is typical
by_issue = lambda table, more='': f"select t.issue_key, count(*) from {table} t join issues o on o.key = t.issue_key and o.created_at <= {OLD} where t.created_at <= {OLD} {more} group by 1"
text_of = [f"select a.id::text, coalesce({latest}, 0) from artifacts a where {docs}", f"select a.id::text, count(*) from artifacts a join asks k on a.id in (k.artifact_id, k.block_artifact_id) where {docs} group by 1"]; blocks = picked(*text_of); text = picked(*text_of, f"select a.id::text, coalesce({latest}, 0) from artifacts a where {added}")  # the letters of an added text are exchanged, its markup too, so the server refuses its blocks with 409 (DOC_NEWER_CONTENT: it cannot read an element of the document): with blocks=true the generator's documents alone are read
issues = picked(by_issue('events'), by_issue('comments', ADDED), by_issue('artifacts'), f"select c.parent_key, count(*) from issues c join issues o on o.key = c.parent_key and o.created_at <= {OLD} where c.created_at <= {OLD} group by 1", by_issue('asks'))
of_issue = picked(f"select a.issue_key, a.slug, coalesce({latest}, 0) from artifacts a where {docs} and a.issue_key is not null", f"select a.issue_key, a.slug, count(*) from artifacts a join asks k on a.id in (k.artifact_id, k.block_artifact_id) where {docs} and a.issue_key is not null group by 1, 2")
session = f"select session_id, count(*) from (select session_id from comment_deliveries where created_at <= {OLD} union all select session_id from message_deliveries where created_at <= {OLD}) d where session_id is not null and session_id <> '' group by 1"
comment = picked(f"select c.id::text, length(c.body) from comments c where c.deleted_at is null and c.created_at <= {OLD} {ADDED.replace('t.id', 'c.id')}", f"select c.reply_to::text, count(*) from comments c join comments o on o.id = c.reply_to and o.created_at <= {OLD} and o.deleted_at is null group by 1")
checked = picked(f"select a.issue_key, a.slug, {latest} from artifacts a where a.role = 'verification' and {docs}")
inbox = picked(f"""select coalesce(a.asked_of, i.assignee, p.default_assignee), count(*) from asks a left join issues i on i.key = a.issue_key left join artifacts d on d.id = a.artifact_id join projects p on p.key = coalesce(i.project_key, d.project_key)
    where a.state = 'open' and a.created_at <= {OLD} group by 1""", f"select asked_of, count(*) from asks where asked_of = 'fixture-inbox-2@example.test' and created_at <= {OLD} group by 1")
ROUTES = [
    ('/api/v1/issues/{key}/events', 'as_of=set', issues, lambda k: f'/api/v1/issues/{q(k)}/events'),
    ('/api/v1/issues/{key}', 'as_of=set;referenced_by_count=none', issues, lambda k: f'/api/v1/issues/{q(k)}?referenced_by_count=none'),
    ('/api/v1/issues/{key}', 'as_of=set', issues, lambda k: f'/api/v1/issues/{q(k)}'),
    ('/api/v1/comments/{id}', 'as_of=set', comment, lambda i: f'/api/v1/comments/{i}'),
    ('/api/v1/issues/{key}/comments', 'as_of=set', picked(by_issue('comments', ADDED)), lambda k: f'/api/v1/issues/{q(k)}/comments'),
    ('/api/v1/asks/{id}', 'as_of=set', picked(f"select id::text, length(question) + length(options::text) from asks where created_at <= {OLD}", f"select c.ask_id::text, count(*) from comments c join asks o on o.id = c.ask_id and o.created_at <= {OLD} group by 1"), lambda i: f'/api/v1/asks/{i}'),
    ('/api/v1/artifacts/{id}/text', 'as_of=set', text, lambda i: f'/api/v1/artifacts/{i}/text'),
    ('/api/v1/artifacts/{id}/text', 'as_of=set;blocks=true', blocks, lambda i: f'/api/v1/artifacts/{i}/text?blocks=true'),
    ('/api/v1/artifacts/{id}/versions/{number}', 'as_of=set', picked(f"select v.artifact_id::text, v.number::text, octet_length(v.markdown) from artifact_versions v join artifacts a on a.id = v.artifact_id where {docs} and v.created_at <= {OLD} and v.markdown is not null", f"select v.artifact_id::text, v.number::text, octet_length(v.markdown) from artifact_versions v join artifacts a on a.id = v.artifact_id where {added} and v.markdown is not null"), lambda i, n: f'/api/v1/artifacts/{i}/versions/{n}'),
    ('/api/v1/asks/open', 'as_of=set', picked(f"select i.project_key, count(*) from asks k join issues i on i.key = k.issue_key where k.created_at <= {OLD} group by 1"), lambda p: f'/api/v1/asks/open?project={q(p)}'),
    ('/api/v1/issues/{key}/results', 'as_of=set', picked(by_issue('check_results')), lambda k: f'/api/v1/issues/{q(k)}/results'),
    ('/api/v1/issues/{key}/artifacts/{slug}/blocks', 'as_of=set', checked, lambda k, s: f'/api/v1/issues/{q(k)}/artifacts/{q(s)}/blocks'),
    ('/api/v1/issues/{key}/artifacts/{slug}', 'as_of=set', of_issue, lambda k, s: f'/api/v1/issues/{q(k)}/artifacts/{q(s)}'),
    ('/api/v1/issues/{key}/asks', 'as_of=set', picked(by_issue('asks')), lambda k: f'/api/v1/issues/{q(k)}/asks'),
    ('/api/v1/agents/{session_id}/answers', 'as_of=set', picked(session), lambda s: f'/api/v1/agents/{q(s)}/answers'),
    ('/api/v1/issues/{key}/messages/{id}', 'as_of=set', picked(f"select m.issue_key, m.id::text, length(m.body) from messages m where m.issue_key is not null and m.deleted_at is null and m.created_at <= {OLD}", f"select m.issue_key, m.id::text, count(*) from messages m join messages n on n.in_reply_to = m.id where m.issue_key is not null and m.created_at <= {OLD} group by 1, 2"), lambda k, i: f'/api/v1/issues/{q(k)}/messages/{i}'),
    ('/api/v1/issues/{key}/artifacts', 'as_of=set;include_deleted=true', picked(by_issue('artifacts')), lambda k: f'/api/v1/issues/{q(k)}/artifacts?include_deleted=true'),
    ('/api/v1/issues/{key}/artifacts', 'as_of=set;versions=latest', picked(by_issue('artifacts')), lambda k: f'/api/v1/issues/{q(k)}/artifacts?versions=latest'),
    ('/api/v1/projects/{key}/artifacts/{slug}', 'as_of=set', picked(f"select a.project_key, a.slug, coalesce({latest}, 0) from artifacts a where {docs} and a.issue_key is null and a.project_key is not null and a.session_id is null", f"select a.project_key, a.slug, coalesce({latest}, 0) from artifacts a where {added}"), lambda p, s: f'/api/v1/projects/{q(p)}/artifacts/{q(s)}'),
    ('/api/v1/artifacts/{id}/comments', 'as_of=set', picked(f"select c.artifact_id::text, count(*) from comments c join artifacts a on a.id = c.artifact_id and {docs} where c.created_at <= {OLD} group by 1"), lambda i: f'/api/v1/artifacts/{i}/comments'),
    ('/api/v1/artifacts/{id}/asks', 'as_of=set', picked(f"select k.artifact_id::text, count(*) from asks k join artifacts a on a.id = k.artifact_id and {docs} where k.created_at <= {OLD} group by 1"), lambda i: f'/api/v1/artifacts/{i}/asks'),
    ('/api/v1/issues/resolve', 'as_of=set', issues, lambda k: f'/api/v1/issues/resolve?ref={q(k)}'),
    ('/api/v2/me/inbox', 'as_of=set', inbox, lambda who: '/api/v2/me/inbox'),
]
project, newest, oldest, early, label = (sql("""select (select project_key from issues group by 1 order by count(*) desc, 1 limit 1), to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"+00:00"'),
    to_char(min(created_at) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"+00:00"'), to_char((select created_at from events order by id offset (select count(*) / 4 from events) limit 1) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"+00:00"'),
    (select l from issues i, unnest(i.labels) l group by 1 order by count(*) desc, 1 limit 1) from events""") or [['', '', '', '', '']])[0]
children = held("select parent_key, count(*) from issues where parent_key is not null group by 1")
if dry:
    print('picks', picked("select * from (values ('a', 3), ('b', 9), ('c', 5), ('d', 4)) v", "select * from (values ('x', 1), ('y', 2)) v"), picked("select * from (values ('k', 's1', 3), ('k', 's2', 9), ('l', 's3', 5)) v"))
    for route, shape, chosen, target in ROUTES: print(route, shape, {k: v and target(*v) for k, v in chosen.items()})
    print(project, newest, oldest, early, label, children)
    there = {(route, shape, size) for route, shape, chosen, _ in ROUTES for size, values in chosen.items() if values} | {('/api/v1/issues', shape, 'worst') for shape in (('open, one label', 'one label, every project') if label else ()) + (('children, the most', 'children, a usual number') if children else ())}
    need = {tuple(l.rstrip('\n').split('\t'))[:3] for l in open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'CASES'))}; need = {n for n in need if n[0] != '/api/v1/issues' or 'label' in n[1] or 'children' in n[1]}
    later = {('/api/v1/artifacts/{id}/text', 'as_of=set', 'worst 3'), ('/api/v1/artifacts/{id}/versions/{number}', 'as_of=set', 'worst 2'), ('/api/v1/projects/{key}/artifacts/{slug}', 'as_of=set', 'worst 2')}  # the largest added documents, which the load brings and counts
    none = sorted(need - later - there); print(f'FACTS {len(need - later) - len(none)} of {len(need - later)} fixtures of the matrix stand' + ''.join('\nFACTS NONE ' + ' | '.join(n) for n in none)); sys.exit(1 if none or len(need) < 70 else 0)
out, servers, counts, written = open(sys.argv[2], 'w'), [a.split('=') for a in sys.argv[3:]], {}, 0
out.write(json.dumps(dict(kind='about', **dict(w.split('=', 1) for w in os.environ.get('ABOUT', '').split()))) + '\n')
newest, oldest, early = (datetime.datetime.fromisoformat(t) for t in (newest, oldest, early)); stamp = lambda t: t.strftime('%Y-%m-%dT%H:%M:%S.%fZ')
CUTS = [('an hour', newest - datetime.timedelta(hours=1)), ('the oldest of production', newest - (newest - oldest) * (OLDEST / SPAN))]
LIST_CUTS = CUTS[:1] + [('a day', newest - datetime.timedelta(days=1))] + CUTS[1:] + [('a quarter of the log', early)]
SHARES = [float(s) for s in os.environ.get('LIST_SHARES', '').split(',') if s]  # past times of the lists by the share of the issues that changed since, for a database whose issues change faster than production's
if SHARES:
    LIST_CUTS = []
    for share in SHARES:
        low, high = oldest, newest
        for _ in range(40):
            mid = low + (high - low) / 2; then, changed = map(int, sql(f"select count(*), count(*) filter (where updated_at > '{stamp(mid)}') from public.issues where created_at <= '{stamp(mid)}'")[0])
            if then and changed / then > share: low = mid
            else: high = mid
        then, changed = map(int, sql(f"select count(*), count(*) filter (where updated_at > '{stamp(high)}') from public.issues where created_at <= '{stamp(high)}'")[0]); LIST_CUTS.append((f'{share:.0%} changed', high)); print(f'CUT {share:.0%}: {stamp(high)}, {(newest - high).total_seconds():.0f} s back, {changed} of {then} issues changed since', flush=True)
    ROUTES = []
def get(port, path, who='alice', timeout=900, more={}):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': who, **more}), timeout=timeout) as a: return a.status, a.read()
    except r.HTTPError as e: return e.code, e.read()
    except TimeoutError: return 'closed', b''
    except OSError as e:
        if isinstance(getattr(e, 'reason', None), TimeoutError): return 'closed', b''
        sys.exit(f'PROVES NOTHING: the connection to port {port} broke at {path}, which is no slow read: {e!r}')
def send(name, port, target, who, limit, more={}):
    """One request and the time in the server's own line of it. A request that was cut off has its line only once the server has ended it, and the next request waits for that, so no read takes the line of another."""
    if name not in counts: counts[name] = json.loads(get(port, '/_count')[1])['count']
    status, body = get(port, target, who, limit, more)
    for _ in range(60):
        state, line = get(port, f'/_elapsed?after={counts[name]}', timeout=30)
        if state == 200: break
    else: sys.exit(f'PROVES NOTHING: the server {name} wrote no line of {target} within two minutes')
    seen = json.loads(line); counts[name] += 1
    if seen['count'] != counts[name]: sys.exit(f'PROVES NOTHING: the server {name} wrote {seen["count"] - counts[name] + 1} lines for {target}, so a time could be that of another read')
    return seen['elapsed'], status, body
def ask(name, port, target, who, limit):
    ms, status, body = send(name, port, target, who, limit); return (DEADLINE * 1000 if status == 'closed' else ms), status, len(body)
slowest, unlike, WARM = {}, [], 600
def measure(kind, route, shape, size, at, cut, target, who='alice'):
    global written
    target += ('&' if '?' in target else '?') + 'as_of=' + q(stamp(cut)); line = []
    huge, sizes = False, {}
    for name, port in sorted(servers, key=lambda s: s[0] == 'main') if kind == 'list' else servers:
        if kind == 'list' and name == 'main' and not huge and not SHARES: continue  # main reads the lists that their size leaves out, for the guard against a slower largest list, and no other
        warm = ask(name, port, target, who, WARM); reads = [ask(name, port, target, who, DEADLINE) for _ in range(3)]  # the first fills the memory and never counts, however long it takes
        ms = sorted(x[0] for x in reads); status = sorted({str(x[1]) for x in reads}); size_of = reads[-1][2]
        packed = len(send(name, port, target, who, DEADLINE, {'Z-Encoding': 'gzip'})[2])
        if kind == 'list' and name != 'main':
            if status != ['200'] or not packed:  # its time stands as failed; its size is measured by a read of its own that no time counts
                _, state, plain = send(name, port, target, who, WARM); size_of = len(plain) if state == 200 else 0; packed = len(send(name, port, target, who, WARM, {'Z-Encoding': 'gzip'})[2]) if size_of else 0
            huge = size_of > 77_496 and packed > 77_496
        out.write(json.dumps(dict(kind=kind, gzip_bytes=packed, route=route, shape=shape, size=size, at=at, server=name, ms=ms, status=status, bytes=size_of, target=target, who=who, warm=[warm[0], str(warm[1])])) + '\n'); out.flush(); written += 1
        if status == ['200']: sizes[name] = size_of
        line.append(f"{name} {'/'.join(f'{m}' for m in ms)} ms{'' if status == ['200'] else f' STATUS {status}'}")
        key = (name, route, shape if kind == 'route' else 'every kind of list', 'typical' if size == 'typical' else 'worst'); slowest[key] = max(slowest.get(key, (0,)), (ms[-1], at, shape, size, size_of))
    if len(set(sizes.values())) > 1: unlike.append(route); print(f"MATRIX SIZES DIFFER {route} | {shape} | {size} | {at}: {', '.join(f'{n} {b:,} bytes' for n, b in sizes.items())}", flush=True)
    print(f"MATRIX {route} | {shape} | {size} | {at} | {size_of} bytes, {packed} with gzip | " + ' | '.join(line), flush=True)
for route, shape, chosen, target in ROUTES:
    if 'typical' not in chosen: print(f'MATRIX {route} | {shape} | NONE in this database')
    for size, values in chosen.items():
        if not values: print(f'MATRIX {route} | {shape} | {size} | NONE in this database'); continue
        for at, cut in CUTS: measure('route', route, shape, size, at, cut, target(*values), values[0] if route == '/api/v2/me/inbox' else 'alice')
P = 'project=' + q(project)
for at, cut in LIST_CUTS:
    day = q(stamp(cut - datetime.timedelta(days=1)))
    kinds = {'page of 50': P + '&limit=50', 'page of 250': P + '&limit=250', 'page of 50, every project': 'limit=50', 'page of 250, every project': 'limit=250', 'page of 50 far down': P + '&limit=50&offset=5000', 'page of 50 by rank': P + '&limit=50&order=rank',
        'open': P + '&open=true', 'open, page of 50': P + '&open=true&limit=50', 'open, every project': 'open=true', 'in progress': P + '&status=in_progress', 'one status, page of 50': P + '&status=done&limit=50', 'priority 1': P + '&priority=1', 'priority 1, every project': 'priority=1',
        'page of 50, priority 1, every project': 'priority=1&limit=50', 'page of 50, no priority, every project': 'priority=none&limit=50', 'page of 50, priority 1': P + '&priority=1&limit=50',
        'no priority, page of 50': P + '&priority=none&limit=50', 'priority 0 or 1, open': P + '&priority=0&priority=1&open=true', 'changed in a day': P + '&updated_since=' + day, 'changed in a day, page of 50, every project': 'limit=50&updated_since=' + day, 'closed in a day': P + '&closed_since=' + day,
        'closed in a day, every project': 'closed_since=' + day, 'closed before a day': P + '&closed_before=' + day + '&limit=50', 'advances nothing, at work': P + '&advances=none&status=in_progress&status=testing&status=needs_review&status=retro', 'advances something, own': P + '&advances=any&own=true&status=backlog&status=icebox',
        'backlog with its moves': P + '&status=backlog&moved=true', 'backlog with its moves, page of 50': P + '&status=backlog&moved=true&limit=50', 'the whole project': P, 'every issue': 'order=rank'}
    if label: kinds.update({'open, one label': P + '&open=true&label=' + q(label), 'one label, every project': 'label=' + q(label)})
    if children: kinds.update({'children, the most': 'parent=' + q(children['worst'][0]), 'children, a usual number': 'parent=' + q(children['typical'][0])})
    for shape, query in kinds.items(): measure('list', '/api/v1/issues', shape, 'typical' if shape == 'page of 50' else 'worst', at, cut, '/api/v1/issues?' + query)
out.write(json.dumps(dict(kind='end', rows=written)) + '\n'); out.close()  # the verdict takes no file that lacks this line
for (name, route, shape, size), one in sorted(slowest.items()): print(f'MATRIX SLOWEST {name} {route} | {shape} | {size}: {one[0]} ms, {one[4]} bytes, {one[2]}, {one[3]}, {one[1]} back')
print(f'MATRIX SIZES: {len(unlike)} cases have two answers of unlike size, on {sorted(set(unlike)) or "no route"}. It is information and decides nothing')
