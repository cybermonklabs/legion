import sys, glob, random, collections, datetime
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

random.seed(1)

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]

def category(e):
    if e['kind'] == 'req':
        ua = e['ua']
        cls = 'press' if ua.startswith('inbox-open-press/') else ('node' if ua == 'node' else 'other:' + ua[:20])
        return f"req {cls} {e['method']} {e['route']}"
    if e['kind'] == 'bg':
        return 'bg legion-facts pass'
    return 'log ' + e['label']

def overlaps(e, a, b):
    return not (e['end'] < a or e['start'] > b)

obs = collections.Counter()
exp = collections.Counter()
coend = collections.Counter()
stall_rows = []
nstalls = 0
for p in sys.argv[1:]:
    ev = events(p)
    press = [e for e in ev if e['kind'] == 'req' and e['ua'].startswith('inbox-open-press/')]
    if not press:
        continue
    t0, t1 = min(e['start'] for e in press), max(e['end'] for e in press)
    stalls = [e for e in press if not e['route'].startswith('/ws/') and e['db_ms'] >= 150]
    others = [e for e in ev if t0 - 60000 <= e['end'] and e['start'] <= t1 + 60000]
    others.sort(key=lambda e: e['start'])
    starts = [e['start'] for e in others]
    import bisect
    maxlen = max((e['end'] - e['start']) for e in others)
    def cats_in(a, b, skip):
        lo = bisect.bisect_left(starts, a - maxlen)
        hi = bisect.bisect_right(starts, b)
        out = set()
        for e in others[lo:hi]:
            if e is skip or not overlaps(e, a, b):
                continue
            out.add(category(e))
        return out
    for s in stalls:
        nstalls += 1
        d = s['end'] - s['start']
        for c in cats_in(s['start'], s['end'], s):
            obs[c] += 1
        draws = 400
        acc = collections.Counter()
        for _ in range(draws):
            a = random.uniform(t0, t1 - d)
            for c in cats_in(a, a + d, None):
                acc[c] += 1
        for c, n in acc.items():
            exp[c] += n / draws
        for e in others:
            if e is s:
                continue
            if abs(e['end'] - s['end']) <= 50 and e['start'] < s['end']:
                coend[category(e)] += 1
                stall_rows.append((p, hhmm(s['start']), s['route'], s['db_ms'], category(e), round(e['end'] - s['end']), e.get('took') or e.get('elapsed')))

print(f'stalls={nstalls}')
print(f"{'observed':>8} {'expected':>8}  partner category")
for c in sorted(set(obs) | {c for c, v in exp.items() if v >= 0.5}, key=lambda c: -(obs[c] - exp[c])):
    if obs[c] == 0 and exp[c] < 0.5:
        continue
    print(f'{obs[c]:>8} {exp[c]:>8.2f}  {c}')
print('\nco-ending (|end difference| <= 50 ms):')
for c, n in coend.most_common():
    print(f'{n:>4}  {c}')
for r in stall_rows:
    print('   ', *r)
