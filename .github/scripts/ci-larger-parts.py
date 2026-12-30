"""Divide a pull request's larger tests among runners when CI runs them on the build service.

  ci-larger-parts.py plan LABELS  prepare-packages: print the parts for the tests that LABELS lists, one
                                  a line, as JSON ["1", ..., "K"]: the fewest parts of at most
                                  LABELS_PER_WORKER tests. Print nothing when one job can run them all,
                                  or when ci-package-parts.py's build_service() is false.
  ci-larger-parts.py take         package-part: keep this worker's tests in $RUNNER_TEMP/affected-targets.txt
                                  and write their receipt to $BEP_DIR/part.json.
  ci-larger-parts.py check        ci: check that the workers' artifacts in $RUNNER_TEMP/package-results
                                  hold the receipts of exactly these parts, with ci-package-parts.py's check.

Only a run that can use the build service splits (LEGION_BUILD_SERVICE, read by build_service()). On
GitHub's runners alone, each worker would build the whole graph again, so one ci job runs every test.

Each worker and the ci job divide their own selection, sorted, among the planned number of parts:
label i goes to part i mod K + 1, so each part gets the same mix of tests whatever their names. The
ci job compares each receipt with its own division, so every selected test runs in exactly one part.
The "Build and test" step runs this file from the tested checkout, as it runs ci-package-results.py.
"""

import json
import math
import os
from pathlib import Path
import re
import runpy
import sys


# Each worker builds what its tests need and runs them before the 3,590 s limit of "Build and test".
# An estimate from runs on GitHub's runners: measure a dispatch-size run on the build service, and
# set this so that one worker runs every test when one worker has the time (INFRA-10260).
LABELS_PER_WORKER = 30


def selection(path):
    labels = Path(path).read_text().splitlines()
    for label in labels:
        match = re.fullmatch(r'//([a-zA-Z0-9_./+-]*):([^\s:*]+)', label)
        if (not match or '...' in match[1] or match[2] in ('all', 'all-targets') or
                any(segment in ('', '.', '..') for segment in match[1].split('/') if match[1])):
            sys.exit(f'Expected an explicit test label, got {label!r}.')
    if len(set(labels)) != len(labels):
        sys.exit('Duplicate target in the larger selection.')
    return sorted(labels)


def plan(labels):
    count = math.ceil(len(labels) / LABELS_PER_WORKER)
    return [str(part) for part in range(1, count + 1)] if count > 1 else []


def divide(labels, parts):
    if len(parts) < 2 or parts != [str(part) for part in range(1, len(parts) + 1)]:
        sys.exit(f'Expected the larger parts "1" to "K", got {parts!r}.')
    return {name: labels[index::len(parts)] for index, name in enumerate(parts)}


def main():
    command, *args = sys.argv[1:] or ['']
    if command not in ('plan', 'take', 'check') or len(args) != (command == 'plan'):
        sys.exit(__doc__)
    router = runpy.run_path(str(Path(__file__).with_name('ci-package-parts.py')))
    if command == 'plan':
        parts = plan(selection(args[0])) if router['build_service']() else []
        if parts:
            print(json.dumps(parts, separators=(',', ':')))
        return
    selected = Path(os.environ['RUNNER_TEMP']) / 'affected-targets.txt'
    labels = selection(selected)
    parts = divide(labels, json.loads(os.environ['LEGION_PACKAGE_PARTS']))
    if command == 'check':
        router['check'](parts, selected.parent / 'package-results')
        return
    name = os.environ['LEGION_PACKAGE_PART']
    if name not in parts:
        sys.exit(f'No larger part {name!r} in {list(parts)}.')
    chunk = parts[name]
    selected.write_text(''.join(label + '\n' for label in chunk))
    Path(os.environ['BEP_DIR']).mkdir(exist_ok=True)
    (Path(os.environ['BEP_DIR']) / 'part.json').write_text(json.dumps(router['receipt'](name, chunk)) + '\n')
    print(f'{name}: {len(chunk)} of {len(labels)} larger tests')


if __name__ == '__main__':
    main()
