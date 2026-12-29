"""listplans.py <dsn> <out.json> <name=port> ...: for the slow issue lists, how many issues changed after each past time, the longest statement of a read and its plan, and the size of every list that the matrix gave up on after 10 s. It changes nothing."""
import collections, datetime, gzip, hashlib, json, os, subprocess, sys, time, urllib.parse as u, urllib.request as r
dsn, out = sys.argv[1:3]; servers = [a.split('=') for a in sys.argv[3:]]; q = u.quote
def sql(text):
    done = subprocess.run(['psql', dsn, '-qXAt', '-F', '\t', '-v', 'ON_ERROR_STOP=1', '-c', text], capture_output=True, text=True)
    if done.returncode: sys.exit(f'PROVES NOTHING: {done.stderr[:300]}')
    return [l.split('\t') for l in done.stdout.splitlines()]
def get(port, path, more={}):
    try:
        with r.urlopen(r.Request(f'http://127.0.0.1:{port}{path}', headers={'Z-As': 'alice', **more}), timeout=600) as a: return a.status, a.read()
    except r.HTTPError as e: return e.code, e.read()
newest, oldest = (datetime.datetime.fromtimestamp(float(x), datetime.timezone.utc) for x in sql('select extract(epoch from max(created_at)), extract(epoch from min(created_at)) from public.events')[0])
stamp = lambda t: t.strftime('%Y-%m-%dT%H:%M:%S.%fZ'); cuts = [('an hour', newest - datetime.timedelta(hours=1)), ('a day', newest - datetime.timedelta(days=1)), ('the oldest of production', newest - (newest - oldest) * (2_462_568 / (74 * 86_400))), ('the end of the first quarter of the log', datetime.datetime.fromtimestamp(float(sql('select extract(epoch from created_at) from public.events order by id offset (select count(*) / 4 from public.events) limit 1')[0][0]), datetime.timezone.utc))]
for name, cut in cuts:
    row = sql(f"select count(*), count(*) filter (where updated_at > '{stamp(cut)}'), count(*) filter (where created_at <= '{stamp(cut)}'), count(*) filter (where updated_at > '{stamp(cut)}' and created_at <= '{stamp(cut)}'), count(*) filter (where priority is not null) from public.issues")[0]
    print(f'CHANGED {name}: {row[0]} issues, {row[3]} of the {row[2]} that existed then changed after it; {row[4]} have a priority', flush=True)
for line in sql(subprocess.run([sys.executable, __file__.replace('listplans', 'listcounts'), *[f"{name}='{stamp(cut)}'::timestamptz" for name, cut in cuts]], capture_output=True, text=True, check=True).stdout): print(' '.join(line), flush=True)
print('EVENTS of the parents with the most:', ', '.join(' '.join(l) for l in sql("select i.key, count(*), (select count(*) from public.issues c where c.parent_key = i.key) from public.issues i join public.events e on e.issue_key = i.key where exists (select from public.issues c where c.parent_key = i.key) group by 1 order by 2 desc limit 5")), flush=True)
held, shapes = [], {'page of 50, priority 1, every project': 'priority=1&limit=50', 'page of 50, no priority, every project': 'priority=none&limit=50', 'page of 50, every project': 'limit=50', 'no priority, page of 50, one project': 'project=' + q(sql('select project_key from public.issues group by 1 order by count(*) desc, 1 limit 1')[0][0]) + '&priority=none&limit=50', 'every issue': 'order=rank'}
if os.environ.get('PAGES_ALONE'): del shapes['every issue']
def walk(n, depth, found): found.append((n.get('Actual Total Time', 0) * n.get('Actual Loops', 1), n.get('Shared Hit Blocks', 0) + n.get('Shared Read Blocks', 0), n.get('Actual Loops'), n.get('Actual Rows'), n['Node Type'], n.get('Index Name') or n.get('Relation Name') or n.get('CTE Name') or '', depth)); [walk(c, depth + 1, found) for c in n.get('Plans', [])]
for shape, query in shapes.items():
    for name, cut in cuts:
        for server, port in servers:
            target = f'/api/v1/issues?{query}&as_of={q(stamp(cut))}'
            again = [] if shape == 'every issue' else [(get(port, '/_slow'), time.time(), get(port, target), time.time()) for _ in range(4)][1:]; took = sorted(round((b - a) * 1000) for _, a, _, b in again)
            get(port, '/_slow'); status, body = get(port, target); plan = json.loads(get(port, '/_slow' + ('?plan=1' if shape != 'every issue' and name in ('an hour', 'a day') else ''))[1])
            print(f'LIST {server} | {shape} | {name} | status {status} | {len(body)} bytes, {len(gzip.compress(body, 6))} with gzip | whole read {'/'.join(map(str, took)) or 'once'} ms, longest statement {plan["ms"]:.0f} ms{" | " + plan["error"][:160] if plan.get("error") else ""}', flush=True)
            held.append(dict(server=server, shape=shape, at=name, took=took, sha=hashlib.sha256(body).hexdigest()[:16], status=status, bytes=len(body), gzip_bytes=len(gzip.compress(body, 6)), **plan))
            if plan.get('plan'):  # how often the statement builds an issue from its events, by the part that does it
                built, todo = collections.Counter(), [(plan['plan'][0]['Plan'], '')]
                while todo:
                    n, part = todo.pop(); part = n['Subplan Name'][4:] if n.get('Subplan Name', '').startswith('CTE ') else part
                    if n.get('Relation Name') == 'events' and n['Node Type'] == 'Index Scan' and 'seq =' in n.get('Index Cond', ''): built[part] += n['Actual Loops']
                    todo += [(c, part) for c in n.get('Plans', [])]
                print(f'BUILDS {server} | {shape} | {name} | of an issue from its events: {({k or 'the page itself': v for k, v in built.items() if v})}', flush=True)
            if plan.get('plan') and shape.startswith('page of 50, priority 1'):
                found = []; walk(plan['plan'][0]['Plan'], 0, found)
                for ms, blocks, loops, rows, node, what, depth in sorted(found, key=lambda f: -f[1])[:16]: print(f'NODE {name} | depth {depth} | {node} {what} | {blocks} blocks | {ms:.0f} ms in all | {loops} loops of {rows} rows')
json.dump(held, open(out, 'w'))
if os.environ.get('ALIKE'):  # ALIKE=<server>: its answers against every other's, and its slowest page
    mine, others = {(h['shape'], h['at']): h for h in held if h['server'] == os.environ['ALIKE']}, [h for h in held if h['server'] != os.environ['ALIKE']]
    unlike = [(h['server'], h['shape'], h['at']) for h in others if (h['status'], h['sha']) != (mine[(h['shape'], h['at'])]['status'], mine[(h['shape'], h['at'])]['sha'])]; slow = sorted(((max(h['took']), *k) for k, h in mine.items()), reverse=True)
    print(f"ALIKE {os.environ['ALIKE']}: {len(others) - len(unlike)} of {len(others)} answers of the others byte for byte; unlike {unlike[:4]}; its slowest pages {slow[:3]}; above 1 s: {sum(x[0] > 1000 for x in slow)} of {len(slow)}")
