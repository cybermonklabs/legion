"""Every order of a small set of events around the newest commit of a branch, on the real schema and statements.

usage: explore.py <dsn> <build: old|new> [name=value ...]

GitHub's side: M: the branch moves (n: a new commit, b: back to the commit before, f: a force push to another child of the
parent, d: deleted, r: made again, R: the default branch gets its other name). s: the next second begins. T: a minute passes.
Dispatch's side, each by this build (N) or the older one (O): D: a push event is applied, at once, late, never or twice.
Q: GitHub is asked; it answers with any state that the branch had within the last minute. T: an answer with no comparison is
stored (the sweep, a gate). P: the pass: t stores the newest commit, w the window's row; the older build's pass has only w.
B: an answer that only names the default branch. Anything can come between a question and its answer, and between t and w.

The rule:
  a  a known commit is not older than the newest one that Dispatch has proof of. Proof is a push event that it applied, an answer
     that it stored because GitHub compared it and found it ahead, and a commit that it held as known before. No proof is an
     answer that nobody compared, a push event for which the older build writes nothing, and a push event from an earlier second
     than the question whose answer last changed the commit: that answer came later, so it is taken for the newer one.
  b1 the first answer asked a minute after everything else makes the newest commit known, and right.
  b2 pushes that come in order leave the commit known (pushes in other seconds), also where one comes twice and between answers
     that are not late (both not across a push back); beside the older build only before any answer, and for a push made after the last one was handled.
  b3 after a lost push, where the last one is no force push, an answer that names the last push's commit counts at once (this
     build alone, no other push in its second, no answer before).
  b4 after pushes in order, none of them a force push, an answer that GitHub compared and found ahead counts at once (this
     build alone, no answer before).
  e  a repository outside the merge window and the watch list, which no push reaches: where no answer is late, the commit is
     that of the last answer. Only this rule and b1 hold for it.
  c  after a whole pass whose answer was asked a minute after everything else, the window's row, the default branch and the
     newest commit are GitHub's.
  Two kinds of wrong ends are counted apart:
  o  the older build takes a late push that begins at the known commit, whatever its time. It does so on main today. This build
     does it too where the older one took the last push, since that one keeps no time of it.
  k  a late answer wins because GitHub calls it ahead: the branch went back to an older commit, and the push back did not come
     yet, or only the older build got it.
"""
import sys, time, collections, marshal, hashlib, os, re, shutil, tempfile
from store import *
args = dict(x.split('=') for x in sys.argv[3:])
EVENTS, MOVES, SECONDS, MINUTES, OPEN, REPEATS = (int(args.get(k, v)) for k, v in dict(events=4, moves=3, seconds=1, minutes=1, open=1, repeats=1).items())
KINDS, WHO, START = args.get('kinds', 'nbf'), args.get('who', 'NO'), args.get('start', 'null'); OUTSIDE[0] = START == 'outside'
READS = args.get('reads', 'TP').split(',')[0]; SHOW = int(args.get('show', 12)); NAMES = ('main', 'trunk')
Z = '0'*40
def other(n): return 'trunk' if n == 'main' else 'main'
def start():
    old, c = (0, 0, 2), (0, 0, 1)
    moved = {'null': None, 'pushed': c, 'nullsha': c, 'norow': None, 'outside': None, 'running': (1, 0, 1)}[START]
    tip = {'null': ('c1', old, None, None), 'pushed': ('c1', old, 'c1', c), 'nullsha': ('c1', old, None, c), 'norow': None, 'outside': None, 'running': ('c1', (1, 0, 1), 'c1', (1, 0, 0))}[START]
    first = (1, 0) if START == 'running' else (0, 0)
    return dict(now=(1, 0, 2) if START == 'running' else (1, 0, 0), S=(('main', 'c0', 0, 0, '', '', ''), ('main', 'c1', *first, 'n', 'c0', 'c1')), par=(-1, 0), dl=(0, 1), qs=(), tips=(tip, None),
                win=('main', 'c1', moved, old), de=('main', old), told=(1, -1), last=0, T=0, s=0, noans=2, order=1)
KEYS = ('now', 'S', 'par', 'dl', 'qs', 'tips', 'win', 'de', 'told', 'last', 'T', 's', 'noans', 'order')
def mapper(times, extra=()):
    es = sorted({t[0] for t in times if t[0] >= 0} | set(extra)); em = {e: i for i, e in enumerate(es)}
    ss = collections.defaultdict(set); ks = collections.defaultdict(set)
    for e, s, k in times: ss[e].add(s); ks[e, s].add(k)
    sm = {(e, s): i for e, x in ss.items() for i, s in enumerate(sorted(x))}
    km = {(*es_, k): i + 1 for es_, x in ks.items() for i, k in enumerate(sorted(x - {0}))}
    def f(t):
        if t is None or t[0] < 0: return t
        return (em[t[0]], sm[t[0], t[1]], km[t] if t[2] else 0)
    return f, em
def canon(d):
    times = [d['now']] + [(x[2], x[3], 0) for x in d['S']] + [t for q in d['qs'] for t in (q[3], q[6], q[8]) if t] \
        + [t for x in d['tips'] if x for t in (x[1], x[3]) if t] + [t for t in (d['win'][2], d['win'][3], d['de'][1]) if t]
    f, em = mapper(times, (d['last'],)); r = dict(d)
    r['now'] = f(d['now']); r['S'] = tuple((x[0], x[1], *f((x[2], x[3], 0))[:2], *x[4:]) for x in d['S'])
    r['qs'] = tuple(sorted(((*q[:3], f(q[3]), q[4], q[5], f(q[6]), q[7], f(q[8]), *q[9:]) for q in d['qs']), key=repr))
    r['tips'] = tuple(x and (x[0], f(x[1]), x[2], f(x[3])) for x in d['tips']); w = d['win']; r['win'] = (w[0], w[1], f(w[2]), f(w[3])); r['de'] = (d['de'][0], f(d['de'][1]))
    r['last'] = em[d['last']]; return tuple(r[k] for k in KEYS)
def ancestor(par, a, b):
    a, b = int(a[1:]), int(b[1:])
    while b >= 0:
        if a == b: return True
        b = par[b]
    return False
def compare(par, answer, known):  # what GitHub says of known against answer
    if answer == known: return 'identical'
    return 'ahead' if ancestor(par, answer, known) else 'behind' if ancestor(par, known, answer) else 'diverged'
def free(d):
    now, S = d['now'], d['S']; head = S[-1]; e, s, k = now
    busy = k > 0 or (head[2], head[3]) == (e, s)
    if d['s'] < SECONDS and busy: yield 's', dict(d, now=(e, s+1, 0), s=d['s']+1)
    if d['T'] < MINUTES and (busy or s > 0): yield 'T', dict(d, now=(e+1, 0, 0), T=d['T']+1)
    if len(S) - 2 < MOVES:
        unsettled = tuple((*q[:9], False, *q[10:]) for q in d['qs'])
        for m in KINDS:
            par, name, sha = d['par'], head[0], head[1]; new = f'c{len(par)}'
            if m == 'r':
                if sha: continue
                last = [x[1] for x in S if x[1]][-1]; x = (name, new, e, s, m, Z, new); par = (*par, int(last[1:]))
            elif not sha: continue
            elif m == 'n': x = (name, new, e, s, m, sha, new); par = (*par, int(sha[1:]))
            elif m == 'f':
                if par[int(sha[1:])] < 0: continue
                x = (name, new, e, s, m, sha, new); par = (*par, par[int(sha[1:])])
            elif m == 'b':
                if S[-2][0] != name or S[-2][1] in ('', sha): continue
                x = (name, S[-2][1], e, s, m, sha, S[-2][1])
            elif m == 'd': x = (name, '', e, s, m, sha, '')
            elif m == 'R': x = (other(name), sha, e, s, m, '', '')
            yield 'M' + m, dict(d, S=(*S, x), par=par, dl=(*d['dl'], 0), qs=unsettled)
    if len(d['qs']) < OPEN:
        first = max((i for i, x in enumerate(S) if x[2] < e), default=0); alone = first == len(S) - 1 and d['last'] < e
        for i in range(first, len(S)):
            if not S[i][1]: continue
            for who in WHO:
                for r in READS:
                    if r == 'B' and (who == 'O' or 'R' not in KINDS): continue
                    prior = stored = pm = known = km = None
                    if r == 'P':
                        stored, prior, pm = d['win'][:3]; known, km = prior, pm
                        if who == 'N' and BUILD != 'old' and stored != S[i][0]:
                            t = d['tips'][NAMES.index(S[i][0])]; known, km = (t[0] or '', t[3]) if t else ('', None)
                    yield f'Q{who}{r}:{i}', dict(d, now=(e, s, k+1), qs=(*d['qs'], (who + r, i, 't' if who + r == 'NP' else 'w', (e, s, k+1), prior, stored, pm, known, km, alone, i == len(S) - 1)))
def writes(d):
    e, s, k = d['now']; stmt, clock = (e, s, k+1), (e, s, k+2)
    repeats = sum(max(0, n-1) for n in d['dl'])
    for i, x in enumerate(d['S']):
        if OUTSIDE[0] or i == 0 or x[4] == 'R' or d['dl'][i] == 2 or d['dl'][i] == 1 and repeats >= REPEATS: continue
        for who in WHO: yield f'D{who}:{i}', (who + 'D', x[0], x[5], x[6], '', x[4] != 'n', None, (x[2], x[3], 0), stmt, clock), ('D', who, i)
    for j, q in enumerate(d['qs']):
        kind, i, step, at, prior, stored, pm, known, km, alone, _ = q; name, sha = d['S'][i][:2]
        lagging, compared, c = False, '', None
        if kind[1] == 'P':
            minute = lambda t: t is not None and t[0] >= at[0]
            if known and sha != known:
                c = compare(d['par'], sha, known); late = c == 'ahead' and minute(km)
                lagging = late and stored == name
                if c not in ('ahead', 'diverged'): compared = known
                elif c == 'ahead' and BUILD == 'fix': compared = 'back'
        yield f'A{kind}{step if kind == "NP" else ""}:{i}', (kind + step if kind == 'NP' else kind, name, prior or '', sha, compared, lagging, pm, at, stmt, clock), ('A', j, q, c == 'behind' and compared not in ('', 'back'))
def judge(d, n, what):
    """n: the state after the write; answers the broken parts of the rule"""
    S = n['S']; head = S[-1]; b = NAMES.index(head[0]); t = n['tips'][b]; x = t[0] if t else None; bad = []
    if OUTSIDE[0]:
        q = what[2]
        if x != S[q[1]][1] and n['noans'] and q_after(d, q): bad.append('e')
        if q[9] and x != head[1]: bad.append('b1')
        return bad
    if x and max((i for i, y in enumerate(S) if y[:2] == (head[0], x)), default=-1) < n['told'][b]:
        was = d['tips'][b]
        if what[0] == 'D' and (what[1] == 'O' or was and was[2] == '') and was and was[0] == S[what[2]][5] and was[0] != x: bad.append('o')
        elif what[0] == 'A' and what[3] and any(S[i][4] == 'b' and (not n['dl'][i] or was[2] == '') for i in range(what[2][1] + 1, n['told'][b] + 1)): bad.append('k')
        else: bad.append('a')
    if what[0] == 'A':
        q = what[2]; whole = q[0] != 'NP' or q[2] == 'w'
        if q[9]:
            if q[0][1] != 'B' and x != head[1]: bad.append('b1')
            elif q[0][1] == 'P' and whole and (n['win'][:2] != head[:2] or n['de'][0] != head[0]): bad.append('c')
        if WHO == 'N' and d['noans'] == 2 and q[0][1] != 'B' and 'R' not in KINDS:
            m = max((i for i, c in enumerate(n['dl']) if c)); sec = lambda i: S[i][2:4]
            if d['S'][q[1]][1] == S[m][1] and q_after(d, q) and all(sec(i) < sec(m) for i, c in enumerate(n['dl']) if c and i != m) and S[m][4] == 'n' and not x: bad.append('b3')
            if what[3] and q_after(d, q) and n['order'] == m and all(y[4] == 'n' for y in S[1:]) and x != S[q[1]][1]: bad.append('b4')
    elif (WHO == 'N' or max(n['dl']) == 1) and n['order'] and n['noans'] >= (1 if WHO == 'N' else 2) and n['order'] == max(i for i, c in enumerate(n['dl']) if c):
        m = n['order']
        if S[m][4] in 'nbf' and not ((max(n['dl']) > 1 or n['noans'] < 2) and any(y[4] == 'b' for y in S)) and len({y[2:4] for i, y in enumerate(S) if n['dl'][i]}) == sum(1 for c in n['dl'] if c) and not x and S[m][0] == head[0] \
                and (WHO == 'N' and n['noans'] == 2 or not d['tips'][b] or not d['tips'][b][3]
                     or (d['tips'][b][3][:2] != S[m][2:4] if WHO == 'N' else d['tips'][b][3][:2] < S[m][2:4])): bad.append('b2')
    return bad
def q_after(d, q): return all(t is None or t[1] < q[3] for t in d['tips'])
LATE = [0]
def after(d, label, rows, what):
    tips, win, de = rows; e, s, k = d['now']; n = dict(d, tips=tips, win=win, de=de, now=(e, s, k+2), last=e); told = list(d['told']); dropped = False
    if what[0] == 'D':
        _, who, i = what; b = NAMES.index(d['S'][i][0]); dl = list(d['dl']); first = not dl[i]; dl[i] += 1; n['dl'] = tuple(dl)
        was = d['tips'][b]; older = was and tips[b] == was and was[3] and was[3][2] > 0 and was[3][:2] > d['S'][i][2:4]
        if older and who == 'N': LATE[0] += 1
        elif who == 'N' or tips[b] != was: told[b] = max(told[b], i)
        elif not (tips[b] and tips[b][0] == d['S'][i][6]): dropped = True
        if first: n['order'] = i if d['order'] == i - 1 else 0
        n['qs'] = tuple((*q[:9], False, *q[10:]) for q in d['qs'])
    else:
        _, j, q, ahead = what; b = NAMES.index(d['S'][q[1]][0]); rest = [(*x[:9], False, *x[10:]) for i, x in enumerate(d['qs']) if i != j]
        if ahead and tips[b] and tips[b][0] == d['S'][q[1]][1]: told[b] = max(told[b], q[1])
        if q[0] == 'NP' and q[2] == 't': rest.append((*q[:2], 'w', *q[3:]))
        n['qs'] = tuple(rest)
    if what[0] == 'A': n['noans'] = min(d['noans'], int(what[2][10]))
    bad = judge(dict(d), dict(n, told=tuple(told)), what)
    for b in (0, 1):
        if tips[b] and tips[b][0]: told[b] = max(told[b], min((i for i, y in enumerate(d['S']) if y[:2] == (NAMES[b], tips[b][0])), default=-1))
    n['told'] = tuple(told)
    return n, bad, dropped
CACHE = {}; RAN = 0
def run(db, todo):
    """todo: [(d, op)]; answers the rows after each op, asking PostgreSQL once for each distinct write"""
    global RAN
    keys = []; ask = {}
    for d, op in todo:
        ts = [t for x in d['tips'] if x for t in (x[1], x[3]) if t] + [t for t in (d['win'][2], d['win'][3], d['de'][1], *op[6:]) if t]
        f, _ = mapper(ts); inv = {f(t): t for t in ts}; w = d['win']
        key = (tuple(x and (x[0], f(x[1]), x[2], f(x[3])) for x in d['tips']), (w[0], w[1], f(w[2]), f(w[3])), (d['de'][0], f(d['de'][1])), (*op[:6], *map(f, op[6:])))
        keys.append((key, inv))
        if key not in CACHE: ask[key] = None
    ask = list(ask)
    for i in range(0, len(ask), 20000):
        part = ask[i:i+20000]; RAN += len(part)
        for key, rows in zip(part, transitions(db, part)): CACHE[key] = rows
    for key, inv in keys:
        g = lambda t: t if t is None or t[0] < 0 else inv[t]; tips, w, de = CACHE[key]
        yield tuple(x and (x[0], g(x[1]), x[2], g(x[3])) for x in tips), (w[0], w[1], g(w[2]), g(w[3])), (de[0], g(de[1]))
def main():
    """Equal states merge by a hash of 16 bytes. What waits for its writes and where each state came from stand in files."""
    global BUILD
    db = connect(sys.argv[1]); BUILD = sys.argv[2]; setup(db, args.get('source', BUILD)); db.execute('set synchronous_commit = off; set jit = off'); quiet(db)
    tmp = tempfile.mkdtemp(prefix='orders-', dir=os.environ['TMPDIR']); began = time.time(); total = drops = count = 0
    seen = set(); bad = collections.defaultdict(list); N = lambda y: int.from_bytes(hashlib.blake2b(marshal.dumps(y, 2), digest_size=8).digest(), 'little') >> 1
    class Out:
        """a file of blocks, each a list of states"""
        def __init__(s, path, size=5000): s.f = open(path, 'wb'); s.part = []; s.size = size
        def put(s, x):
            s.part.append(x)
            if len(s.part) >= s.size: s.flush()
        def flush(s):
            if s.part: b = marshal.dumps(s.part, 2); s.f.write(len(b).to_bytes(8, 'little') + b); s.part = []
        def close(s): s.flush(); s.f.close()
        def __enter__(s): return s
        def __exit__(s, *_): s.close()
    def read(path, backward=False):
        with open(path, 'rb') as f:
            at = []; o = 0
            while head := f.read(8): n = int.from_bytes(head, 'little'); at.append((o + 8, n)); o += 8 + n; f.seek(o)
            for o, n in (reversed(at) if backward else at): f.seek(o); yield marshal.loads(f.read(n))
    origin = Out(tmp + '/origin', 50000)
    def add(y, x, label):
        nonlocal count
        h = N(y)
        if h in seen: return 0
        seen.add(h); count += 1; origin.put((h, x, label)); return h
    half = lambda x: any(q[0] == 'NP' and q[2] == 'w' for q in x[4])
    def grow(batch, out):
        """each state of the batch and all that it reaches without a write"""
        stack = [(x, N(x)) for x in batch]
        for x in batch: out.put(x)
        while stack:
            x, h = stack.pop()
            for label, n in free(dict(zip(KEYS, x))):
                y = canon(n); g = add(y, h, label)
                if g: stack.append((y, g)); out.put(y)
    s0 = canon(start()); add(s0, 0, ''); nxt = tmp + '/next-0'
    with Out(nxt) as f: f.put(s0)
    for depth in range(EVENTS + 1):
        here, nxt = nxt, f'{tmp}/next-{depth+1}'; after_ = Out(nxt); rounds = 0
        while os.path.getsize(here):
            whole = f'{tmp}/whole-{depth}-{rounds}'; same = f'{tmp}/same-{depth}-{rounds}'; rounds += 1
            with Out(whole, 20000) as out:
                for part in read(here): grow(part, out)
            os.unlink(here)
            with Out(same) as again:
                for part in read(whole):
                    if depth == EVENTS: part = [x for x in part if half(x)]  # the window's half of a pass costs no event
                    todo = [(x, d, label, op, what) for x in part for d in (dict(zip(KEYS, x)),) for label, op, what in writes(d) if depth < EVENTS or label.startswith('ANPw')]
                    for (x, d, label, op, what), rows in zip(todo, run(db, [(t[1], t[3]) for t in todo])):
                        total += 1; n, broken, dropped = after(d, label, rows, what); drops += dropped
                        for r in broken: bad[r].append((N(x), label, repr(n['tips'])))
                        if broken: continue
                        y = canon(n)
                        if add(y, N(x), label): (again if label.startswith('ANPw') else after_).put(y)
            os.unlink(whole); here = same
        os.unlink(here); after_.close()
        print(f'{depth} writes: {count} states, {total} writes judged, {RAN} on PostgreSQL, {time.time()-began:.0f} s, broken: { {r: len(v) for r, v in sorted(bad.items())} }, pushes that the older build drops: {drops}, older than an answer: {LATE[0]}', flush=True)
    origin.close(); want = {t[0] for v in bad.values() for t in v}; came = {}
    # a state's origin stands before it in the file, so one walk from the end finds every chain
    def chains():
        for part in read(tmp + '/origin', True):
            for h, x, label in reversed(part):
                if h in want: came[h] = (x, label); want.add(x)
    if want: chains()
    def trace(h):
        out = []
        while came[h][1]: h, label = came[h]; out.append(label)
        return out[::-1]
    for r, v in sorted(bad.items()):
        kinds = collections.OrderedDict()
        for h, label, tips in v:
            path = trace(h) + [label]; sig = ' '.join(re.sub(r':\d+', '', p) for p in path if p[0] in 'DA'); had = kinds.get(sig)
            if had is None or len(path) < len(had[0]): kinds[sig] = (path, tips, (had[2] if had else 0) + 1)
            else: kinds[sig] = (*had[:2], had[2] + 1)
        print(f'rule {r}: {len(v)} broken ends of {len(kinds)} kinds')
        for sig, (path, tips, n) in sorted(kinds.items(), key=lambda z: (len(z[0].split()), len(z[1][0])))[:SHOW]: print(f'  {n:6} {" ".join(path):70} {tips}')
    shutil.rmtree(tmp)
def quiet(db):
    """These only tell issues and pages of a change; the tables of issues are empty here."""
    db.execute("create or replace function public.owe_workflow_task_readiness(p_repo text, p_number integer, p_base text) returns void language sql as $$ select $$")
    db.execute("create or replace function public.repository_base_changed() returns trigger language plpgsql as $$ begin return null; end $$")
    for g in ('check_scope_owe_window_repository', 'merge_window_notify_insert', 'merge_window_notify_update', 'merge_window_notify_delete'): db.execute(f'drop trigger if exists {g} on public.merge_window_repositories')
main()
