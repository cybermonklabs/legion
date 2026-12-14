"""Stalls of every Job on a node, grouped into episodes: a stall that starts within 5 s of the end
of the episode's last stall joins it. An episode that spans several Jobs is one the Jobs' shared
node, not any one Job's own stack, has to explain."""
import sys, glob, re, os, datetime, collections
sys.path.insert(0, '/legion/scratch/tmp/dbstall.GtrZh6')
from parse import events

def hhmm(t):
    return datetime.datetime.fromtimestamp(t / 1000, datetime.timezone.utc).strftime('%H:%M:%S')

by_node = collections.defaultdict(list)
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
        for e in ev:
            if not (t0 <= e['end'] <= t1):
                continue
            if (e['kind'] == 'req' and not e['route'].startswith('/ws/') and e['db_ms'] >= 150) or (
                    e['kind'] == 'bg' and e['took'] >= 100):
                by_node[(record, nodes[-1][-4:])].append((e['start'], e['end'], name))

for (record, node), stalls in sorted(by_node.items()):
    stalls.sort()
    episodes = []
    for s in stalls:
        if episodes and s[0] <= episodes[-1]['end'] + 5000:
            episodes[-1]['end'] = max(episodes[-1]['end'], s[1])
            episodes[-1]['jobs'][s[2]] += 1
        else:
            episodes.append(dict(start=s[0], end=s[1], jobs=collections.Counter({s[2]: 1})))
    multi = [e for e in episodes if len(e['jobs']) > 1]
    in_multi = sum(sum(e['jobs'].values()) for e in multi)
    print(f"{record} node ..{node}: stalls={len(stalls)} episodes={len(episodes)} spanning 2+ Jobs={len(multi)} holding {in_multi} stalls")
    for e in multi:
        print(f"    {hhmm(e['start'])}-{hhmm(e['end'])}  " + ', '.join(f'{k} x{v}' for k, v in e['jobs'].items()))
