"""Keep the larger tests that one GitHub runner cannot finish out of Full CI on that runner, and divide them on main.
Add the tests that a pull request's body lists to Full CI.

  ci-larger-parts.py listed LABELS     Full CI: add to LABELS, the larger selection one label a line, each
                                       test that the body of the pull request in GITHUB_EVENT_PATH lists in
                                       a block that ```also-test opens, print the listed labels that are no
                                       nonmanual test of this tree as not judged, and let Build and test run
                                       small tests too. Change nothing when the body has no such block.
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

import json
import math
import os
import re
import subprocess
import sys
from pathlib import Path


# The daemon test has 110 shards.
RUNNER_BOUND = {'//packages/daemon/internal/daemon:daemon_test'}

# In Main cache run 52807069992, each of the 8 jobs ran its 14 shards one at a time in 423 to 809 s, and
# ended its last shard 1,101 to 1,667 s after "Build and test" started. The step's limit is 3,590 s.
HOSTED_LABELS_PER_WORKER = 14

LIST = re.compile(r'^```also-test[ \t]*\n(.*?)^```[ \t]*$', re.DOTALL | re.MULTILINE)
# One target: //pkg/...:x and //pkg:all are patterns, which can name every test of the tree.
LABEL = re.compile(r'//(?!(?:[^:]*/)?\.\.\.[/:])[a-zA-Z0-9_./+-]*:(?!all(?:-targets)?$)[a-zA-Z0-9_./+=,@~-]+')


def local(label):
    """The label without the main repository's @ or @@, which name the same target."""
    return re.sub(r'^@@?//', '//', label)


def bound_test(label):
    """The runner-bound test that label runs a shard of, or None."""
    test, shard, number = local(label).rpartition('_shard_')
    return test if shard and test in RUNNER_BOUND and re.fullmatch(r'[1-9][0-9]*', number) else None


def hosted_parts(labels):
    """The fewest parts of at most HOSTED_LABELS_PER_WORKER labels. Label i of the sorted labels goes to
    part i mod K + 1, so each part gets the same mix of shards whatever their names."""
    labels = sorted(labels)
    count = math.ceil(len(labels) / HOSTED_LABELS_PER_WORKER)
    return [labels[index::count] for index in range(count)]


def signs_in():
    """Whether Build and test signs in to the build service, which then runs every test of the selection: the job has
    its secret (LEGION_TESTED_BUILD_SERVICE, the switch of that step's BUILD_SERVICE) and may request an OIDC token.
    A sign-in that fails then fails the step (build-service.sh), so no test runs on this runner instead."""
    return os.environ.get('LEGION_TESTED_BUILD_SERVICE') == 'true' and all(
        os.environ.get(name) for name in ('ACTIONS_ID_TOKEN_REQUEST_URL', 'ACTIONS_ID_TOKEN_REQUEST_TOKEN'))


def listed_labels():
    """The labels that the pull request's body lists, as the event that started this run holds it."""
    body = json.loads(Path(os.environ['GITHUB_EVENT_PATH']).read_text())['pull_request']['body'] or ''
    lines = '\n'.join(LIST.findall(body.replace('\r\n', '\n'))).splitlines()
    labels = sorted({local(line.strip()) for line in lines if line.strip()})
    for label in labels:
        if not LABEL.fullmatch(label):
            sys.exit(f"::error::The pull request's also-test list needs one label a line, as //package:test, and holds: {label}")
    return labels


def query_labels(query):
    """The labels that Bazel answers query with, leaving out the names that this tree does not have."""
    startup = ['--host_jvm_args=-Xmx8g'] if signs_in() else []
    ran = subprocess.run([os.environ.get('BAZEL') or 'bazel', *startup, 'query', '--package_path=%workspace%', '--keep_going',
                          '--output=label', query], stdout=subprocess.PIPE, text=True)
    # Bazel exits 3 when it answers without the labels that this tree does not have.
    if ran.returncode not in (0, 3):
        sys.exit(f'::error::Bazel could not read the listed tests (exit {ran.returncode}).')
    return {local(label) for label in ran.stdout.split()}


def nonmanual_tests(labels):
    return query_labels(f'let all = tests(set({" ".join(map(json.dumps, labels))})) in '
                        r'$all except attr(tags, "[\[ ]manual[,\]]", $all)')


def listed(selection):
    labels = listed_labels()
    if not labels:
        return
    found = nonmanual_tests(labels)
    rest = [label for label in labels if label not in found]
    # A test with shards is a test suite of them, so the suite's own members say whether it is judged.
    suites = query_labels(f'kind("test_suite rule", set({" ".join(map(json.dumps, rest))}))') if rest and found else set()
    unjudged = [label for label in rest if label not in suites or not nonmanual_tests([label])]
    if unjudged:
        print(f'::warning::Not judged: {len(unjudged)} listed labels are no nonmanual test of this tree: {" ".join(unjudged)}')
    if not found:
        return
    selected = Path(selection).read_text().splitlines()
    added = sorted(found - {local(label) for label in selected})
    Path(selection).write_text(''.join(f'{label}\n' for label in selected + added))
    print(f'The pull request lists {len(labels)} labels; {len(added)} tests are new to the selection.')
    with open(os.environ['GITHUB_ENV'], 'a') as environment:
        environment.write('LEGION_TEST_SIZES=small,medium,large,enormous\n')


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
    if len(sys.argv) == 3 and sys.argv[1] == 'listed':
        listed(sys.argv[2])
    elif len(sys.argv) == 4 and sys.argv[1] == 'hold':
        hold(sys.argv[2], sys.argv[3])
    else:
        sys.exit(__doc__)


if __name__ == '__main__':
    main()
