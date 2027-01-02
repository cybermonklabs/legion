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
reporter=${PYTHON_UNITTEST_REPORTER:+$root/$PYTHON_UNITTEST_REPORTER}
[ "$parts" -gt 1 ] || [ -n "$reporter" ] || exec python3 -B -m unittest -v "$@"
exec python3 -B -c '
import runpy
import sys
import unittest


def cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from cases(test)
        else:
            yield test


part, parts, reporter, *names = sys.argv[1:]
tests = list(cases(unittest.defaultTestLoader.loadTestsFromNames(names)))
mine = tests[int(part) - 1::int(parts)]
resultclass = runpy.run_path(reporter)["ProofSelectionResult"] if reporter else unittest.TextTestResult
result = unittest.TextTestRunner(verbosity=2, resultclass=resultclass).run(unittest.TestSuite(mine))
sys.exit(not tests or not result.wasSuccessful())
' "$part" "$parts" "$reporter" "$@"
