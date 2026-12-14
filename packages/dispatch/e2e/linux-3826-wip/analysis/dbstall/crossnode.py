"""Stalls of different Jobs that overlap in wall-clock time, by whether the Jobs shared a node.

A stall here is any request line (any caller, not /ws/*) with db_ms >= 150, or a Legion facts
pass that took >= 100 ms, inside the run's press phase. Each pod runs its own Postgres, so two
Jobs share nothing but the node they run on."""
import sys, glob, re, itertools, datetime, os
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]

cells = []
for record in sys.argv[1:]:
    for runner in sorted(glob.glob(f'{record}/*.runner')):
        name = os.path.basename(runner)[:-len('.runner')]
        log = f'{record}/art-{name}/out/press/server.log'
        if not os.path.exists(log):
            continue
        nodes = re.findall(r'on node (\S+)', open(runner).read())
        if not nodes:
            continue
        ev = events(log)
        press = [e for e in ev if e['kind'] == 'req' and e['ua'].startswith('inbox-open-press/')]
        t0, t1 = min(e['start'] for e in press), max(e['end'] for e in press)
        stalls = [(e['start'], e['end'], e['route'] if e['kind'] == 'req' else 'facts pass')
                  for e in ev
                  if t0 <= e['end'] <= t1 and (
                      (e['kind'] == 'req' and not e['route'].startswith('/ws/') and e['db_ms'] >= 150)
                      or (e['kind'] == 'bg' and e['took'] >= 100))]
        cells.append(dict(name=f'{record}/{name}', node=nodes[-1], t0=t0, t1=t1, stalls=stalls))

for same in (True, False):
    pairs = overl = coend = 0
    expected = 0.0
    rows = []
    for a, b in itertools.combinations(cells, 2):
        if (a['node'] == b['node']) != same:
            continue
        lo, hi = max(a['t0'], b['t0']), min(a['t1'], b['t1'])
        if hi - lo < 60000:
            continue
        pairs += 1
        sa = [s for s in a['stalls'] if lo <= s[1] <= hi]
        sb = [s for s in b['stalls'] if lo <= s[1] <= hi]
        for x in sa:
            for y in sb:
                expected += ((x[1] - x[0]) + (y[1] - y[0])) / (hi - lo)
                if x[1] < y[0] or y[1] < x[0]:
                    continue
                overl += 1
                d = y[1] - x[1]
                if abs(d) <= 10:
                    coend += 1
                rows.append(f"   {a['name']} {hhmm(x[0])}-{hhmm(x[1])} {x[2]}  |  {b['name']} {hhmm(y[0])}-{hhmm(y[1])} {y[2]}  end diff {d:+.0f} ms")
    print(f"{'same node' if same else 'different nodes'}: Job pairs running together={pairs} overlapping stall pairs={overl} "
          f"(expected by chance {expected:.2f}), of which ending within 10 ms of each other={coend}")
    for r in rows:
        print(r)
