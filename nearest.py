"""nearest.py <rows> <out.jsonl> <port> [numbers]: for each search by meaning, asked once by itself, whether form D reads every full vector of a kind after the copies, and how many of all the nearest copies pass where all are compared. Numbers alone: it keeps no text of a plan."""
import collections, datetime, json, os, re, subprocess, sys, urllib.request as r
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__))); import rt
rows = json.load(open(sys.argv[1])); out, port = sys.argv[2], int(sys.argv[3]); only = set(sys.argv[4].split(',')) if len(sys.argv) > 4 else None
def get(path):
    try:
        with r.urlopen(f'http://127.0.0.1:{port}{path}', timeout=900) as a: return a.status, a.read().decode()
    except r.HTTPError as e: return e.code, e.read().decode()
DB = os.environ['DISPATCH_TEST_DATABASE_URL'].rsplit('/', 1)[0] + '/' + json.loads(get('/_database')[1])
def psql(q):
    got = subprocess.run(['psql', DB, '-XAtq', '-v', 'ON_ERROR_STOP=1', '-c', q], capture_output=True, text=True)
    if got.returncode: sys.exit('PROVES NOTHING: the database does not say what is asked of it')
    return got.stdout.strip()
NOW = datetime.datetime.fromisoformat(psql("select to_char(max(created_at) at time zone 'utc', 'YYYY-MM-DD\"T\"HH24:MI:SS') || '+00:00' from public.events")); FILLED = {k: v == 't' for k, v in (l.split('|') for l in psql("select k, public.meaning_vectors_kind_filled(k) from unnest(array['ask_part', 'issue', 'message_block', 'ask', 'message']) k").split('\n'))}
CALL = re.compile(r"search_texts_(copied|nearest)\('(\w+)'")
def under(p):
    """All calls of the two functions below a node."""
    found = [(m.group(1), m.group(2), p) for m in [CALL.search(p.get('Function Call', ''))] if m]
    for x in p.get('Plans', []): found += under(x)
    return found
def tested(p, above=()):
    if re.fullmatch(r'tested(_\d+)?', p.get('Alias') or '') and p['Node Type'] == 'Subquery Scan':
        for a in (p, *above):
            calls = under(a)
            if any(c[0] == 'copied' for c in calls): yield p, calls; break
        else: yield p, []
        return
    for x in p.get('Plans', []): yield from tested(x, (p, *above))
def read(plans):
    found = {}
    for node, calls in (x for plan in plans for x in tested(plan[0]['Plan'])):
        kinds = {c[1] for c in calls}
        if len(kinds) != 1: raise ValueError(f'a comparison of {len(kinds)} kinds')
        by = collections.defaultdict(lambda: [0, 0, 0.0])
        for what, _, p in calls: n = p['Actual Loops']; by[what][0] += n; by[what][1] += round(p['Actual Rows'] * n); by[what][2] += p['Actual Total Time'] * n
        found[kinds.pop()] = dict(passed=round(node['Actual Rows'] * node['Actual Loops']), looked=round((node['Actual Rows'] + node.get('Rows Removed by Filter', 0)) * node['Actual Loops']), ms=round(node['Actual Total Time'] * node['Actual Loops'], 1), copies=by['copied'][1], copies_ms=round(by['copied'][2], 1), begun=by['nearest'][0], full=by['nearest'][1], full_ms=round(by['nearest'][2], 1))
    return dict(ms=round(sum(plan[0]['Execution Time'] for plan in plans)), statements=len(plans), kinds=found)
bad, held = [], []
with open(out, 'w') as keep:
    for x in rows:
        if x['mode'] != 'meaning' or 'keywords_only' in x['target'] or only and str(x['n']) not in only: continue
        get('/_hold?name=earlier'); got = rt.search(port, x, 0, wait=120); state, text = get('/_nearest')
        try: plans = json.loads(text) if state == 200 else None; one = dict(n=x['n'], status=got['status'], age=(NOW - datetime.datetime.fromisoformat(x['as_of'].replace('Z', '+00:00'))).total_seconds() / 86400, project=x.get('project'), asis=read(plans['as it is']), all=read(plans['all the copies'])) if plans else None
        except Exception as e: one = None; text = f'{type(e).__name__} {e}'[:90] if isinstance(e, ValueError) else type(e).__name__
        if not one and not bad and state != 200: print('NEAREST, the settings before the first that failed:', json.dumps(json.loads(get('/_before')[1]))[:900], flush=True)
        if not one: code = re.search(r'SQLSTATE \w{5}', text) or re.search(r'no search by meaning is held', text); part = re.search(r'^(as it is|all the copies)', text); arg = re.search(r'parameter \$\d+', text); said = ' '.join(m.group(0) for m in (part, arg) if m); bad.append(x['n']); print(f"NEAREST {x['n']}: FAILED, the search {got['status']}, the plans {state} {code.group(0) if code else text[:60] if state == 200 else ''} {said}", flush=True); continue
        held.append(one); keep.write(json.dumps(one) + '\n'); keep.flush()
at = lambda v, q: sorted(v)[max(0, -(-int(q * len(v) * 1000) // 1000) - 1)] if v else 0
AGES = (('up to a day', 0, 1), ('a week', 1, 7), ('a month', 7, 31), ('older', 31, 1e9))
for kind in sorted({k for o in held for k in o['asis']['kinds']}):
    for what, a, b in AGES:
        some = [(o['asis']['kinds'][kind], o['all']['kinds'][kind]) for o in held if kind in o['asis']['kinds'] and a <= max(0, o['age']) < b or kind in o['asis']['kinds'] and a == 0 and o['age'] < 0]; begun = [(x, y) for x, y in some if x['begun']]; rest = [x for x, _ in some if not x['begun']]
        need = 100 if kind == 'issue' else 1000
        if some: print(f"NEAREST {kind}, {what}: every full vector is read in {len(begun)} of {len(some)} searches; in {sum(y['passed'] >= need for _, y in begun)} of them enough of all the copies pass, passed there {sorted(y['passed'] for _, y in begun)[:30]} | ms of the kind: with the full read middle {at([x['ms'] for x, _ in begun], .5)} largest {max([x['ms'] for x, _ in begun], default=0)}, without it {at([x['ms'] for x in rest], .5)} and {max([x['ms'] for x in rest], default=0)}; all copies compared, in those with the full read: middle {at([y['ms'] for _, y in begun], .5)} largest {max([y['ms'] for _, y in begun], default=0)}")
print('NEAREST', len(held), 'searches read, of them with both statements', sum(o['asis']['statements'] == 2 for o in held), ', that failed themselves', [o['n'] for o in held if o['status'] != 200], ',', len(bad), 'not:', bad[:20], '| filled kinds', FILLED); sys.exit(2 if bad else 0)
