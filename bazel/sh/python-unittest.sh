#!/usr/bin/env bash
set -euo pipefail

part=1 parts=1
if [ "${1:-}" = --part ]; then
  [[ ${2:-} =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && part=${BASH_REMATCH[1]} parts=${BASH_REMATCH[2]} && [ "$part" -le "$parts" ] ||
    { echo "python-unittest.sh: --part takes <part>/<number of parts>, not '${2:-}'" >&2; exit 2; }
  shift 2
fi
directory=${1:?usage: python-unittest.sh [--part <part>/<number of parts>] <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
chmod -R u+w "$root"
cd "$root/$directory"
# -B: the copy is new in each run, so bytecode written into it would never be read again.
exec python3 -B -c '
import sys
import unittest


def cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from cases(test)
        else:
            yield test


part, parts, *names = sys.argv[1:]
tests = list(cases(unittest.defaultTestLoader.loadTestsFromNames(names)))
mine = tests[int(part) - 1::int(parts)]
import time
class Timed(unittest.TextTestResult):
    def startTest(self, test):
        self._t0 = self._ts = time.monotonic()
        super().startTest(test)
    def addSubTest(self, test, subtest, outcome):
        now = time.monotonic()
        print(f"TIMING-SUB {now - self._ts:.2f}s {subtest.id()}", file=sys.stderr, flush=True)
        self._ts = now
        super().addSubTest(test, subtest, outcome)
    def stopTest(self, test):
        print(f"TIMING {time.monotonic() - self._t0:.2f}s {test.id()}", file=sys.stderr, flush=True)
        super().stopTest(test)
t_start = time.monotonic()
result = unittest.TextTestRunner(verbosity=2, resultclass=Timed).run(unittest.TestSuite(mine))
print(f"TIMING-TOTAL {time.monotonic() - t_start:.2f}s", file=sys.stderr, flush=True)
sys.exit(not tests or not result.wasSuccessful())
' "$part" "$parts" "$@"
