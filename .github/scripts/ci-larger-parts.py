"""Keep the larger tests that one GitHub runner cannot finish out of Full CI on that runner, and divide them on main.

  ci-larger-parts.py hold LABELS HELD  Full CI: remove each runner-bound test from LABELS, the larger
                                       selection one label a line, write those tests to HELD, and print
                                       them as not judged. Change nothing when LABELS holds none, or when
                                       Build and test signs in to the build service (signs_in()).

A runner-bound test is a shard (<test>_shard_<n>) of a test in RUNNER_BOUND. Each shard claims
10 processors and 2,560 MB (cpu:10 and resources:memory:2560), so a 4-processor GitHub runner runs the
shards one at a time. In Main cache run 52807069992 the 112 shards ran for 4,896 s in all, 3,995 s of it
in the 59 that failed, and each job reached its first shard 678 to 1,028 s into "Build and test". While
they fail so, one runner needs about 5,600 to 5,900 s, past the step's 3,590 s limit; at the 17 s mean of
the passing shards it would need about 2,600 to 2,900 s (estimates). Full CI on a pull request judges them
where Build and test signs in to the build service, which runs them, and elsewhere reports them as not
judged. After the merge, main-cache.yaml runs them on GitHub's runners, at most HOSTED_LABELS_PER_WORKER
to a job (hosted_parts(), which .github/scripts/main-cache-parts.py calls).

The "Select affected targets with bazel-diff" step runs this file from the tested checkout, as
"Build and test" runs ci-package-results.py: a pull request runs its own copy.
"""

import math
import os
import re
import sys
from pathlib import Path


# The daemon test has 110 shards.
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
    return test if shard and test in RUNNER_BOUND and re.fullmatch(r'[1-9][0-9]*', number) else None


def shard_order(label):
    """The place of a runner-bound shard: its test, then its number."""
    test, _, number = local(label).rpartition('_shard_')
    return test, int(number)


def hosted_parts(labels):
    """The fewest parts of at most HOSTED_LABELS_PER_WORKER labels, in the order of the shards' numbers. Shards
    that stand side by side run from one test binary (go_sliced_test, bazel/go/slices.bzl), so each job builds the
    binaries of its own shards and few others."""
    labels = sorted(labels, key=shard_order)
    count = math.ceil(len(labels) / HOSTED_LABELS_PER_WORKER)
    return [labels[len(labels) * index // count:len(labels) * (index + 1) // count] for index in range(count)]


def signs_in():
    """Whether Build and test signs in to the build service, which then runs every test of the selection: the job has
    its secret (LEGION_TESTED_BUILD_SERVICE, the switch of that step's BUILD_SERVICE) and may request an OIDC token.
    A sign-in that fails then fails the step (build-service.sh), so no test runs on this runner instead."""
    return os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
        os.environ.get(name) for name in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'))


def hold(selection, held):
    labels = Path(selection).read_text().splitlines()
    bound = [label for label in labels if bound_test(label)]
    if not bound:
        return
    tests = ', '.join(sorted({bound_test(label) for label in bound}))
    # Full CI judges these shards on the build service only until the merge bot judges the daemon test at each
    # staging (its land mode). Then remove this branch and signs_in(), so that Full CI holds them there too.
    if signs_in():
        print(f'::notice::Judged here: {len(bound)} shards of {tests}. Build and test signs in to the build service, '
              f'which runs them.')
        return
    Path(selection).write_text(''.join(f'{label}\n' for label in labels if not bound_test(label)))
    Path(held).write_text(''.join(f'{label}\n' for label in bound))
    print(f'::warning::Not judged: needs the build service: {len(bound)} shards of {tests}. One GitHub runner '
          f'cannot run them before the limit of "Build and test"; Main cache runs them after the merge. '
          f'{Path(held).name} in this job\'s bazel-bep-larger artifact lists them.')


def main():
    if len(sys.argv) != 4 or sys.argv[1] != 'hold':
        sys.exit(__doc__)
    hold(sys.argv[2], sys.argv[3])


if __name__ == '__main__':
    main()
