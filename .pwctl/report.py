import re
import sys

# report.py <log> [expected regex]: each test's verdict, the test-file lines before each failure, and expected names missing.
log = sys.argv[1]
expected = []
if len(sys.argv) > 2 and sys.argv[2]:
    body = sys.argv[2].strip('^$').strip('()')
    expected = body.split('|')
lines = open(log, errors='replace').read().splitlines()
verdict = {}
order = []
fileline = re.compile(r'^\s*([A-Za-z0-9_]+_test\.go:\d+): (.*)$')
for i, line in enumerate(lines):
    m = re.match(r'^\s*--- (PASS|FAIL|SKIP): (\S+)', line)
    if not m:
        continue
    state, name = m.group(1), m.group(2)
    if name not in verdict:
        order.append(name)
    verdict[name] = state
    if state != 'FAIL':
        continue
    near = []
    for back in range(i - 1, max(-1, i - 4000), -1):
        f = fileline.match(lines[back])
        if f and "the daemon's log" not in f.group(2) and 'the daemon answered /healthz' not in f.group(2) and not f.group(2).startswith('{"time"'):
            near.append(f'{f.group(1)}: {f.group(2)[:400]}')
            if len(near) == 3:
                break
        if re.match(r'^\s*(=== RUN|--- (PASS|FAIL))', lines[back]) and near:
            break
    for n in near:
        print(f'    FAILED {name} at {n}')
shown = [n for n in order if verdict[n] == 'FAIL'] + [n for n in order if verdict[n] != 'FAIL']
for name in shown[:20]:
    print(f'    {verdict[name]} {name}')
for name in expected:
    if name not in verdict:
        print(f'    MISSING {name}: the log names no verdict for it')
if not verdict:
    print('    UNKNOWN: the log names no test verdict at all')
