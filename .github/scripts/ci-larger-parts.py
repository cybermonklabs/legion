"""Keep the larger tests that one GitHub runner cannot finish out of Full CI, and divide them on main.

  ci-larger-parts.py hold LABELS HELD  Full CI: remove each runner-bound test from LABELS, the larger
                                       selection one label a line, write those tests to HELD, and print
                                       them as not judged. Change nothing when LABELS holds none.

A runner-bound test is a test in RUNNER_BOUND or one of its shards (<test>_shard_<n>). Each shard claims
16 processors and must run alone on a local runner (exclusive-if-local), so one 4-processor GitHub runner
runs them one at a time, and the 3,590 s limit of "Build and test" stops it before the last. Full CI on a
pull request reports them as not judged: they need the build service. After the merge, main-cache.yaml
runs them on GitHub's runners, at most HOSTED_LABELS_PER_WORKER to a job (hosted_parts(), which
.github/scripts/main-cache-parts.py calls).

The "Select affected targets with bazel-diff" step runs this file from the tested checkout, as
"Build and test" runs ci-package-results.py: a pull request runs its own copy.
"""

import math
import re
import sys
from pathlib import Path


# The daemon test has 112 shards. One GitHub runner ran 51 of them before the limit (Full CI run
# 52671145802 attempt 2, job 163033544985), and no successful Full CI run ran it.
RUNNER_BOUND = {'//packages/daemon/internal/daemon:daemon_test'}

# A job builds the daemon test in about 920 s, then runs a passing shard in 60 to 90 s on 4 processors,
# and stops a shard at its 120 s deadline: 14 shards take 1,880 to 2,300 s, or 2,790 s if each one stops
# (an estimate from that run, #17151). The limit is 3,590 s.
HOSTED_LABELS_PER_WORKER = 14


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


def main():
    if len(sys.argv) != 4 or sys.argv[1] != 'hold':
        sys.exit(__doc__)
    hold(sys.argv[2], sys.argv[3])


if __name__ == '__main__':
    main()
