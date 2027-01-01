#!/usr/bin/env bash
set -euo pipefail

directory=${1:?usage: python-unittest.sh <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
chmod -R u+w "$root"
cd "$root/$directory"
# -B: the copy is new in each run, so bytecode written into it would never be read again.
[ "${TEST_TOTAL_SHARDS:-0}" -gt 1 ] || exec python3 -B -m unittest -v "$@"
touch "$TEST_SHARD_STATUS_FILE"
exec python3 -B -c '
import os
import sys
import unittest


def cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from cases(test)
        else:
            yield test


tests = list(cases(unittest.defaultTestLoader.loadTestsFromNames(sys.argv[1:])))
shard = tests[int(os.environ["TEST_SHARD_INDEX"])::int(os.environ["TEST_TOTAL_SHARDS"])]
result = unittest.TextTestRunner(verbosity=2).run(unittest.TestSuite(shard))
sys.exit(not tests or not result.wasSuccessful())
' "$@"
