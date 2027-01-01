"""Keep the larger tests that one GitHub runner cannot finish out of Full CI, and divide them on main.

  ci-larger-parts.py hold LABELS HELD  Full CI: remove each runner-bound test from LABELS, the larger
                                       selection one label a line, write those tests to HELD, and print
                                       them as not judged. Change nothing when LABELS holds none.

A runner-bound test is a test_suite in RUNNER_BOUND or one of its shards (<test>_shard_<n>). Each shard claims
10 processors and 2,560 MB (cpu:10 and resources:memory:2560), so a 4-processor GitHub runner runs the
shards one at a time. In Main cache run 52807069992 the 112 shards ran for 4,896 s in all, 3,995 s of it
in the 59 that failed, and each job reached its first shard 678 to 1,028 s into "Build and test". While
they fail so, one runner needs about 5,600 to 5,900 s, past the step's 3,590 s limit; at the 17 s mean of
the passing shards it would need about 2,600 to 2,900 s (estimates). Full CI on a pull request reports
them as not judged: they need the build service. After the merge, main-cache.yaml runs them on GitHub's
runners, at most HOSTED_LABELS_PER_WORKER to a job (hosted_parts(), which
.github/scripts/main-cache-parts.py calls).

The "Select affected targets with bazel-diff" step runs this file from the tested checkout, as
"Build and test" runs ci-package-results.py: a pull request runs its own copy.
"""

import math
import re
import sys
from pathlib import Path


# The daemon test has 112 shards.
RUNNER_BOUND = {'//packages/daemon/internal/daemon:daemon_test'}

# In Main cache run 52807069992, each of the 8 jobs ran its 14 shards one at a time in 423 to 809 s, and
# ended its last shard 1,101 to 1,667 s after "Build and test" started. The step's limit is 3,590 s.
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
