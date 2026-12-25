"""Read one downloaded h-v-api-audit attempt and print the facts the finding-5 control compares.

Usage: analyze.py <attempt folder>, holding results.json, events-*.jsonl, artifacts/nats-*.log and
output/machine-*/stderr-*.
"""
import collections
import glob
import json
import os
import re
import sys

folder = sys.argv[1]
r = json.load(open(os.path.join(folder, 'results.json')))
print('status', r.get('status'), 'load_offered', r.get('load_offered'))
for f in r.get('failures') or []:
    print('failure', f.get('kind'), (f.get('detail') or '')[:300])
print('phases')
for p in r.get('phases') or []:
    print(' ', p.get('name'), 'step', p.get('step'), 'scale', (p.get('profile') or {}).get('scale'), 'prepared',
          p.get('prepared_at'), 'clock', p.get('started_at'), 'ended', p.get('ended_at'),
          'sessions', {k: v for k, v in (p.get('sessions') or {}).items() if k in ('started', 'carried', 'dropped')})

rows = []
for path in sorted(glob.glob(os.path.join(folder, 'events-*.jsonl'))):
    for line in open(path):
        o = json.loads(line)
        if o.get('kind') == 'consumers':
            rows.append(o)
rows.sort(key=lambda o: o['at'])
durations = [o['value'].get('duration_ms') or 0 for o in rows]
print('consumer samples', len(rows), 'sources', dict(collections.Counter(o['value'].get('source') for o in rows)))
if durations:
    ordered = sorted(durations)
    print('sample ms: min %.0f p50 %.0f max %.0f' % (ordered[0], ordered[len(ordered) // 2], ordered[-1]))
def jsz_sizes(o):
    return {read['server']: sum((page.get('object') or {}).get('bytes') or 0 for page in read.get('pages') or [])
            for read in o['value']['jsz_reads']}

for o in rows:
    v = o['value']
    names = collections.Counter(q.get('name', '').split(' ')[0] for q in v.get('requests') or [])
    sizes = jsz_sizes(o) if v.get('jsz_reads') else {}
    print('  %s %s %6.0f ms jsz_bytes %s requests %s error %s' % (
        o['at'][11:19], v.get('source'), v.get('duration_ms') or 0, sizes or '-', dict(names) or '-',
        (v.get('error') or '')[:140]))


print('/jsz bytes per server: last sample, and last answered sample, of each step')
start = ''
for p in r.get('phases') or []:
    end = p.get('ended_at') or ''
    step = [o for o in rows if o['value'].get('jsz_reads') and start < o['at'] <= end]
    start = end
    if not step:
        print('  step', p.get('step'), 'no /jsz sample')
        continue
    answered = [o for o in step if all(jsz_sizes(o).values())]
    print('  step', p.get('step'), 'scale', (p.get('profile') or {}).get('scale'), 'last', step[-1]['at'][11:19],
          jsz_sizes(step[-1]), 'last answered', answered[-1]['at'][11:19] if answered else None,
          jsz_sizes(answered[-1]) if answered else None)

kinds = [('missed_gather', 'Did not receive all consumer info'), ('no_quorum', 'has NO quorum'),
         ('leader', 'new consumer leader'), ('slow_sub', 'took too long'), ('stepdown', 'higher term'),
         ('slow_consumer', 'Slow Consumer')]
print('servers, lines per minute')
for path in sorted(glob.glob(os.path.join(folder, 'artifacts', 'nats-*.log'))):
    per = collections.defaultdict(collections.Counter)
    for line in open(path, errors='replace'):
        m = re.search(r'\d{4}/\d\d/\d\d (\d\d:\d\d):\d\d', line)
        if not m:
            continue
        for name, text in kinds:
            if text in line:
                per[m[1]][name] += 1
    print(' ', os.path.basename(path))
    for minute in sorted(per):
        print('    %s %s' % (minute, dict(per[minute])))

print('listeners, lines per minute')
for d in sorted(glob.glob(os.path.join(folder, 'output', 'machine-*'))):
    per = collections.defaultdict(collections.Counter)
    for path in glob.glob(os.path.join(d, 'stderr-*')):
        for line in open(path, errors='replace'):
            if not line.startswith('{'):
                continue
            try:
                o = json.loads(line)
            except ValueError:
                continue
            minute = (o.get('time') or '')[11:16]
            if o.get('event') == 'envoy.jetstream_api_error':
                per[minute]['%s_%s' % (o.get('code'), o.get('family'))] += 1
            if o.get('reason') == 'deferral_cap':
                per[minute]['deferral_cap'] += 1
            if o.get('msg') == 'listener registration accepted':
                per[minute]['registrations'] += 1
    print(' ', os.path.basename(d))
    for minute in sorted(per):
        print('    %s %s' % (minute, dict(per[minute])))
