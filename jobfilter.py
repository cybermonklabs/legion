import json, sys, collections
out = collections.defaultdict(list); took = {}; res = {}; pk = []
for line in open(sys.argv[1], errors='replace'):
    try: e = json.loads(line)
    except ValueError:
        pk.append(line.rstrip()); continue
    t = e.get('Test', ''); a = e.get('Action')
    if a in ('output', 'build-output'):
        out[t].append(e.get('Output', ''))
    elif a in ('pass', 'fail', 'skip'):
        res[t] = a; took[t] = e.get('Elapsed', 0)
top = [t for t in res if t and '/' not in t]
print('SUMMARY', sys.argv[1], collections.Counter(res[t] for t in top), 'package', res.get(''), took.get(''))
for l in pk[:60]: print('RAW', l[:400])
slow = sorted(((took[t], t) for t in top if took[t] >= 5), reverse=True)[:60]
print('SLOW', ' '.join(f'{t}={s:.0f}' for s, t in slow))
failed = [t for t in res if t and res[t] == 'fail']
unfinished = [t for t in out if t and t not in res and '/' not in t]
print('FAILED', ' '.join(sorted(t for t in failed if '/' not in t)))
print('UNFINISHED', ' '.join(unfinished[:40]))
for t in sorted(failed) + unfinished[:5]:
    text = [l for l in ''.join(out[t]).splitlines() if not l.startswith('=== ')]
    print('--', t); print('\n'.join(l[:900] for l in text[-40:]))
if res.get('') != 'pass':
    print('PACKAGE'); print(''.join(out[''])[-6000:])
