import sys, glob, datetime
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]

paths = sys.argv[1:]
for p in paths:
    ev = events(p)
    reqs = [e for e in ev if e['kind'] == 'req']
    press = [e for e in reqs if e['ua'].startswith('inbox-open-press/')]
    if not press:
        continue
    t0, t1 = min(e['start'] for e in press), max(e['end'] for e in press)
    stalls = [e for e in press if not e['route'].startswith('/ws/') and e['db_ms'] >= 150]
    print(f'=== {p}  press {hhmm(t0)}..{hhmm(t1)}  stalls={len(stalls)}')
    for s in sorted(stalls, key=lambda e: e['start']):
        print(f"STALL {hhmm(s['start'])}-{hhmm(s['end'])} {s['method']} {s['route']} el={s['elapsed']} db={s['db_ms']} calls={s['db_calls']} wait={s['db_wait']} ua={s['ua']}")
        for e in sorted(ev, key=lambda e: e['start']):
            if e is s:
                continue
            if e['end'] < s['start'] or e['start'] > s['end']:
                continue
            if e['kind'] == 'req':
                print(f"   req {hhmm(e['start'])}-{hhmm(e['end'])} {e['method']} {e['route']} el={e['elapsed']} db={e['db_ms']} calls={e['db_calls']} ua={e['ua'][:60]}")
            else:
                print(f"   {e['kind']} {hhmm(e['start'])}-{hhmm(e['end'])} {e['label']} took={e.get('took')}")
