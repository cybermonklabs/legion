#!/usr/bin/env bash
set -euo pipefail

part=1 parts=1
if [ "${1:-}" = --part ]; then
  [[ ${2:-} =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] && part=${BASH_REMATCH[1]} parts=${BASH_REMATCH[2]} && [ "$part" -le "$parts" ] ||
    { echo "python-unittest.sh: --part takes <part>/<number of parts>, not '${2:-}'" >&2; exit 2; }
  shift 2
fi
junit=
if [ "${1:-}" = --junit-xml ]; then
  junit=${XML_OUTPUT_FILE:?Bazel must provide XML_OUTPUT_FILE for --junit-xml}
  case "$junit" in /*) ;; *) junit=$PWD/$junit ;; esac
  rm -f -- "$junit"
  shift
fi
directory=${1:?usage: python-unittest.sh [--part <part>/<number of parts>] [--junit-xml] <directory> <module>...}
shift
[ "$#" -gt 0 ] || { echo "python-unittest.sh: no test module to run" >&2; exit 2; }
root=$TEST_TMPDIR/root
mkdir -p "$root"
cp -RL "$TEST_SRCDIR/_main/." "$root/"
chmod -R u+w "$root"
cd "$root/$directory"
# -B: the copy is new in each run, so bytecode written into it would never be read again.
[ "$parts" -gt 1 ] || [ -n "$junit" ] || exec python3 -B -m unittest -v "$@"
exec python3 -B -c '
import sys
import tempfile
import unittest
from pathlib import Path
from xml.etree import ElementTree


class JUnitResult(unittest.TextTestResult):
    def __init__(self, *args):
        super().__init__(*args)
        self.suite = ElementTree.Element("testsuite", name="unittest")
        self.elements = {}

    def startTest(self, test):
        super().startTest(test)
        self.elements[test] = ElementTree.SubElement(self.suite, "testcase", name=test.id())

    def record(self, test, tag, message, **attrs):
        if test not in self.elements:
            self.elements[test] = ElementTree.SubElement(self.suite, "testcase", name=test.id())
        ElementTree.SubElement(self.elements[test], tag, message=message, **attrs)

    def record_exception(self, test, tag, error, **attrs):
        kind, value, _ = error
        message = f"{kind.__name__}: " + " ".join(str(value).split())
        if subtest := attrs.get("subtest"):
            message += f" [{subtest}]"
        self.record(test, tag, message, **attrs)

    def addFailure(self, test, err):
        super().addFailure(test, err)
        self.record_exception(test, "failure", err)

    def addError(self, test, err):
        super().addError(test, err)
        self.record_exception(test, "error", err)

    def addSkip(self, test, reason):
        super().addSkip(test, reason)
        self.record(getattr(test, "test_case", test), "skipped", reason)

    def addExpectedFailure(self, test, err):
        super().addExpectedFailure(test, err)
        self.record_exception(test, "skipped", err, type="expected-failure")

    def addUnexpectedSuccess(self, test):
        super().addUnexpectedSuccess(test)
        self.record(test, "error", "unexpected success")

    def addSubTest(self, test, subtest, err):
        super().addSubTest(test, subtest, err)
        if err is not None:
            tag = "failure" if issubclass(err[0], test.failureException) else "error"
            self.record_exception(test, tag, err, subtest=subtest.id())

    def write(self, output):
        outcomes = [
            next((tag for tag in ("error", "failure", "skipped") if case.find(tag) is not None), "pass")
            for case in self.suite
        ]
        self.suite.attrib.update(
            tests=str(len(outcomes)),
            errors=str(outcomes.count("error")),
            failures=str(outcomes.count("failure")),
            skipped=str(outcomes.count("skipped")),
        )
        with tempfile.TemporaryDirectory(dir=output.parent) as directory:
            pending = Path(directory) / output.name
            ElementTree.ElementTree(self.suite).write(pending, encoding="utf-8", xml_declaration=True)
            pending.replace(output)


def cases(suite):
    for test in suite:
        if isinstance(test, unittest.TestSuite):
            yield from cases(test)
        else:
            yield test


part, parts, junit, *names = sys.argv[1:]
tests = list(cases(unittest.defaultTestLoader.loadTestsFromNames(names)))
mine = tests[int(part) - 1::int(parts)]
runner = unittest.TextTestRunner(verbosity=2, resultclass=JUnitResult if junit else None)
result = runner.run(unittest.TestSuite(mine))
if junit:
    result.write(Path(junit))
sys.exit(not tests or not result.wasSuccessful())
' "$part" "$parts" "$junit" "$@"
