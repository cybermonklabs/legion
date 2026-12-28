#!/usr/bin/env python3
"""No slow test comes back: a test case over 60 s, or a raise of a test target's limit, fails.

`slow_tests.py cases [--bep FILE] [--exceptions FILE] DIR...` reads every test.xml under each DIR
(a bazel-testlogs tree, or ci's collected test-reports and failed-tests) and refuses each Go or Bun
case that took more than 60 s and that the exceptions file does not name, and each listed case that
took more than the seconds its row gives. With --bep, Bazel's build event file says which attempts
ran, which came from the cache and which tests never started. Exit status:
  0  every case it timed took 60 s or less, or no more than its row gives;
  1  it refused a case (the case is named);
  2  it refused nothing, but could not read everything it had to: a test.xml that does not parse or
     holds no case, an attempt that ran and left no test.xml, a build event file that ends inside an
     event, or no test.xml at all.

A Go top-level test's time is its <testsuite time> (RUN to PASS, its parallel subtests included)
when it never paused; when test.log shows `=== PAUSE <test>`, the suite time also counts the wait,
so its time is the longest <testcase time> in its suite. A top-level test that calls t.Parallel()
is so timed by its longest subtest, not by the wall time its parallel subtests take together.

check(), which bazel/test-inventory.sh runs, compares the tree with the change base and refuses: a
raise of a test target's size, timeout, deadline or shard_count; a raise of a --test_timeout value in
.bazelrc or a workflow; a new test target above 60 s; a row added to the exceptions file; and a raise
of a row's seconds. The one row a change may add is a move: it names, in its note, the row or target
it replaces, which the same change removes, and each removed row has one destination, with no more
seconds than the row it replaces.
"""

import argparse
import contextlib
import json
import os
import re
import subprocess
import sys
import xml.etree.ElementTree as ElementTree
from collections import defaultdict
from pathlib import Path

LIMIT = 60
EXCEPTIONS = "bazel/slow-tests.tsv"
SIZES = ("small", "medium", "large", "enormous")
TIMEOUTS = ("short", "moderate", "long", "eternal")
BAZEL_TIMEOUTS = (60, 300, 900, 3600)
TARGET = "-"  # the case column of a row that moves a target's own limit
MOVED = re.compile(r"moved from (//\S+)(?: (.+))?")
ATTEMPT_DIR = re.compile(r"run-\d+-shard-\d+-attempt-\d+|[0-9a-f]{64}|shard_\d+_of_\d+|run_\d+_of_\d+|test_attempts")
REPORT = re.compile(r"test\.xml|attempt_\d+\.xml")
MISSING_LOG = "test.log is missing, so it is read as paused: the longest case of its suite"


def read_rows(text, source):
    """{(label, case): (seconds, note)} of the exceptions file's text. seconds is the case's limit,
    None for a row that moves a target's own limit (case -)."""
    rows = {}
    for number, line in enumerate(text.splitlines(), 1):
        if not line.strip() or line.startswith("#"):
            continue
        fields = line.split("\t")
        if len(fields) != 4 or not re.fullmatch(r"//[^:\s]*:\S+", fields[0]) or not fields[1]:
            raise ValueError(f"{source}:{number}: expected label, case, seconds and note, separated by tabs")
        if fields[1] == TARGET and fields[2] != TARGET:
            raise ValueError(f"{source}:{number}: a row that moves a target's limit gives - for its seconds")
        if fields[1] != TARGET and not re.fullmatch(r"[1-9]\d*", fields[2]):
            raise ValueError(f"{source}:{number}: {fields[2]!r} is no whole number of seconds")
        if (fields[0], fields[1]) in rows:
            raise ValueError(f"{source}:{number}: {fields[0]} {fields[1]} is listed twice")
        rows[fields[0], fields[1]] = (None if fields[1] == TARGET else int(fields[2]), fields[3])
    return rows


def path_of(label):
    return label.removeprefix("//").replace(":", "/").lstrip("/")


def unshard(path):
    """A row of //pkg:name covers the parts //pkg:name_shard_<n> that split it, whichever part a case
    lands in at a commit."""
    return re.sub(r"_shard_\d+$", "", path)


def label_of(target):
    package, _, name = target.rpartition("/")
    return f"//{package}:{name}"


# The time check.

def seconds(element):
    if element.get("time") is None:
        raise ValueError(f"<{element.tag} name={element.get('name')!r}> has no time")
    return float(element.get("time"))


def go_times(root, log):
    """(case, seconds, how) for each top-level test of a stock rules_go test.xml."""
    paused = None
    for suite in root.iter("testsuite"):
        cases = suite.findall("testcase")
        if not cases:
            continue
        top = cases[0].get("name", "").split("/")[0]
        whole, longest = seconds(suite), max(map(seconds, cases))
        how = ""
        if whole > LIMIT and whole > longest:
            if paused is None:
                paused = read_paused(log)
            if paused is None:
                how = MISSING_LOG
                whole = longest
            elif top in paused:
                whole = longest
        yield top, whole, how


def read_paused(log):
    if not log.is_file():
        return None
    names = set()
    with log.open(errors="replace") as lines:
        for line in lines:
            line = line.lstrip("\x16").rstrip()
            if line.startswith("=== PAUSE "):
                names.add(line.removeprefix("=== PAUSE ").strip())
    return names


def bun_times(element, path=()):
    for child in element:
        if child.tag == "testsuite":
            yield from bun_times(child, (*path, child.get("name", "")))
        elif child.tag == "testcase":
            yield " > ".join((*path, child.get("name", ""))), seconds(child), ""


def case_times(xml):
    """('go' | 'bun' | 'bazel' | 'other', [(case, seconds, how)]) of one test.xml; ValueError where
    unreadable. Only Go and Bun cases are timed: Bazel's own report holds no case, and another
    runner's (Playwright's) is counted, not timed."""
    try:
        root = ElementTree.parse(xml).getroot()
    except (ElementTree.ParseError, OSError) as error:
        raise ValueError(f"{xml} does not parse: {error}") from error
    if root.get("name") == "bun test":
        return "bun", list(bun_times(root))
    cases = list(root.iter("testcase"))
    if any(case.get("duration") is not None for case in cases):
        return "bazel", []  # Bazel's own report for a runner that writes none: it times no case.
    if root.tag != "testsuites" or root.attrib:
        return "other", [(case.get("name", ""), 0.0, "") for case in cases]
    log = xml.with_suffix(".log") if xml.name != "test.xml" else xml.with_name("test.log")
    return "go", list(go_times(root, log))


def found_reports(dirs, bep=None):
    """({target path: [test.xml]}, {target path: [directory with test.log and no test.xml]}). A
    report at the same path under two of the directories is read once: ci copies each attempt into
    one of them. A directory that is absent is unreadable, except with a build event file, which
    counts the reports each target must have."""
    reports, bare, seen = defaultdict(list), defaultdict(list), set()
    for top in dirs:
        if not Path(top).is_dir():
            if not bep:
                raise ValueError(f"{top} is no directory")
            print(f"slow tests: {top} is no directory; {bep} says which reports each target must have")
            continue
        top = Path(top).resolve()
        for directory, subdirectories, files in os.walk(top):
            subdirectories[:] = [name for name in subdirectories if name != "test.outputs"]
            relative = Path(directory).relative_to(top)
            parts = relative.parts
            while parts and ATTEMPT_DIR.fullmatch(parts[-1]):
                parts = parts[:-1]
            target = "/".join(parts)
            for name in sorted(name for name in files if REPORT.fullmatch(name)):
                if (relative, name) in seen:
                    print(f"slow tests: {relative / name} is under two of the directories; read once")
                    continue
                seen.add((relative, name))
                reports[target].append(Path(directory, name))
            if "test.log" in files and "test.xml" not in files:
                bare[target].append(directory)
    return {target: paths for target, paths in reports.items() if paths}, bare


def read_bep(path):
    """({target path: [label, attempts, attempts that wrote test.xml, attempts from the cache]},
    [never started], whether the file ends inside an event)."""
    attempts, summaries, read, cut = {}, set(), 0, False
    with open(path) as events:
        for line in events:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                if line.endswith("\n"):
                    raise
                cut = True
                break
            read += 1
            try:
                if "testSummary" in event:
                    summaries.add(event["id"]["testSummary"]["label"])
                result = event.get("testResult")
                if result is None:
                    continue
                label = event["id"]["testResult"]["label"]
                wrote = any(output.get("name") == "test.xml" for output in result.get("testActionOutput") or [])
                cached = bool(result.get("cachedLocally") or (result.get("executionInfo") or {}).get("cachedRemotely"))
            except (AttributeError, KeyError, TypeError) as error:
                raise ValueError(f"{path}: event {read} is no build event Bazel writes ({error!r})") from error
            entry = attempts.setdefault(path_of(label), [label, 0, 0, 0])
            entry[1] += 1
            entry[2] += wrote
            entry[3] += cached
    if not read:
        raise ValueError(f"{path} holds no build event")
    started = {entry[0] for entry in attempts.values()}
    return attempts, sorted(summaries - started), cut


def judge(dirs, rows, bep=None):
    limits = {(unshard(path_of(label)), case): seconds for (label, case), (seconds, _) in rows.items() if case != TARGET}
    reports, bare = found_reports(dirs, bep)
    attempts, never, cut = read_bep(bep) if bep else ({}, [], False)
    refused, unreadable, kinds = [], [], defaultdict(int)
    timed = over = unknown = 0
    if cut:
        unreadable.append(f"{bep} ends inside an event: Bazel stopped before it wrote the rest, so the attempts "
                          "after it are unknown")
    if bep:
        for target, (label, ran, wrote, _) in sorted(attempts.items()):
            held = len(reports.get(target, ()))
            if wrote < ran:
                unreadable.append(f"{label}: {ran - wrote} of {ran} attempt(s) ran and left no test.xml")
            elif held < wrote:
                unreadable.append(f"{label}: Bazel names {wrote} test.xml, and the directories hold {held}")
        stale = sorted(set(reports) - set(attempts))
        if stale:
            print(f"slow tests: {len(stale)} target(s) have a test.xml here and no attempt in {bep}; "
                  f"not judged: {', '.join(stale[:5])}")
        reports = {target: paths for target, paths in reports.items() if target in attempts}
    unreadable.extend(f"{label_of(target)}: {directory} holds test.log and no test.xml"
                      for target, directories in sorted(bare.items()) if not bep or target in attempts
                      for directory in directories)
    cached_targets = 0
    for target, paths in sorted(reports.items()):
        label, ran, _, from_cache = attempts.get(target, (label_of(target), 0, 0, 0))
        cached_targets += from_cache > 0
        cached = (f" ({from_cache} of {ran} attempt(s) came from the cache: this job did not run it; the time is "
                  "its earlier run's)") if from_cache else ""
        target_cases = 0
        for xml in paths:
            try:
                kind, times = case_times(xml)
            except ValueError as error:
                unreadable.append(f"{label}: {error}")
                continue
            kinds[kind] += 1
            target_cases += len(times) or kind == "bazel"
            if not times and kind != "bazel":
                unreadable.append(f"{label}: {xml} holds no case")
                continue
            if kind in ("bazel", "other"):
                continue
            for case, took, how in times:
                timed += 1
                unknown += how == MISSING_LOG
                if took <= LIMIT:
                    if how:
                        print(f"slow tests: {label} {case}: {how} ({took:.1f} s)")
                    continue
                over += 1
                note = (f" ({how})" if how else "") + cached
                limit = limits.get((unshard(target), case))
                if limit is None:
                    refused.append(f"{label} {case} took {took:.1f} s, over {LIMIT} s, and {EXCEPTIONS} "
                                   f"does not name it: cut it to {LIMIT} s or less{note}")
                elif took > limit:
                    refused.append(f"{label} {case} took {took:.1f} s, over the {limit} s its row in {EXCEPTIONS} "
                                   f"gives: cut it to {limit} s or less{note}")
                else:
                    print(f"slow tests: {label} {case} took {took:.1f} s and is listed in {EXCEPTIONS} "
                          f"for {limit} s{note}")
        if target_cases == 0:
            unreadable.append(f"{label}: its test.xml holds no case")
    if not reports and not (bep and not attempts and not cut):
        unreadable.append(f"read no test.xml under {', '.join(map(str, dirs))}")
    annotate = "::error::" if os.environ.get("GITHUB_ACTIONS") == "true" else ""
    for line in refused:
        print(f"{annotate}slow test case: {line}")
    for line in unreadable:
        print(f"{annotate}slow tests UNREADABLE: {line}")
    if never:
        print(f"slow tests: {len(never)} test(s) never started, so none is judged: {', '.join(never[:10])}")
    print(f"slow tests: timed {timed} cases in {sum(kinds.values())} test.xml of {len(reports)} targets "
          f"(Go {kinds['go']}, Bun {kinds['bun']}; not timed: Bazel's own {kinds['bazel']}, other runners' {kinds['other']}); "
          f"{over} over {LIMIT} s, {len(refused)} refused, {len(unreadable)} unreadable, "
          f"{unknown} unknown (a parallel test whose suite took over {LIMIT} s and whose test.log is missing); "
          f"{cached_targets} target(s) with attempts from the cache, which this job did not run")
    return 1 if refused else 2 if unreadable else 0


# The static check.

def public_tests(graph):
    """Each test Bazel selects itself: not an inner test a wrapper runs (tagged manual and ci-inner or
    ci-service-inner, in a wrapper's data, service or test)."""
    internal = {"ci-inner", "ci-service-inner"}
    tags = {label: set(graph.values(label, "tags")) for label in graph.tests()}
    stack = [label for label, held in tags.items() if not internal & held]
    inners = set()
    while stack:
        label = stack.pop()
        kind = graph.rules[label].kind
        links = [] if internal & tags[label] else [("data", "ci-inner")]
        if kind == "timed_service_test":
            links.append(("service", "ci-service-inner"))
        elif kind == "service_test":
            links.append(("test", "ci-service-inner"))
        for attr, marker in links:
            for inner in graph.values(label, attr):
                if inner not in inners and {"manual", marker} <= tags.get(inner, set()):
                    inners.add(inner)
                    if marker == "ci-service-inner":
                        stack.append(inner)
    return sorted(tags.keys() - inners)


def budgets(graph, caps, problems):
    """{label: (size, timeout, seconds)} of each public test: seconds is the timeout's CI limit, or
    its deadline: tag where that is lower."""
    found = {}
    for label in public_tests(graph):
        size = (graph.values(label, "size") or ("medium",))[0]
        timeout = (graph.values(label, "timeout") or (None,))[0] or TIMEOUTS[SIZES.index(size)]
        deadlines = [tag.removeprefix("deadline:") for tag in graph.values(label, "tags") if tag.startswith("deadline:")]
        if size not in SIZES or timeout not in TIMEOUTS or not all(map(str.isdigit, deadlines)):
            problems.append(f"{label}: cannot read size {size}, timeout {timeout} or deadline {deadlines}")
            continue
        found[label] = (size, timeout, min([caps[TIMEOUTS.index(timeout)], *map(int, deadlines)]))
    return found


def above(budget):
    size, timeout, limit = budget
    return size != "small" or timeout != "short" or limit > LIMIT


def shard_counts(graph, labels, problems):
    """{label: shard_count} of the tests, 1 where it sets none."""
    found = {}
    for label in labels:
        value = graph.rules[label].attrs.get("shard_count", {"intValue": 0}).get("intValue")
        if type(value) is not int:
            problems.append(f"{label}: cannot read its shard_count")
            continue
        found[label] = max(1, value)
    return found


def timeout_caps(tree, problems):
    """The largest limit of each timeout category any --test_timeout in .bazelrc or a workflow sets,
    and Bazel's own where a command sets none."""
    caps = list(BAZEL_TIMEOUTS)
    for path in tree.paths():
        for line in (tree.read(path) or "").splitlines():
            if line.lstrip().startswith("#"):
                continue
            if path == ".bazelrc" and line.split()[:1] in (["import"], ["try-import"]):
                problems.append(f"{tree.name}:{path}: an rc import can set --test_timeout where this check does not read")
            line = re.sub(r"[\"'\\]", "", line)  # the shell joins --test_time"out" into one word
            for value in re.findall(r"--test_timeout(?:=|\s+)(\S+)", line):
                value = value.strip("\"'\\;")
                if not re.fullmatch(r"\d+(,\d+){3}|\d+", value):
                    problems.append(f"{tree.name}:{path}: --test_timeout {value} is no literal list of seconds")
                    continue
                pins = [int(pin) for pin in value.split(",")] * (4 if "," not in value else 1)
                caps = [max(pair) for pair in zip(caps, pins)]
    return caps


class Tree:
    """The working tree, or with a commit, the files git holds at it."""

    def __init__(self, commit=None):
        self.commit, self.name = commit, commit or "the tree"
        if commit and self.git("rev-parse", "--verify", "--quiet", f"{commit}^{{commit}}") is None:
            raise ValueError(f"git holds no commit {commit}, the change base")

    def git(self, *args):
        result = subprocess.run(["git", *args], capture_output=True, text=True, check=False)
        return result.stdout if result.returncode == 0 else None

    def read(self, path):
        if self.commit:
            return self.git("show", f"{self.commit}:{path}")
        return Path(path).read_text() if Path(path).is_file() else None

    def paths(self):
        listing = (self.git("ls-tree", "-r", "--name-only", self.commit, "--", ".github/workflows")
                   if self.commit else self.git("ls-files", "--", ".github/workflows")) or ""
        return [".bazelrc", *(path for path in listing.splitlines() if path.endswith((".yaml", ".yml")))]


def base_graph_at(base, scratch):
    """The rule graph of the change base, from a worktree of it that is removed afterwards."""
    from bazel_patterns import RuleGraph

    tree = Path(scratch).resolve() / "slow-tests-base"
    subprocess.run(["git", "worktree", "add", "--quiet", "--detach", str(tree), base], check=True, capture_output=True)
    try:
        with contextlib.chdir(tree):
            return RuleGraph.load(startup_flags=("--batch", f"--output_base={tree.parent / 'slow-tests-base-output'}"))
    finally:
        subprocess.run(["git", "worktree", "remove", "--force", str(tree)], check=False, capture_output=True)


def check(graph, base_graph, head=None, base=None):
    """The problems of the tree against the change base. base_graph None: no base to compare."""
    head = head or Tree()
    problems = []
    try:
        rows = read_rows(head.read(EXCEPTIONS) or "", EXCEPTIONS)
    except ValueError as error:
        return [str(error)]
    if base_graph is None or base is None:
        print("slow tests: comparison UNKNOWN (no change base); read the exceptions file only")
        return problems
    if not base_graph.tests():
        return ["comparison UNKNOWN: the change base's rule graph holds no test"]
    base_text = base.read(EXCEPTIONS)
    if base_text is None and base.read("bazel/slow_tests.py") is None:
        print(f"slow tests: the change base has no {EXCEPTIONS}; this change brings it, so its rows are its seed")
        base_rows = dict(rows)
    else:
        base_rows = read_rows(base_text or "", f"{base.name}:{EXCEPTIONS}")
    head_caps, base_caps = timeout_caps(head, problems), timeout_caps(base, problems)
    for category, new, old in zip(TIMEOUTS, head_caps, base_caps):
        if new > old:
            problems.append(f"the CI limit of {category} tests rose from {old} s to {new} s (--test_timeout)")
    now, before = budgets(graph, base_caps, problems), budgets(base_graph, base_caps, problems)
    for label in sorted(now.keys() & before.keys()):
        (size, timeout, limit), (old_size, old_timeout, old_limit) = now[label], before[label]
        if SIZES.index(size) > SIZES.index(old_size):
            problems.append(f"{label}: size rose from {old_size} to {size}")
        if TIMEOUTS.index(timeout) > TIMEOUTS.index(old_timeout):
            problems.append(f"{label}: timeout rose from {old_timeout} to {timeout}")
        elif limit > old_limit:
            problems.append(f"{label}: its limit rose from {old_limit} s to {limit} s (deadline: tag)")
    shards, old_shards = shard_counts(graph, now, problems), shard_counts(base_graph, before, problems)
    for label, count in sorted(shards.items()):
        if count > old_shards.get(label, 1):
            problems.append(f"{label}: shard_count rose from {old_shards.get(label, 1)} to {count}; each shard "
                            "gets the whole limit, so use no more shards than the change base")
    moved = set()
    for (label, case), (seconds, note) in sorted(rows.items()):
        if (label, case) in base_rows:
            old = base_rows[label, case][0]
            if seconds is not None and old is not None and seconds > old:
                problems.append(f"{EXCEPTIONS}: {label} {case}: its limit rose from {old} s to {seconds} s; no "
                                "change may raise a row's limit")
            continue
        match = MOVED.fullmatch(note)
        source = (match.group(1), TARGET if case == TARGET else match.group(2) or TARGET) if match else None
        if source is None or source in moved:
            problems.append(f"{EXCEPTIONS}: {label} {case} is a row added after the change base; no change "
                            f"may add one (cut the {'target' if case == TARGET else 'case'} to {LIMIT} s), "
                            "except a move, whose note reads `moved from <label> <case>` once per removed row")
            continue
        moved.add(source)
        if case == TARGET:
            old = before.get(source[0])
            if old is None or not above(old) or (source[0] in now and above(now[source[0]])):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, which is no test above {LIMIT} s "
                                "at the change base that this change removes or cuts")
            elif label in now and (SIZES.index(now[label][0]) > SIZES.index(old[0]) or now[label][2] > old[2]):
                problems.append(f"{EXCEPTIONS}: {label} ({now[label][0]}, {now[label][2]} s) is above "
                                f"{source[0]} ({old[0]}, {old[2]} s), the target it moves from")
        elif source not in base_rows.keys() - rows.keys():
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}, which is no row of "
                            "the change base that this change removes")
        elif base_rows[source][0] is None or seconds > base_rows[source][0]:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves with {seconds} s, above the limit of "
                            f"{' '.join(source)}")
    for label in sorted(now.keys() - before.keys()):
        if above(now[label]) and ((label, TARGET) not in rows or (label, TARGET) in base_rows):
            size, timeout, limit = now[label]
            problems.append(f"{label}: a new test above {LIMIT} s ({size}, {timeout}, {limit} s): make it "
                            f'size = "small" with timeout "short", or move a test\'s limit in {EXCEPTIONS}')
    return problems


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n")[1], formatter_class=argparse.RawDescriptionHelpFormatter)
    commands = parser.add_subparsers(dest="command", required=True)
    cases = commands.add_parser("cases", help="time each case in the test.xml under DIR")
    cases.add_argument("dirs", nargs="+", metavar="DIR")
    cases.add_argument("--bep", help="Bazel's --build_event_json_file of the run")
    cases.add_argument("--exceptions", default=Path(__file__).resolve().parent / "slow-tests.tsv")
    args = parser.parse_args()
    try:
        rows = read_rows(Path(args.exceptions).read_text(), args.exceptions)
        return judge(args.dirs, rows, args.bep)
    except (OSError, ValueError) as error:
        print(f"slow tests UNREADABLE: {error}")
        return 2


if __name__ == "__main__":
    sys.exit(main())
