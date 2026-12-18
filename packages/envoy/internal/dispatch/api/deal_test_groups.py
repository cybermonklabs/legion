#!/usr/bin/env python3
"""Deal test_groups.bzl's GROUPS from the race legs' test logs, as its header says.

  packages/envoy/internal/dispatch/api/deal_test_groups.py \
    --list <file> --run <run id>=<dir> [--run <run id>=<dir> ...] --targets <seconds>,<seconds>

--list is the output of the package's race test binary run with `-test.list .`: every top-level
test the race legs can run. Each --run names one CI run and a directory holding that run's test
logs of api_test, api_group1_test and api_group2_test: from each of its bazel-bep-<job>-<leg>
artifacts, ordinary/testlogs/packages/envoy/internal/dispatch/api/<target>/
(.github/scripts/leg-evidence.sh). Each .../test.log under it is read for the time each top-level
test took. --targets are the modelled seconds the first two groups take;
the last group holds the rest. PLACED puts the heaviest tests in their groups before the deal.

It rewrites test_groups.bzl beside this file: the header, NO_DATABASE as the file holds it, and
GROUPS. A test in NO_DATABASE, or in the BUILD file's REPOSITORY_WALKS or MODULE_SOURCE_GUARDS, is
in no group. It prints each group's modelled time and size.
"""
import argparse
import re
import statistics
from pathlib import Path

HERE = Path(__file__).resolve().parent
SLOTS = 8
TEST = re.compile(r"^Test\w*$")
PAUSE = re.compile(r"^=== PAUSE (\S+)$")
RESULT = re.compile(r"^\s*--- (?:PASS|FAIL|SKIP): (\S+) \(([\d.]+)s\)")

# Tests a group must hold, each with the comment written above its name there.
PINNED = {
    "TestAPastTimeSearchAnswersTheSameWithTheSpecVectorStoredOnce": (2, [
        "# In group 2 (api_group2_test): this restore test runs the PostgreSQL 18 client.",
    ]),
    "TestARestoredDumpServesTheSameReads": (2, [
        "# In group 2 (api_group2_test): this restore test runs the PostgreSQL 18 client.",
    ]),
    "TestAnEditWhileItsOlderTextEmbedsNeverStoresTheOlderVector": (2, [
        "# In group 2 (api_group2_test): its check and the restore test's name the same unit.",
    ]),
}

# The heaviest tests, one to three a group, so that no leg holds two of the long chains: the
# search-at-a-cut oracle and the merge-base priority lists each hold their leg for minutes, and
# the search oracle, whose five kinds run beside each other for about a minute each, adds four to
# five minutes of the leg's slots; two in one leg end it last.
PLACED = {
    "TestASearchAtACutKeepsMainsWindowsAndAnswers": 1,
    "TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheFill": 1,
    "TestSearchAnswersMainsRowsOrderTotalAndReachable": 2,
    "TestAPriorityListAnswersAsTheMergeBaseAnswers": 2,
    "TestV2RouteTour": 2,
    "TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill": 3,
    "TestRepeatedInsertsCannotGrowADocumentPastWhatOneUploadMayHold": 3,
    "TestMeaningMessageArmUsesItsKindIndexForALargeProject": 3,
}

HEADER = '''"""The groups of //packages/envoy/internal/dispatch/api's top-level tests that run apart.

NO_DATABASE is the tests that open no database, run no command and read no checkout:
api_no_database_test runs them sandboxed, with no service, so its result is cached until one of its
inputs changes. A test belongs there only if it passes with no DISPATCH_TEST_DATABASE_URL, none of
its subtests skips without one, and neither its body nor a function it reaches runs a command
(os/exec) or reads the checkout (testcheckout). One of them reads a file no input declares:
TestDispatchQueuedPublishesStopWaitingAtExitDeadline reads /proc/net/tcp, the kernel's table of the
test's own sockets.

GROUPS are the race legs' groups, each as long as one leg. Each group but the last is a
go_test_part of the package with a -test.run of its names; the package's own go_test skips them
and NO_DATABASE, so it runs the last group, and a test added later lands there with no edit.
That skip is one argument of the test binary, and Linux refuses to start a process with an
argument over 128 KiB, so the last group holds most of the names. deal_test_groups.py, beside this
file, deals them from race times on the legs' runner, each test's mean over more than one run,
since one run's times swing with what runs beside them. A test's modelled time is a serial test's
time, or a parallel test's over the package's -parallel of 8, where a test with parallel subtests
weighs the sum of its outermost parallel subtests' own times. The heaviest tests are placed by
name (PLACED there), so no leg holds two of the long chains; the rest go heaviest first to the
first two groups while each fits under its group's target, and every other test to the last.
Each target is the modelled time that ends the three jobs together, at each leg's measured ratio
of time to modelled time and its job's own time outside the tests. The tests that read the whole
repository are in no group: they are REPOSITORY_WALKS of the package's BUILD.bazel.

{source}
"""
'''


def run_times(directory):
    """Each top-level test's slot time in one run's logs, and the tests that run in parallel.

    A test's slot time is the sum of its outermost parallel subtests' own times where it has any,
    since Go stops a test's clock when its function returns and its parallel subtests then wait
    for a slot; else the greater of its own time and its longest subtest's."""
    paused, elapsed = set(), {}
    for log in sorted(Path(directory).glob("**/test.log")):
        for line in log.read_text(encoding="utf-8", errors="replace").splitlines():
            line = line.replace("\x16", "")
            if match := PAUSE.match(line):
                paused.add(match.group(1))
            elif match := RESULT.match(line):
                name, secs = match.group(1), float(match.group(2))
                elapsed[name] = max(elapsed.get(name, 0.0), secs)
    slot, held = {}, {}
    for name, secs in elapsed.items():
        parts = name.split("/")
        slot[parts[0]] = max(slot.get(parts[0], 0.0), secs)
        if len(parts) < 2 or name not in paused:
            continue
        if any("/".join(parts[:depth]) in paused for depth in range(2, len(parts))):
            continue
        held[parts[0]] = held.get(parts[0], 0.0) + secs
    slot.update(held)
    parallel = {name for name in slot if name in paused or name in held}
    return slot, parallel


def listed(path):
    names = (line.strip() for line in Path(path).read_text().splitlines())
    return [name for name in names if TEST.match(name)]


def bzl_names(text, name, closing):
    match = re.search(name + r" = \[(.*?)" + closing, text, re.DOTALL)
    if not match:
        raise SystemExit(f"no {name} list")
    return re.findall(r'"(Test\w+)"', match.group(1))


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--list", required=True)
    parser.add_argument("--run", action="append", required=True)
    parser.add_argument("--targets", required=True)
    args = parser.parse_args()

    groups_file = HERE / "test_groups.bzl"
    build = (HERE / "BUILD.bazel").read_text()
    no_database = sorted(set(bzl_names(groups_file.read_text(), "NO_DATABASE", r"\n\]")))
    apart = set(no_database) | set(bzl_names(build, "REPOSITORY_WALKS", r"\]")) | set(
        bzl_names(build, "MODULE_SOURCE_GUARDS", r"\]"))
    every = listed(args.list)
    if missing := [name for name in no_database if name not in every]:
        raise SystemExit(f"NO_DATABASE names no test of the list: {missing}")
    names = [name for name in every if name not in apart]

    totals, counts, parallel, runs = {}, {}, set(), []
    for argument in args.run:
        run, directory = argument.split("=", 1)
        slot, marked = run_times(directory)
        if not slot:
            raise SystemExit(f"run {run}: {directory} holds no test.log with a top-level result")
        runs.append(run)
        parallel |= marked
        for name, secs in slot.items():
            totals[name] = totals.get(name, 0.0) + secs
            counts[name] = counts.get(name, 0) + 1
    mean = {name: totals[name] / counts[name] for name in totals}
    median = statistics.median(mean[name] for name in names if name in mean)

    def weight(name):
        if name not in mean:
            return median / SLOTS
        return mean[name] / SLOTS if name in parallel else mean[name]

    targets = dict(zip((1, 2), (float(value) for value in args.targets.split(","))))
    placed = {name: group for name, (group, _) in PINNED.items()} | PLACED
    load, dealt = {1: 0.0, 2: 0.0, 3: 0.0}, {1: [], 2: [], 3: []}
    for name, group in placed.items():
        if name not in names:
            raise SystemExit(f"{name} is placed in a group but is in no group's list")
        dealt[group].append(name)
        load[group] += weight(name)
    for name in sorted((n for n in names if n not in placed), key=lambda n: (-weight(n), n)):
        group = min((1, 2), key=lambda g: (load[g] / targets[g], g))
        if load[group] + weight(name) > targets[group]:
            group = 3
        dealt[group].append(name)
        load[group] += weight(name)

    runs_text = " and ".join(runs) if len(runs) < 3 else ", ".join(runs[:-1]) + " and " + runs[-1]
    source = (f"Times: each test's mean over the race legs of CI runs {runs_text}. The targets "
              f"are {targets[1]:.0f} and {targets[2]:.0f} s, and the last group holds the rest, "
              f"{load[3]:.0f} s.")
    wrapped, line = [], ""
    for word in source.split():
        if line and len(line) + 1 + len(word) > 100:
            wrapped.append(line)
            line = word
        else:
            line = f"{line} {word}" if line else word
    wrapped.append(line)

    def block(group_names, indent):
        lines = []
        for name in sorted(group_names):
            lines += [indent + comment + "\n" for comment in PINNED.get(name, (0, []))[1]]
            lines.append(f'{indent}"{name}",\n')
        return "".join(lines)

    text = HEADER.format(source="\n".join(wrapped))
    text += "\nNO_DATABASE = [\n" + block(no_database, "    ") + "]\n"
    groups = "".join("    [\n" + block(dealt[g], "        ") + "    ],\n" for g in dealt)
    text += "\nGROUPS = [\n" + groups + "]\n"
    groups_file.write_text(text)
    for group, members in dealt.items():
        print(f"group {group}: {load[group]:.0f} s modelled, {len(members)} tests")


if __name__ == "__main__":
    main()
