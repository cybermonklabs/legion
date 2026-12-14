"""One row per press stall (a request of the press's own browser, not /ws/*, with db_ms >= 150):
what of its own Job overlapped it, and which stall of another Job on the same node did."""
import sys, glob, re, os, datetime
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]

def short(route):
    return route.replace('/api/v1/', '').replace('/auth/', '')

jobs = []
for record in sys.argv[1:]:
    for runner in sorted(glob.glob(f'{record}/*.runner')):
        name = os.path.basename(runner)[:-len('.runner')]
        log = f'{record}/art-{name}/out/press/server.log'
        nodes = re.findall(r'on node (\S+)', open(runner).read())
        if not os.path.exists(log) or not nodes:
            continue
        ev = events(log)
        press = [e for e in ev if e['kind'] == 'req' and e['ua'].startswith('inbox-open-press/')]
        t0, t1 = min(e['start'] for e in press), max(e['end'] for e in press)
        slow = [e for e in ev if t0 <= e['end'] <= t1 and (
            (e['kind'] == 'req' and not e['route'].startswith('/ws/') and e['db_ms'] >= 150)
            or (e['kind'] == 'bg' and e['took'] >= 100))]
        jobs.append(dict(record=record, name=name, node=nodes[-1][-4:], ev=ev, press=press, slow=slow))

print('| record/cell (node) | stall (UTC) | route | db ms/calls | own Job: fast requests overlapping | own Job: other slow DB work | facts passes (took ms) | harness writes | another Job on the node, overlapping (end difference) |')
print('| --- | --- | --- | --- | --- | --- | --- | --- | --- |')
for job in jobs:
    stalls = [e for e in job['press'] if not e['route'].startswith('/ws/') and e['db_ms'] >= 150]
    for s in sorted(stalls, key=lambda e: e['start']):
        fast = slowown = 0
        own_slow, facts, node = [], [], 0
        for e in job['ev']:
            if e is s or e['end'] < s['start'] or e['start'] > s['end']:
                continue
            if e['kind'] == 'req':
                if e['ua'] == 'node':
                    node += 1
                elif e['db_ms'] >= 150 or (e['route'].startswith('/ws/') and e['db_ms'] >= 100):
                    own_slow.append(f"{short(e['route'])} {e['db_ms']}")
                else:
                    fast += 1
            elif e['kind'] == 'bg':
                facts.append(str(round(e['took'])))
        others = []
        for other in jobs:
            if other is job or other['node'] != job['node'] or other['record'] != job['record']:
                continue
            for o in other['slow']:
                if o['end'] < s['start'] or o['start'] > s['end']:
                    continue
                what = short(o['route']) if o['kind'] == 'req' else 'facts pass'
                others.append(f"{other['name']} {what} ({o['end'] - s['end']:+.0f} ms)")
        print(f"| {job['record']}/{job['name']} (..{job['node']}) | {hhmm(s['start'])}-{hhmm(s['end'])[6:]} | {s['method']} {short(s['route'])} | "
              f"{s['db_ms']}/{s['db_calls']} | {fast} | {', '.join(own_slow) or '-'} | {', '.join(facts) or '-'} | {node} | {', '.join(others) or '-'} |")
