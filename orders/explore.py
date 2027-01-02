"""Every order of a small set of events around the newest commit of a branch, on the real schema and statements.

usage: explore.py <dsn> <build: old|new> [name=value ...]

GitHub's side: M: the branch moves (n: a new commit, b: back to the commit before, f: a force push to another child of the
parent, d: deleted, r: made again, R: the default branch gets its other name, p and x: after that, a push to the former
default branch, and its deletion). Time passes: s 1 second, H 40 seconds, T 100 seconds.
Dispatch's side, each by this build (N) or the older one (O): D: a push event is applied, at once, late, never or twice. D+: its time is
that of the next push, or of now where none came yet, if that is at most 2 seconds later, since GitHub stamps the repository and
not the push, and sends the event in the next moment. D-: it has no time.
Q: GitHub is asked; it answers with any state that the branch had within the last minute. T: an answer with no comparison is
stored (the sweep, a gate). P: the pass: t stores the newest commit, w the window's row; the older build's pass has only w.
B: an answer that only names the default branch. Anything can come between a question and its answer, and between t and w.

The rule:
  a  a known commit is not older than the newest one that Dispatch has proof of. Proof is a push event that it applied, an answer
     that it stored, and a commit that it held as known before. An answer is at most a minute old, so it is newer than each push
     from before that minute, whether that push was applied already or comes later. No proof is a push event for which the older
     build's own statement writes nothing (one that a trigger of this build refuses is proof), and a push event from an earlier second than the question whose answer last changed the commit: that
     answer came later, so it is taken for the newer one.
  b1 the first answer asked a minute after everything else makes the newest commit known, and right.
  b2 pushes that come in order leave the commit known (pushes in other seconds, or in one second where none went back and none
     comes twice), also where one comes twice and between answers
     that are not late (both not across a push back); beside the older build only before any answer, and for a push made after the last one was handled.
  b3 after a lost push, where the last one is no force push, an answer that names the last push's commit counts at once (this
     build alone, no other push in its second, no answer before).
  b4 after pushes in order, none of them a force push, an answer that GitHub compared and found ahead counts at once (this
     build alone, no answer before, and no push that comes twice where two are of one second).
  b5 an answer that GitHub finds ahead of the known commit, asked by a pass of this build after all that Dispatch stored before, counts at
     once. Not so where Dispatch knows that the branch went back to the known commit (a push that rewrote it, or an answer that
     GitHub found behind the one before): a late answer from before that is ahead too. This build alone.
  b6 in every such case, also beside the older build, the known commit does not stay: it is the answer, or not known.
  e  a repository outside the merge window and the watch list, which no push reaches: where no answer is late, the commit is
     that of the last answer. Only this rule and b1 hold for it.
  d  a push that this build applies and that changes the newest commit of a branch owes the readiness of the pull requests into
     that branch; a write that changes the default branch owes that of all.
  z  GitHub's zero commit, which names no commit, is never stored as one by this build.
  c  after a whole pass whose answer was asked a minute after everything else, the window's row, the default branch and the
     newest commit are GitHub's.
  Three kinds of wrong ends are counted apart, and the search goes on from them with the rules a, b1, b6 and c:
  o  the older build takes a late push that begins at the known commit, whatever its time. It does so on main today. This build
     does it too where the older one took the last push, since that one keeps no time of it.
  k  a late answer wins because GitHub calls it ahead: the branch went back to an older commit, an answer with no comparison
     brought that commit, and the push back did not come yet. For Dispatch this looks the same as a new commit whose push did not come yet.
  t  a push event came with no time. It counts as of its arrival, so a late one counts as the newest, and a push from before its
     arrival as an older one. GitHub sends the time with each push.
"""
import sys, time, collections, marshal, hashlib, os, re, shutil, tempfile
from store import *
args = dict(x.split('=') for x in sys.argv[3:])
EVENTS, MOVES, SECONDS, HALF, MINUTES, OPEN, REPEATS, STAMPS = (int(args.get(k, v)) for k, v in dict(events=4, moves=3, seconds=1, half=0, minutes=1, open=1, repeats=1, stamps=0).items())
LAG, FIX = 60, sys.argv[2] in ('fix', 'refuse')
KINDS, WHO, START = args.get('kinds', 'nbf'), args.get('who', 'NO'), args.get('start', 'null'); OUTSIDE[0] = START == 'outside'
READS = args.get('reads', 'TP').split(',')[0]; SHOW = int(args.get('show', 12)); NAMES = ('main', 'trunk')
Z = '0'*40
def other(n): return 'trunk' if n == 'main' else 'main'
def start(START=START):
    old, c = (300, 2), (300, 1)
    if START == 'renamed': return dict(start('null'), S=(('main', 'c0', 300, 0, '', '', ''), ('main', 'c1', 300, 0, 'n', 'c0', 'c1'), ('trunk', 'c1', 300, 0, 'R', '', '')), dl=(0, 1, 0), got=(0, 1, 0), de=('trunk', old))
    if START == 'justlost': return dict(start('running'), now=(401, 0), tips=((None, (400, 1), 'c1', (400, 0)), None), win=('main', 'c0', None, old), exc=True)
    if START == 'lost': return dict(start('null'), tips=((None, old, 'c1', c), None), win=('main', 'c0', None, old), exc=True)
    moved = {'null': None, 'pushed': c, 'nullsha': c, 'norow': None, 'outside': None, 'running': (400, 1)}[START]
    tip = {'null': ('c1', old, None, None), 'pushed': ('c1', old, 'c1', c), 'nullsha': ('c1', old, None, c), 'norow': None, 'outside': None, 'running': ('c1', (400, 1), 'c1', (400, 0))}[START]
    return dict(now=(400, 2) if START == 'running' else (400, 0), S=(('main', 'c0', 300, 0, '', '', ''), ('main', 'c1', 400 if START == 'running' else 300, 0, 'n', 'c0', 'c1')), par=(-1, 0), dl=(0, 1), got=(0, 1), qs=(), tips=(tip, None),
                win=('main', 'c1', moved, old), de=('main', old), told=(1, -1), conf=(None, None), chg=(None, None), seen=(old, old), back=(False, False), exc=False, last=(300, 0), T=0, h=0, s=0, l=0, noans=2, order=1)
KEYS = ('now', 'S', 'par', 'dl', 'got', 'qs', 'tips', 'win', 'de', 'told', 'conf', 'chg', 'seen', 'back', 'exc', 'last', 'T', 'h', 's', 'l', 'noans', 'order')
def mapper(times):
    """Keeps the order of the times and each distance up to the lag; a longer one counts as just longer. Times a lag apart keep their order within the second."""
    at = {}; cur = before = None; ks = {}
    for e in sorted({t[0] for t in times}):
        cur = 100 if before is None else cur + min(e - before, LAG + 1); at[e] = cur; before = e
    for e, k in times:
        if k: ks.setdefault(e % LAG, set()).add(k)
    km = {(g, k): i + 1 for g, x in ks.items() for i, k in enumerate(sorted(x))}
    return lambda t: t and (at[t[0]], km[t[0] % LAG, t[1]] if t[1] else 0)
def canon(d):
    w = d['win']
    times = [d['now'], d['last'], w[3], d['de'][1], *d['seen']] + [(x[2], 0) for x in d['S']] + [t for q in d['qs'] for t in (q[3], q[6], q[8]) if t] \
        + [t for x in d['tips'] if x for t in (x[1], x[3]) if t] + [t for t in (w[2], *d['chg'], *d['conf']) if t]
    f = mapper(times); r = dict(d)
    r['now'] = f(d['now']); r['last'] = f(d['last']); r['S'] = tuple((x[0], x[1], f((x[2], 0))[0], *x[3:]) for x in d['S'])
    r['qs'] = tuple(sorted(((*q[:3], f(q[3]), q[4], q[5], f(q[6]), q[7], f(q[8]), *q[9:]) for q in d['qs']), key=repr))
    r['tips'] = tuple(x and (x[0], f(x[1]), x[2], f(x[3])) for x in d['tips']); r['win'] = (w[0], w[1], f(w[2]), f(w[3])); r['de'] = (d['de'][0], f(d['de'][1]))
    for key in ('chg', 'conf', 'seen'): r[key] = tuple(map(f, d[key]))
    return tuple(r[k] for k in KEYS)
def ancestor(par, a, b):
    a, b = int(a[1:]), int(b[1:])
    while b >= 0:
        if a == b: return True
        b = par[b]
    return False
TOP = {'x', 'p'}
def line(S): return [x for x in S if x[4] not in TOP]  # the default branch, without what happens on the former one
def compare(par, answer, known):  # what GitHub says of known against answer
    if known in ('', Z): return ''
    if answer == known: return 'identical'
    return 'ahead' if ancestor(par, answer, known) else 'behind' if ancestor(par, known, answer) else 'diverged'
def free(d):
    now, S = d['now'], d['S']; main = line(S); head = main[-1]; e, k = now
    if k > 0 or S[-1][2] == e:
        for key, label, most, span in (('s', 's', SECONDS, 1), ('h', 'H', HALF, 40), ('T', 'T', MINUTES, 100)):
            if d[key] < most: yield label, dict(d, now=(e + span, 0), **{key: d[key] + 1})
    if len(S) - (3 if START == 'renamed' else 2) < MOVES:
        unsettled = tuple((*q[:9], False, *q[10:]) for q in d['qs'])
        for m in KINDS:
            par, name, sha = d['par'], head[0], head[1]; new = f'c{len(par)}'
            if m == 'r':
                if sha: continue
                last = [x[1] for x in main if x[1]][-1]; x = (name, new, e, 0, m, Z, new); par = (*par, int(last[1:]))
            elif m in TOP:
                was = [x for x in S if x[0] == other(name)]
                if not was or not was[-1][1]: continue
                was = was[-1][1]; x = (other(name), '' if m == 'x' else new, e, 0, m, was, '' if m == 'x' else new); par = par if m == 'x' else (*par, int(was[1:]))
            elif not sha: continue
            elif m == 'n': x = (name, new, e, 0, m, sha, new); par = (*par, int(sha[1:]))
            elif m == 'f':
                if par[int(sha[1:])] < 0: continue
                x = (name, new, e, 0, m, sha, new); par = (*par, par[int(sha[1:])])
            elif m == 'b':
                if main[-2][0] != name or main[-2][1] in ('', sha): continue
                x = (name, main[-2][1], e, 0, m, sha, main[-2][1])
            elif m == 'd': x = (name, '', e, 0, m, sha, '')
            elif m == 'R': x = (other(name), sha, e, 0, m, '', '')
            yield 'M' + m, dict(d, S=(*S, x), par=par, dl=(*d['dl'], 0), got=(*d['got'], 0), qs=unsettled)
    if len(d['qs']) < OPEN:
        first = max((i for i, x in enumerate(S) if x[2] <= e - LAG and x[4] not in TOP), default=0); alone = S[first] is head and S[-1][2] <= e - LAG and d['last'][0] <= e - LAG
        for i in range(first, len(S)):
            if not S[i][1] or S[i][4] in TOP: continue
            for who in WHO:
                for r in READS:
                    if r == 'B' and (who == 'O' or 'R' not in KINDS): continue
                    prior = stored = pm = known = km = None
                    if r == 'P':
                        stored, prior, pm = d['win'][:3]; known, km = prior, pm
                        if who == 'N' and BUILD != 'old' and stored != S[i][0]:
                            t = d['tips'][NAMES.index(S[i][0])]; known, km = (t[0] or '', t[3]) if t else ('', None)
                    yield f'Q{who}{r}:{i}', dict(d, now=(e, k+1), qs=(*d['qs'], (who + r, i, 't' if who + r == 'NP' else 'w', (e, k+1), prior, stored, pm, known, km, alone, S[i] is head)))
def writes(d):
    e, k = d['now']; stmt, clock = (e, k+1), (e, k+2)
    repeats = sum(max(0, n-1) for n in d['dl'])
    for i, x in enumerate(d['S']):
        if OUTSIDE[0] or i == 0 or x[4] == 'R' or d['dl'][i] == 2 or d['dl'][i] == 1 and repeats >= REPEATS: continue
        times = [('', (x[2], 0))]
        if STAMPS and not d['l']:
            late = next((y[2] for y in d['S'][i+1:] if y[4] != 'R'), e)
            times += [('-', None)] + ([('+', (late, 0))] if x[2] < late <= x[2] + 2 else [])
        for who in WHO:
            for mark, at in times: yield f'D{who}{mark}:{i}', (who + 'D', x[0], x[5], x[6], '', x[4] != 'n', None, at, stmt, clock), ('D', who, i, mark)
    for j, q in enumerate(d['qs']):
        kind, i, step, at, prior, stored, pm, known, km, alone, _ = q; name, sha = d['S'][i][:2]
        lagging, compared, c = False, '', None
        if kind[1] == 'P':
            minute = lambda t: t is not None and t > (at[0] - LAG, at[1])
            if known and sha != known:
                c = compare(d['par'], sha, known); late = c == 'ahead' and minute(km)
                lagging = late and stored == name
                if c not in ('ahead', 'diverged'): compared = known
        t = d['tips'][NAMES.index(name)]; held = t and t[0]; ahead = kind == 'NP' and step == 't' and bool(held) and held != sha and compare(d['par'], sha, held) == 'behind'
        if kind == 'NP' and FIX:
            newest = t and (t[0] or t[2]); c = newest and newest != sha and compare(d['par'], sha, newest)
            compared = newest if c == 'behind' else 'back' if c == 'ahead' else ''
        yield f'A{kind}{step if kind == "NP" else ""}:{i}', (kind + step if kind == 'NP' else kind, name, prior or '', sha, compared, lagging, pm, at, stmt, clock), ('A', j, q, ahead)
def judge(d, n, what):
    """n: the state after the write; answers the broken parts of the rule"""
    S = n['S']; head = line(S)[-1]; b = NAMES.index(head[0]); t = n['tips'][b]; x = t[0] if t else None; bad = []
    if OUTSIDE[0]:
        q = what[2]
        if x != S[q[1]][1] and n['noans'] and q_after(d, q): bad.append('e')
        if q[9] and x != head[1]: bad.append('b1')
        return bad
    if x and max((i for i, y in enumerate(S) if y[:2] == (head[0], x)), default=-1) < n['told'][b]:
        was = d['tips'][b]
        if what[0] == 'D' and (what[1] == 'O' or was and was[2] == '') and was and was[0] == S[what[2]][5] and was[0] != x: bad.append('o')
        elif n['l'] == 2: bad.append('t')
        elif what[0] == 'A' and what[3] and any(S[i][4] == 'b' and not n['got'][i] for i in range(what[2][1] + 1, n['told'][b] + 1)): bad.append('k')
        else: bad.append('a')
    if what[0] == 'A':
        q = what[2]; whole = q[0] != 'NP' or q[2] == 'w'
        if q[9]:
            if q[0][1] != 'B' and x != head[1]: bad.append('b1')
            elif q[0][1] == 'P' and whole and (n['win'][:2] != head[:2] or n['de'][0] != head[0]): bad.append('c')
        r = NAMES.index(S[q[1]][0])
        if what[3] and d['seen'][r] < q[3]:
            now = n['tips'][r][0]
            if now == d['tips'][r][0]: bad.append('b6')
            elif WHO == 'N' and not d['exc'] and not d['back'][r] and now != S[q[1]][1]: bad.append('b5')
        if WHO == 'N' and d['noans'] == 2 and q[0][1] != 'B' and 'R' not in KINDS and not d['exc']:
            m = max((i for i, c in enumerate(n['dl']) if c)); sec = lambda i: S[i][2:4]
            if d['S'][q[1]][1] == S[m][1] and q_after(d, q) and all(sec(i) < sec(m) for i, c in enumerate(n['dl']) if c and i != m) and S[m][4] == 'n' and not x: bad.append('b3')
            if what[3] and (max(n['dl']) == 1 or len({sec(i) for i, c in enumerate(n['dl']) if c}) == sum(1 for c in n['dl'] if c)) and q_after(d, q) and n['order'] == m and all(y[4] == 'n' for y in S[1:]) and x != S[q[1]][1]: bad.append('b4')
    elif not d['exc'] and not n['l'] and (WHO == 'N' or max(n['dl']) == 1) and n['order'] and n['noans'] >= (1 if WHO == 'N' else 2) and n['order'] == max(i for i, c in enumerate(n['dl']) if c):
        m = n['order']; chain = max(n['dl']) == 1 and all(y[4] == 'n' for y in S[1:])
        if S[m][4] in 'nbf' and not ((max(n['dl']) > 1 or n['noans'] < 2) and any(y[4] == 'b' for y in S)) and (chain or len({y[2:4] for i, y in enumerate(S) if n['dl'][i]}) == sum(1 for c in n['dl'] if c)) and not x and S[m][0] == head[0] and (n['noans'] == 2 or d['tips'][b] and d['tips'][b][0]) \
                and (WHO == 'N' and n['noans'] == 2 or not d['tips'][b] or not d['tips'][b][3]
                     or (chain and d['tips'][b][2] == S[m][5] or d['tips'][b][3][0] != S[m][2] if WHO == 'N' else d['tips'][b][3][0] < S[m][2])): bad.append('b2')
    return bad
def q_after(d, q): return all(t is None or t[1] < q[3] for t in d['tips'])
LATE = [0]
def after(d, label, rows, what):
    tips, win, de, owed = rows; e, k = d['now']; n = dict(d, tips=tips, win=win, de=de, now=(e, k+2), last=(e, 0)); seen = list(d['seen']); back = list(d['back']); told = list(d['told']); conf = list(d['conf']); chg = list(d['chg']); dropped = before = False
    if what[0] == 'D':
        _, who, i, mark = what; n['l'] = {'': d['l'], '+': 1, '-': 2}[mark]; b = NAMES.index(d['S'][i][0]); dl = list(d['dl']); first = not dl[i]; dl[i] += 1; n['dl'] = tuple(dl)
        was = d['tips'][b]; older = was and tips[b] == was and chg[b] and chg[b] > d['S'][i][2:4]
        if who == 'N' or tips[b] != was: n['got'] = tuple(1 if j == i else g for j, g in enumerate(d['got']))
        if older and who == 'N': LATE[0] += 1
        elif who == 'N' or tips[b] != was or not (was and was[0] == d['S'][i][6] or was and was[0] != d['S'][i][5] and mark != '-' and was[1] > (d['S'][i][2], 0)): told[b] = max(told[b], i)
        elif not (tips[b] and tips[b][0] == d['S'][i][6]): dropped = True
        if tips[b] != was:
            seen[b] = (e, k+2); moved = tips[b] and (not was or tips[b][0] != was[0]); back[b] = (who == 'O' or d['S'][i][4] != 'n') if moved or d['S'][i][4] != 'n' else back[b]
            before = conf[b] and d['S'][i][2] <= conf[b][0] - LAG and was[0] and tips[b][0] not in (None, was[0]); conf[b] = None if not tips[b] or tips[b][0] != (was and was[0]) else conf[b]
        if tips[b] and (not was or tips[b][0] != was[0]) or chg[b] and tips[b] != was and d['S'][i][2:4] > chg[b]: chg[b] = None
        if first: n['order'] = i if d['order'] == i - 1 else 0
        n['qs'] = tuple((*q[:9], False, *q[10:]) for q in d['qs'])
    else:
        _, j, q, ahead = what; b = NAMES.index(d['S'][q[1]][0]); rest = [(*x[:9], False, *x[10:]) for i, x in enumerate(d['qs']) if i != j]
        if tips[b] and tips[b][1] == q[3]:
            seen[b] = max(seen[b], q[3])
            if not d['tips'][b] or d['tips'][b][0] != tips[b][0]: back[b] = q[0] == 'NP' and bool(d['tips'][b]) and bool(d['tips'][b][0]) and compare(d['par'], d['S'][q[1]][1], d['tips'][b][0]) == 'ahead'
            first = max((i for i, c in enumerate(d['dl']) if c and d['S'][i][2] <= q[3][0] - LAG), default=0)
            told[b] = max(told[b], min(i for i, y in enumerate(d['S']) if i >= min(first, q[1]) and y[:2] == d['S'][q[1]][:2])); conf[b] = (q[3][0], 0) if tips[b][0] == d['S'][q[1]][1] else None
            if not d['tips'][b] or d['tips'][b][0] != tips[b][0]: chg[b] = (q[3][0], 0)
        if q[0] == 'NP' and q[2] == 't': rest.append((*q[:2], 'w', *q[3:]))
        n['qs'] = tuple(rest)
    if what[0] == 'A': n['noans'] = min(d['noans'], int(what[2][10]))
    n['seen'] = tuple(seen); n['back'] = tuple(back); bad = judge(dict(d), dict(n, told=tuple(told)), what)
    if not OUTSIDE[0]:
        sha = lambda t: t and t[0]
        if what[0] == 'D' and what[1] == 'N' and sha(d['tips'][b]) != sha(tips[b]) and not {'', NAMES[b]} & set(owed) or de[0] != d['de'][0] and '' not in owed: bad.append('d')
        if what[0] == 'D' and what[1] == 'N' and (any(sha(x) == Z != sha(y) for x, y in zip(tips, d['tips'])) or win[1] == Z != d['win'][1]): bad.append('z')
    if before and not bad: bad.append('o' if what[1] == 'O' or d['tips'][b][2] == '' else 't' if n['l'] == 2 else 'a')
    if bad and set(bad) <= {'o', 'k', 't'}:
        n['exc'] = True; told[b] = max((i for i, y in enumerate(d['S']) if tips[b] and y[:2] == (NAMES[b], tips[b][0])), default=told[b]); conf[b] = None
    for b in (0, 1):
        if tips[b] and tips[b][0]: told[b] = max(told[b], min((i for i, y in enumerate(d['S']) if y[:2] == (NAMES[b], tips[b][0])), default=-1))
    n['told'] = tuple(told); n['conf'] = tuple(conf); n['chg'] = tuple(chg)
    return n, bad, dropped
CACHE = {}; RAN = 0
def run(db, todo):
    """todo: [(d, op)]; answers the rows after each op, asking PostgreSQL once for each distinct write"""
    global RAN
    keys = []; ask = {}
    for d, op in todo:
        w = d['win']; ts = [t for x in d['tips'] if x for t in (x[1], x[3]) if t] + [t for t in (w[2], w[3], d['de'][1], *op[6:]) if t]
        f = mapper(ts); inv = {f(t): t for t in ts}
        key = (tuple(x and (x[0], f(x[1]), x[2], f(x[3])) for x in d['tips']), (w[0], w[1], f(w[2]), f(w[3])), (d['de'][0], f(d['de'][1])), (*op[:6], *map(f, op[6:])))
        keys.append((key, inv))
        if key not in CACHE: ask[key] = None
    ask = list(ask)
    for i in range(0, len(ask), 20000):
        part = ask[i:i+20000]; RAN += len(part)
        for key, rows in zip(part, transitions(db, part)): CACHE[key] = rows
    for key, inv in keys:
        def g(t):
            if t is None or t in inv: return t and inv[t]
            e, k = inv[t[0] + LAG, t[1]]; return (e - LAG, k)
        tips, w, de, owed = CACHE[key]
        yield tuple(x and (x[0], g(x[1]), x[2], g(x[3])) for x in tips), (w[0], w[1], g(w[2]), g(w[3])), (de[0], g(de[1])), owed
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
    half = lambda x: any(q[0] == 'NP' and q[2] == 'w' for q in x[KEYS.index('qs')])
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
                        if not set(broken) <= {'o', 'k', 't'}: continue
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
    db.execute("create or replace function public.owe_workflow_task_readiness(p_repo text, p_number integer, p_base text) returns void language sql as $$ insert into t.owed select substr(p_repo, 3)::int, p_base $$")
    db.execute("create or replace function public.repository_base_changed() returns trigger language plpgsql as $$ begin return null; end $$")
    for g in ('check_scope_owe_window_repository', 'merge_window_notify_insert', 'merge_window_notify_update', 'merge_window_notify_delete'): db.execute(f'drop trigger if exists {g} on public.merge_window_repositories')
main()
