#!/usr/bin/env python3
"""The check (bazel/go/defs.bzl, `check`) a check-state test target of the daemon runs after its
tests pass: it fails the target when one of its tests skipped because no PostgreSQL was named, so a
check-state test cannot pass by skipping. A skip counts when the test's own output holds MARKER,
the start of SkipMessage (testdb.go), which every test of the module that needs a database skips
with.

Usage (bazel/go/wrapper.sh's call): check-db-skips.py <test log> <the arguments the test ran with>...
TEST_TARGET, which Bazel sets, names the target in each line it writes.

The log holds each test's events only when rules_go's wrapper ran the test with -test.v=test2json,
which --config=ci asks for (.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1). Without it a skip
cannot be told from a pass: in CI (CI set) that fails the target; elsewhere the check says so and
passes, as packages/envoy/scripts/database-skips-check.sh does.

Exit 0: no test skipped for a missing database. 1: one did, or the log holds no test's result.
2: it could not judge (an unwrapped run in CI, or a log it cannot read or convert).
"""
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile

MARKER = 'LEGION_TEST_PG_DSN is unset'


def skipped_tests(log: bytes) -> tuple[list[str], int]:
    """The tests of the log that skipped with MARKER in their output, and how many tests ended."""
    # go tool test2json reads -test.v and -test.v=test2json output alike. It runs outside the
    # runfiles tree, so no go.work or go.mod there can switch the toolchain before the tool runs.
    converted = subprocess.run(['go', 'tool', 'test2json'], input=log, capture_output=True, check=True,
                               cwd=os.environ.get('TEST_TMPDIR') or tempfile.gettempdir())
    output = {}
    finished = 0
    skipped = []
    for line in converted.stdout.splitlines():
        event = json.loads(line)
        test = event.get('Test')
        if not test:
            continue
        if event['Action'] == 'output':
            output[test] = output.get(test, '') + event.get('Output', '')
        elif event['Action'] in ('pass', 'fail', 'skip'):
            finished += 1
            if event['Action'] == 'skip' and MARKER in output.get(test, ''):
                skipped.append(test)
    return skipped, finished


def main(argv: list[str]) -> int:
    label = os.environ.get('TEST_TARGET', 'the test').removeprefix('@@').removeprefix('@')

    def say(message: str) -> None:
        print(f'check-db-skips: {label}: {message}', file=sys.stderr)

    if len(argv) < 1:
        say('usage: check-db-skips.py <test log> <test arguments>...')
        return 2
    if os.environ.get('GO_TEST_WRAP_TESTV') != '1':
        if os.environ.get('CI'):
            say('GO_TEST_WRAP_TESTV is not 1, so the log holds no test\'s events and no skip can be '
                'counted; CI runs bazel test with --config=ci, which sets it')
            return 2
        say('GO_TEST_WRAP_TESTV is not 1 outside CI, so no skip is counted; run with --config=ci to count them')
        return 0
    try:
        skipped, finished = skipped_tests(Path(argv[0]).read_bytes())
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        say(f'cannot read the test log: {exc}')
        return 2
    for test in skipped:
        say(f'{test} skipped because LEGION_TEST_PG_DSN is unset')
    if skipped:
        return 1
    if not finished:
        say('no individual test results in the test log')
        return 1
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
