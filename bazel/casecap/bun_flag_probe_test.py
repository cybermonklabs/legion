"""The flag tables of casecap.bun_timeouts, held to what the pinned Bun's `bun test` does with each flag.

BunFlagTableTest holds the tables to the pinned Bun's help, but the help shows `=<val>` after a flag
of VALUE_FLAGS and after one of EQUALS_FLAGS alike. So this test runs the pinned Bun on a tree of
three test files, once or twice for each flag: a flag of VALUE_FLAGS takes the word after it as its
value, whatever that word is, a word that starts with `-` too; and one of EQUALS_FLAGS or
PLAIN_FLAGS leaves that word a filter. A new pinned Bun that moves a flag between those tables, or
whose flag of VALUE_FLAGS leaves a word that starts with `-` to be read as a flag, fails here, and
the change belongs in both readers (bun_timeouts.py and bazel/bun/case-timeout.sh).
"""

import json
import os
import shutil
import subprocess
import tempfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path
from unittest import TestCase, main

from casecap import bun_timeouts_test as reader_tests
from casecap.bun_timeouts import EQUALS_FLAGS, PLAIN_FLAGS, PRELOAD_FLAGS, UNREAD_FLAGS, VALUE_FLAGS

TESTS = frozenset(("pkg/a.test.ts", "pkg/sub/b.test.ts", "pkg/sub2/f.test.ts"))
SETUP = "pkg/setup.ts"
# The flags of EQUALS_FLAGS and PLAIN_FLAGS that no run here can probe, with why. Those of
# UNREAD_FLAGS (-h, --help, --test-worker and --changed) are not probed either: they pick the files
# in a way the readers do not judge, so a move of one changes nothing they count.
UNPROBED = {
    "--inspect-brk": "waits for a debugger before it runs any test",
    "--inspect-wait": "waits for a debugger before it runs any test",
    "--watch": "runs again on each change and never exits",
}
# A value for each flag of VALUE_FLAGS that FilesRunTest.VALUE_WORDS leaves out: the preloads take a
# file to load, --shard a value with which Bun still runs every test file here, and --cwd a
# directory that holds one of them.
OTHER_VALUES = {
    **{flag: ["./setup.ts"] for flag in PRELOAD_FLAGS},
    "--shard": ["1/1"],
    "--cwd": ["sub"],
}
# A word that starts with `-`. Read as a flag, it keeps Bun out of pkg/sub2, and Bun loads
# a.test.ts and sub/b.test.ts alone. Where a flag of VALUE_FLAGS takes it, Bun loads every test file,
# so the one run shows that the flag takes the next word, a word that starts with `-` too.
DASH = "--path-ignore-patterns=sub2"
# The flags of VALUE_FLAGS whose value Bun checks (a number, a choice, a file or directory that
# exists, a shard, or a test name pattern that a test must match): Bun exits with an error where one
# takes DASH as its value. So each also runs with a value of its kind, and its run with DASH must exit
# with an error: an exit 0 means that Bun read DASH as a flag and went on, or took it as a value it does
# not check, and either way the flag does not belong in this list.
CHECKED_VALUES = frozenset((
    "--console-depth", "--coverage-reporter", "--cwd", "--import", "--install", "--jsx-runtime", "--loader",
    "--max-concurrency", "--max-http-header-size", "--parallel-delay", "--port", "--preload", "--reporter",
    "--require", "--rerun-each", "--retry", "--seed", "--shard", "--test-name-pattern", "--timeout",
    "--unhandled-rejections", "-l", "-r", "-t",
))
# The words a flag of EQUALS_FLAGS or PLAIN_FLAGS needs before it to run: --update-timings writes
# the --timings file. (--check type checks the files first, which `// @ts-nocheck` lets pass.)
NEEDS = {"--update-timings": ["--timings=t.json"]}
# The longest one Bun run may take here; each one loads at most four small files.
RUN_SECONDS = 20


def bun_binary(case):
    bun = os.environ.get("BUN_BINARY") or shutil.which("bun")
    if not bun:
        if os.environ.get("TEST_SRCDIR"):
            case.fail("no bun on PATH: the test target names the pinned Bun as a tool")
        case.skipTest("no bun on PATH or in BUN_BINARY to probe")
    pinned = (Path(__file__).resolve().parents[2] / ".bun-version").read_text().strip()
    version = subprocess.run([bun, "--version"], capture_output=True, text=True, check=True).stdout.strip()
    case.assertEqual(version, pinned, f"{bun} is not the pinned Bun")
    return bun


def loaded_files(bun, words):
    """The files of a new tree that `bun test WORDS` loads from pkg/, and its exit code."""
    with tempfile.TemporaryDirectory(dir=os.environ.get("TEST_TMPDIR")) as root:
        log = Path(root, "loaded")
        log.touch()
        for rel in (*TESTS, SETUP):
            path = Path(root, rel)
            path.parent.mkdir(parents=True, exist_ok=True)
            text = (f'// @ts-nocheck\nimport {{ appendFileSync }} from "node:fs";\n'
                    f'appendFileSync(process.env.PROBE_LOG, {json.dumps(rel)} + "\\n");\n')
            if rel in TESTS:
                text += 'import { test } from "bun:test";\ntest("t", () => {});\n'
            path.write_text(text)
        Path(root, "pkg/package.json").write_text('{"name": "probe"}\n')
        env = {**os.environ, "PROBE_LOG": str(log)}
        try:
            done = subprocess.run([bun, "test", *words], cwd=Path(root, "pkg"), env=env, capture_output=True,
                                  text=True, timeout=RUN_SECONDS, stdin=subprocess.DEVNULL)
            code = done.returncode
        except subprocess.TimeoutExpired:
            code = "timeout"
        return code, frozenset(log.read_text().split())


READERS = "both readers (bazel/casecap/bun_timeouts.py and bazel/bun/case-timeout.sh)"


def advice(want, error, code, loaded):
    """What a wrong run of a case says to change. A run that took DASH as a value loads every test
    file; one that read DASH as a flag leaves out pkg/sub2."""
    if code == "timeout":
        return f"it did not end within {RUN_SECONDS} s, so the probe cannot tell how Bun reads the word: run it by hand"
    if error:
        if TESTS <= loaded:
            return ("CHECKED_VALUES says it exits with an error, but Bun took the word as a value it does not "
                    "check: take the flag out of CHECKED_VALUES in this file")
        return (f"CHECKED_VALUES says it exits with an error, but Bun read the word as a flag: change how {READERS} "
                "take a word that starts with -")
    if code != 0:
        return (f"the tables say it loads {sorted(want)}. Where Bun refused the next word as the flag's value, the "
                "flag takes a value that Bun checks: it belongs in VALUE_FLAGS and in CHECKED_VALUES in this file. "
                "Where Bun says the flag takes no value, move it to the table the pinned Bun reads it as")
    return (f"the tables say it loads {sorted(want)}: move the flag to the table the pinned Bun reads it as, or "
            f"change how {READERS} take a word that starts with -")


class BunFlagProbeTest(TestCase):
    def cases(self):
        """(name, words, want, error) for each probed flag. Where `error` is true, only an error exit is
        right, and `want` is not read; elsewhere `want` holds the files Bun loads where the tables are right."""
        values = {**reader_tests.FilesRunTest.VALUE_WORDS, **OTHER_VALUES}
        self.assertEqual(set(values), VALUE_FLAGS)
        self.assertLessEqual(CHECKED_VALUES, VALUE_FLAGS)
        cases = []
        for flag in sorted(VALUE_FLAGS):
            *before, value = values[flag]
            # Where the flag takes its value, Bun loads every test file (and a preload its setup
            # file); --cwd's value names pkg/sub, where Bun runs sub/b.test.ts alone.
            every = TESTS | {SETUP} if flag in PRELOAD_FLAGS else TESTS
            if flag in CHECKED_VALUES:
                want = {"pkg/sub/b.test.ts"} if flag == "--cwd" else every
                cases.append((f"{flag} takes the next word", [*before, flag, value], want, False))
            dash = "takes a next word that starts with - and refuses it" if flag in CHECKED_VALUES else (
                "takes a next word that starts with -")
            cases.append((f"{flag} {dash}", [*before, flag, DASH], every, flag in CHECKED_VALUES))
        self.assertLessEqual(UNPROBED.keys(), EQUALS_FLAGS | PLAIN_FLAGS)
        self.assertEqual(UNPROBED.keys() & UNREAD_FLAGS, set())
        self.assertLessEqual(NEEDS.keys(), EQUALS_FLAGS | PLAIN_FLAGS)
        for flag in sorted((EQUALS_FLAGS | PLAIN_FLAGS) - UNREAD_FLAGS - UNPROBED.keys()):
            # `2` stays a filter, which only sub2/f.test.ts holds; a number, as a flag that took a
            # number alone would take it.
            cases.append((f"{flag} leaves the next word", [*NEEDS.get(flag, []), flag, "2"],
                          {"pkg/sub2/f.test.ts"}, False))
        return cases

    def test_each_flag_takes_the_next_word_as_its_table_says(self):
        bun = bun_binary(self)
        cases = self.cases()
        self.assertEqual(len(cases), len(VALUE_FLAGS) + len(CHECKED_VALUES) + len(EQUALS_FLAGS | PLAIN_FLAGS)
                         - len((EQUALS_FLAGS | PLAIN_FLAGS) & UNREAD_FLAGS) - len(UNPROBED))
        with ThreadPoolExecutor(max_workers=4) as pool:
            runs = list(pool.map(lambda case: loaded_files(bun, case[1]), cases))
        wrong = [f"{name}: `bun test {' '.join(words)}` exited {code} and loaded {sorted(loaded)}; "
                 + advice(want, error, code, loaded)
                 for (name, words, want, error), (code, loaded) in zip(cases, runs, strict=True)
                 if not (code not in (0, "timeout") if error else code == 0 and loaded == want)]
        self.assertEqual(wrong, [], "each line ends with what to change")


if __name__ == "__main__":
    main()
