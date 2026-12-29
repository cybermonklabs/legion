#!/usr/bin/env python3
"""Divide main-cache.yaml's one selection of targets among the machines that build it.

Usage: main-cache-parts.py divide SELECTION DIRECTORY

SELECTION holds one target label a line, or the one line //... for every target. The script writes
DIRECTORY/<part>.txt for each part that has a target and prints those parts as a JSON list, which
is the workflow's matrix. A target belongs to the part that names the deepest directory above its
package. A target below no named directory belongs to `rest`, so a new package needs no edit here.
It fails, and prints no list, unless the files hold each selected target exactly once.

For //... the targets are //<package>:all for each package that the checkout tracks. Bazel reads
that as one target where a package has a target of the name `all`, so a BUILD file that names one
is refused. One that a macro, `exports_files` or `outs` makes is not seen.
"""

import json
import re
import subprocess
import sys
from collections import Counter
from pathlib import Path

REST = 'rest'
PARTS = {
    'daemon': ('packages/daemon',),
    'envoy': ('packages/envoy',),
    'dispatch': ('packages/envoy/internal/dispatch',),
    'programs': ('packages/envoy/cmd', 'packages/envoy/infra'),
    'web': ('packages/dispatch',),
}
LABEL = re.compile(r'(?:@@?[^/]*)?//([^:]*):[^:]+')


def part_of(label):
    package = re.sub(r'^@@?//', '//', label).removeprefix('//').partition(':')[0]
    owners = {
        directory: part
        for part, directories in PARTS.items()
        for directory in directories
        if f'{package}/'.startswith(f'{directory}/')
    }
    return owners[max(owners, key=len)] if owners else REST


def targets(selection):
    lines = selection.read_text().split()
    if lines == ['//...']:
        tracked = subprocess.check_output(
            ['git', 'ls-files', '-z', '--', ':(glob)**/BUILD.bazel', ':(glob)**/BUILD'], text=True
        ).split('\0')[:-1]
        if named := [path for path in tracked if re.search(r'\bname\s*=\s*[\'"]all[\'"]', Path(path).read_text())]:
            sys.exit(f'::error::{named}: a target named all hides the rest of its package from //<package>:all')
        lines = [f'//{path.rpartition("/")[0]}:all' for path in tracked]
    for line in lines:
        if not LABEL.fullmatch(line):
            sys.exit(f'::error::{selection}: {line!r} is no target label')
    return sorted(set(lines))


def check(selection, directory):
    held = Counter(line for file in directory.glob('*.txt') for line in file.read_text().split())
    selected = targets(selection)
    problems = [f'{label} is in {held[label]} parts, not 1' for label in selected if held[label] != 1]
    problems += [f'{label} is in a part and not selected' for label in held.keys() - set(selected)]
    if problems:
        sys.exit('\n'.join(f'::error::{directory}: {problem}' for problem in sorted(problems)))


def divide(selection, directory):
    parts = {}
    for label in targets(selection):
        parts.setdefault(part_of(label), []).append(label)
    directory.mkdir()
    for part, labels in (parts or {REST: []}).items():
        (directory / f'{part}.txt').write_text(''.join(f'{label}\n' for label in labels))
        print(f'{part}: {len(labels)} target patterns', file=sys.stderr)
    check(selection, directory)
    print(json.dumps(sorted(file.stem for file in directory.glob('*.txt'))))


if __name__ == '__main__':
    if len(sys.argv) != 4 or sys.argv[1] != 'divide':
        sys.exit(__doc__)
    divide(Path(sys.argv[2]), Path(sys.argv[3]))
