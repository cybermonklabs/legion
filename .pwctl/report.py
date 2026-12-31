import re
import sys

# report.py <log> [expected regex]: each test's verdict, the test-file lines before each failure, and expected names missing.
log = sys.argv[1]
expected = []
if len(sys.argv) > 2 and sys.argv[2] and sys.argv[2] != '.':
    body = sys.argv[2].strip('^$').strip('()')
    expected = body.split('|')
lines = open(log, errors='replace').read().splitlines()
verdict = {}
order = []
fileline = re.compile(r'^\s*([A-Za-z0-9_]+_test\.go:\d+): (.*)$')
header = re.compile(r'^=== (?:RUN|CONT|NAME|PAUSE)\s+(\S+)')
own = {}
current = None


def kept(f):
    return "the daemon's log" not in f.group(2) and 'the daemon answered /healthz' not in f.group(2) and not f.group(2).startswith('{"time"')


for i, line in enumerate(lines):
    h = header.match(line)
    if h:
        current = h.group(1)
        continue
    f = fileline.match(line)
    if f and current and kept(f):
        own.setdefault(current, []).append(f'{f.group(1)}: {f.group(2)[:400]}')
    m = re.match(r'^\s*--- (PASS|FAIL|SKIP): (\S+)', line)
    if not m:
        continue
    state, name = m.group(1), m.group(2)
    if name not in verdict:
        order.append(name)
    verdict[name] = state
    if state != 'FAIL':
        continue
    near = own.get(name, [])[-3:]
    if not near and current is None:
        for back in range(i - 1, max(-1, i - 4000), -1):
            f = fileline.match(lines[back])
            if f and kept(f):
                near.insert(0, f'{f.group(1)}: {f.group(2)[:400]} (UNATTRIBUTED: no output header names this test)')
                if len(near) == 3:
                    break
            if re.match(r'^\s*(=== RUN|--- (PASS|FAIL))', lines[back]) and near:
                break
    for n in near:
        print(f'    FAILED {name} at {n}')
shown = [n for n in order if verdict[n] == 'FAIL'] + [n for n in order if verdict[n] != 'FAIL']
top = [n for n in order if '/' not in n]
counts = {s: sum(1 for n in top if verdict[n] == s) for s in ('PASS', 'FAIL', 'SKIP')}
print(f'    COUNT {len(top)} top-level tests: {counts["PASS"]} PASS, {counts["FAIL"]} FAIL, {counts["SKIP"]} SKIP')
secs = {}
for line in lines:
    d = re.match(r'^--- (?:PASS|FAIL|SKIP): (\S+) \((\d+(?:\.\d+)?)s\)', line)
    if d:
        secs[d.group(1)] = float(d.group(2))
slow = sorted(secs.items(), key=lambda kv: -kv[1])[:5]
if slow:
    print('    SLOWEST ' + ', '.join(f'{n} {s:.1f}s' for n, s in slow))
for name in shown[:20]:
    print(f'    {verdict[name]} {name}')
for name in expected:
    if name not in verdict:
        print(f'    MISSING {name}: the log names no verdict for it')
if not verdict:
    print('    UNKNOWN: the log names no test verdict at all')
