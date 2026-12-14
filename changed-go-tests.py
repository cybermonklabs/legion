#!/usr/bin/env python3
"""List test functions whose bodies contain a changed line in a Go diff."""
import bisect
import pathlib
import re
import subprocess
import sys

root = pathlib.Path(sys.argv[1]).resolve(strict=True)
base = sys.argv[2]
diff = subprocess.check_output(['git', 'diff', '--no-ext-diff', '--unified=0', base, '--', 'packages/daemon/internal/**/*_test.go'], cwd=root, text=True)
path = None
changed = {}
for line in diff.splitlines():
    if line.startswith('+++ b/'):
        path = line[6:]
    elif line.startswith('+++ /dev/null'):
        path = None
    elif path and line.startswith('@@ '):
        match = re.search(r'\+(\d+)(?:,(\d+))?', line)
        if not match:
            raise SystemExit(f'bad hunk: {line}')
        start = int(match.group(1))
        count = int(match.group(2) or '1')
        changed.setdefault(path, []).append((start, max(1, count)))
found = {}
for name, hunks in changed.items():
    path = root / name
    if not path.is_file():
        continue
    lines = path.read_text().splitlines()
    if any(line.startswith('//go:build') and 'e2e' in line for line in lines[:5]):
        continue
    functions = []
    for index, line in enumerate(lines, 1):
        match = re.match(r'^func\s+(Test\w+)\(\s*\w+\s+\*testing\.T\s*\)', line)
        if match:
            functions.append((index, match.group(1)))
        elif re.match(r'^func\s+', line):
            functions.append((index, None))
    starts = [n for n, _ in functions]
    for start, count in hunks:
        for number in range(start, start + count):
            position = bisect.bisect_right(starts, number) - 1
            if position >= 0 and functions[position][1] is not None:
                package = str(path.parent.relative_to(root / 'packages/daemon'))
                found.setdefault(package, set()).add(functions[position][1])
if not found:
    raise SystemExit('UNKNOWN: no changed test functions were enumerated')
for package, names in sorted(found.items()):
    print(f'{package}: {len(names)} tests')
    for name in sorted(names):
        print(f'  {name}')
