"""Divide a pull request's larger tests among runners when CI runs them on the build service, keep the
tests that one GitHub runner cannot finish out of Full CI when it does not, and divide those on main.

  ci-larger-parts.py plan LABELS       prepare-packages: print the parts for the tests that LABELS lists,
                                       one a line, as JSON ["1", ..., "K"]: the fewest parts of at most
                                       LABELS_PER_WORKER tests. Print nothing when one job can run them all,
                                       or when ci-package-parts.py's build_service() is false.
  ci-larger-parts.py digest LABELS     prepare-packages: print the SHA-256 of the sorted tests that LABELS
                                       lists, one a line, for $LEGION_SELECTION_SHA256. When build_service()
                                       is false, leave out the runner-bound tests, as hold does.
  ci-larger-parts.py hold LABELS HELD  Full CI: remove each runner-bound test from LABELS, the larger
                                       selection one label a line, write those tests to HELD, and print
                                       them as not judged. Change nothing when LABELS holds none, or when
                                       build_service() is true.
  ci-larger-parts.py take              package-part: keep this worker's tests in $RUNNER_TEMP/affected-targets.txt
                                       and write their receipt to $BEP_DIR/part.json.
  ci-larger-parts.py check             ci: check that the workers' artifacts in $RUNNER_TEMP/package-results
                                       hold the receipts of exactly these parts, with ci-package-parts.py's check.
  ci-larger-parts.py verify            ci, when the planner ran and planned no parts: check that this job's
                                       selection and switch give the planner's selection and no parts.

Only a run that can use the build service splits (LEGION_BUILD_SERVICE, read by build_service()). On
GitHub's runners alone, each worker would build the whole graph again, so one ci job runs every test.

A runner-bound test is a test in RUNNER_BOUND or one of its shards (<test>_shard_<n>). Each shard claims
16 processors and must run alone on a local runner (exclusive-if-local), so one 4-processor GitHub runner
runs them one at a time, and the 3,590 s limit of "Build and test" stops it before the last. Without the
build service, Full CI on a pull request reports them as not judged; with it, the parts run them as they
run the other tests. After the merge, main-cache.yaml runs them on GitHub's runners, at most
HOSTED_LABELS_PER_WORKER to a job (hosted_parts(), which .github/scripts/main-cache-parts.py calls).

Each worker and the ci job select the tests again. Before they divide or run them, take, check and
verify require the planner's selection ($LEGION_SELECTION_SHA256) and the planner's parts for that
selection and switch ($LEGION_PACKAGE_PARTS, empty for none), so a job that selects other tests or
lost the switch stops. Label i of the sorted selection goes to part i mod K + 1, so each part gets
the same mix of tests whatever their names. The ci job compares each receipt with its own division,
so every planned test runs in exactly one part. The "Select affected targets with bazel-diff" step runs
hold, and the "Build and test" step runs take, check and verify, from the tested checkout, as
"Build and test" runs ci-package-results.py: a pull request runs its own copy.
"""

import hashlib
import json
import math
import os
from pathlib import Path
import re
import runpy
import sys


# The daemon test has 112 shards. One GitHub runner ran 51 of them before the limit (Full CI run
# 52671145802 attempt 2, job 163033544985), and no successful Full CI run ran it.
RUNNER_BOUND = {'//packages/daemon/internal/daemon:daemon_test'}

# A job builds the daemon test in about 920 s, then runs a passing shard in 60 to 90 s on 4 processors,
# and stops a shard at its 120 s deadline: 14 shards take 1,880 to 2,300 s, or 2,790 s if each one stops
# (an estimate from that run, #17151). The limit is 3,590 s.
HOSTED_LABELS_PER_WORKER = 14

# Each worker builds what its tests need and runs them before the 3,590 s limit of "Build and test".
# An estimate from runs on GitHub's runners: measure a dispatch-size run on the build service, and
# set this so that one worker runs every test when one worker has the time (INFRA-10260).
LABELS_PER_WORKER = 30


def local(label):
    """The label without the main repository's @ or @@, which name the same target."""
    return re.sub(r'^@@?//', '//', label)


def bound_test(label):
    """The runner-bound test that label runs a shard of, or None."""
    test, shard, number = local(label).rpartition('_shard_')
    if shard and test in RUNNER_BOUND and re.fullmatch(r'[1-9][0-9]*', number):
        return test
    return local(label) if local(label) in RUNNER_BOUND else None


def hosted_parts(labels):
    """The fewest parts of at most HOSTED_LABELS_PER_WORKER labels. Label i of the sorted labels goes to
    part i mod K + 1, so each part gets the same mix of shards whatever their names."""
    labels = sorted(labels)
    count = math.ceil(len(labels) / HOSTED_LABELS_PER_WORKER)
    return [labels[index::count] for index in range(count)]


def hold(selection, held):
    labels = Path(selection).read_text().splitlines()
    bound = [label for label in labels if bound_test(label)]
    if not bound:
        return
    Path(selection).write_text(''.join(f'{label}\n' for label in labels if not bound_test(label)))
    Path(held).write_text(''.join(f'{label}\n' for label in bound))
    tests = ', '.join(sorted({bound_test(label) for label in bound}))
    print(f'::warning::Not judged: needs the build service: {len(bound)} shards of {tests}. One GitHub runner '
          f'cannot run them before the limit of "Build and test"; Main cache runs them after the merge. '
          f'{Path(held).name} in this job\'s bazel-bep-larger artifact lists them.')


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
    paths = {'hold': 2, 'plan': 1, 'digest': 1, 'take': 0, 'check': 0, 'verify': 0}
    if command not in paths or len(args) != paths[command]:
        sys.exit(__doc__)
    router = runpy.run_path(str(Path(__file__).with_name('ci-package-parts.py')))
    service = router['build_service']()
    if command == 'hold':
        if not service:
            hold(*args)
        return
    if command == 'digest':
        labels = selection(args[0])
        print(digest(labels if service else [label for label in labels if not bound_test(label)]))
        return
    if command == 'plan':
        parts = plan(selection(args[0])) if service else []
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
    if parts != (plan(labels) if service else []):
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
