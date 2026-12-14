import sys, datetime
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]

tot_slow = tot_in = 0
for p in sys.argv[1:]:
    ev = events(p)
    press = [e for e in ev if e['kind'] == 'req' and e['ua'].startswith('inbox-open-press/')]
    if not press:
        continue
    t0, t1 = min(e['start'] for e in press), max(e['end'] for e in press)
    # every request in the press phase whose db time is at least 150 ms, whoever made it
    slow_reqs = [e for e in ev if e['kind'] == 'req' and not e['route'].startswith('/ws/')
                 and e['db_ms'] >= 150 and t0 <= e['end'] <= t1]
    facts = [e for e in ev if e['kind'] == 'bg' and t0 <= e['end'] <= t1]
    slow_facts = [f for f in facts if f['took'] >= 100]
    inside = [f for f in slow_facts if any(not (r['end'] < f['start'] or r['start'] > f['end']) for r in slow_reqs)]
    # how much of the press phase the slow requests cover, for the base rate
    spans = sorted((r['start'], r['end']) for r in slow_reqs)
    covered, cur_s, cur_e = 0, None, None
    for s, e in spans:
        if cur_e is None or s > cur_e:
            if cur_e is not None:
                covered += cur_e - cur_s
            cur_s, cur_e = s, e
        else:
            cur_e = max(cur_e, e)
    if cur_e is not None:
        covered += cur_e - cur_s
    tot_slow += len(slow_facts)
    tot_in += len(inside)
    print(f"{p.split('/out')[0]:45} passes={len(facts):5} slow(>=100ms)={len(slow_facts):3} overlapping a slow request={len(inside):3}  slow requests={len(slow_reqs):3} cover {covered / (t1 - t0) * 100:.2f}% of the press phase"
          + ('  took=' + ','.join(str(round(f['took'])) for f in slow_facts) if slow_facts else ''))
print('total slow facts passes', tot_slow, 'of which overlapping a slow request', tot_in)
