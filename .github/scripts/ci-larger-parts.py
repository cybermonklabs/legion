"""Divide a pull request's larger tests among runners when CI runs them on the build service.

  ci-larger-parts.py plan LABELS    prepare-packages: print the parts for the tests that LABELS lists, one
                                    a line, as JSON ["1", ..., "K"]: the fewest parts of at most
                                    LABELS_PER_WORKER tests. Print nothing when one job can run them all,
                                    or when ci-package-parts.py's build_service() is false.
  ci-larger-parts.py digest LABELS  prepare-packages: print the SHA-256 of the sorted tests that LABELS
                                    lists, one a line, for $LEGION_SELECTION_SHA256.
  ci-larger-parts.py take           package-part: keep this worker's tests in $RUNNER_TEMP/affected-targets.txt
                                    and write their receipt to $BEP_DIR/part.json.
  ci-larger-parts.py check          ci: check that the workers' artifacts in $RUNNER_TEMP/package-results
                                    hold the receipts of exactly these parts, with ci-package-parts.py's check.
  ci-larger-parts.py verify         ci, when the planner ran and planned no parts: check that this job's
                                    selection and switch give the planner's selection and no parts.

Only a run that can use the build service splits (LEGION_BUILD_SERVICE, read by build_service()). On
GitHub's runners alone, each worker would build the whole graph again, so one ci job runs every test.

Each worker and the ci job select the tests again. Before they divide or run them, take, check and
verify require the planner's selection ($LEGION_SELECTION_SHA256) and the planner's parts for that
selection and switch ($LEGION_PACKAGE_PARTS, empty for none), so a job that selects other tests or
lost the switch stops. Label i of the sorted selection goes to part i mod K + 1, so each part gets
the same mix of tests whatever their names. The ci job compares each receipt with its own division,
so every planned test runs in exactly one part. The "Build and test" step runs this file from the
tested checkout, as it runs ci-package-results.py.
"""

import hashlib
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


def digest(labels):
    return hashlib.sha256(''.join(label + '\n' for label in labels).encode()).hexdigest()


def divide(labels, parts):
    if len(parts) < 2 or parts != [str(part) for part in range(1, len(parts) + 1)]:
        sys.exit(f'Expected the larger parts "1" to "K", got {parts!r}.')
    return {name: labels[index::len(parts)] for index, name in enumerate(parts)}


def main():
    command, *args = sys.argv[1:] or ['']
    if command not in ('plan', 'digest', 'take', 'check', 'verify') or len(args) != (command in ('plan', 'digest')):
        sys.exit(__doc__)
    router = runpy.run_path(str(Path(__file__).with_name('ci-package-parts.py')))
    if command == 'digest':
        print(digest(selection(args[0])))
        return
    if command == 'plan':
        parts = plan(selection(args[0])) if router['build_service']() else []
        if parts:
            print(json.dumps(parts, separators=(',', ':')))
        return
    selected = Path(os.environ['RUNNER_TEMP']) / 'affected-targets.txt'
    labels = selection(selected)
    planned = os.environ.get('LEGION_SELECTION_SHA256', '')
    if digest(labels) != planned:
        sys.exit(f'This job selected {len(labels)} larger tests (SHA-256 {digest(labels)}), not the planned '
                 f'selection (SHA-256 {planned or "missing"}).')
    parts = json.loads(os.environ.get('LEGION_PACKAGE_PARTS') or '[]')
    if parts != (plan(labels) if router['build_service']() else []):
        sys.exit(f'The planned larger parts {parts!r} do not match this selection and LEGION_BUILD_SERVICE.')
    if command == 'verify':
        print(f'Selected the planned larger tests ({len(labels)}); this job runs them alone.')
        return
    parts = divide(labels, parts)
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
