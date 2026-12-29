#!/usr/bin/env python3
"""No slow test comes back: a test case over 60 s, or a raise of a test target's limit, fails.

`slow_tests.py cases [--bep FILE] [--exceptions FILE] DIR...` reads every test.xml under each DIR
(a bazel-testlogs tree, or ci's collected test-reports and failed-tests) and refuses each Go or Bun
case that took more than 60 s and that the exceptions file does not name, and each listed case that
took more than the seconds its row gives. With --bep, Bazel's build event file says which attempts
ran, which came from the cache and which tests never started. Each case counts once per target, at
its slowest report. An attempt with no case of the runner to time (Bazel's own report, as for an
sh_test, a report with no case, or none) is judged by its attempt time from --bep. In a target Bazel
failed, an attempt that failed itself is named, not judged. Exit status:
  0  every case it timed took 60 s or less, or no more than its row gives;
  1  it refused a case (the case is named);
  2  it refused nothing, but could not read everything it had to: a test.xml that does not parse,
     holds no case or gives a time that is no finite number of seconds; an attempt that ran and left
     no test.xml; a target that timed out with Bazel's own report alone; a build event file without
     Bazel's last event; or no test.xml at all.

A test.xml is rules_go's where its root is a bare <testsuites> and each <testsuite> is one rules_go
writes: a child of the root, named <package>.<test> for a top-level test named as Go names a test
function, holding that test's own case and its subtests', of class path.Base(<package>). Another report (pytest's, say) is
read case by case; in one that holds both kinds of suite, which no runner writes, each is read by its
kind. A Go
top-level test's time is its <testsuite time> (RUN to PASS, its parallel subtests included) when it
never paused; when test.log shows `=== PAUSE <test>`, the suite time also counts the wait, so its
time is the longest <testcase time> in its suite. test.log is read as Go's test2json cuts and reads
it: once a line of Go's own framing (=== RUN and the like) comes framed with ^V (the -test.v=test2json
that rules_go passes), only framed lines are Go's, since a test's own output can print the same text;
and a pause counts only while its test runs, in its last run. A top-level test that calls t.Parallel()
is so timed by its longest subtest, not by the wall time its parallel subtests take together. ci
keeps no test.log of a passing attempt, and a log can be lost. Without it, no pause can be read, so
the test keeps its suite time: no reading of the report alone tells a pause from time a serial test
spent that Go did not time (writing its output after its timer stopped, say).

check(), which bazel/test-inventory.sh runs, compares the tree with the change base and refuses: a
raise of a test target's size, timeout or shard_count (a deadline: tag counts for nothing); a raise
of a --test_timeout value as written in .bazelrc or a workflow; a new or changed rc import or
--bazelrc; a new test target above 60 s, or one that ci's test step starts to run (its manual tag
gone, or its size now small); a move from a test whose limit a test moved to another package at the
same report path keeps; a row added to the exceptions file; a row that names a _shard_<n>
part; a raise of a row's seconds; and a kept row of a case that now covers a test it did not cover,
since `cases` finds a case's row by its test's label, or without --bep by the label it rebuilds
from the report path. The one row a change may add is a move: it names, in its note, the row or
target it replaces, which the same change removes, and each removed row has one destination, with
no more seconds than the row it replaces. The row of a new target covers its _shard_<n> parts too,
one for each further target above 60 s that the same change removes or cuts, by report path. A test
that ci's test step runs is lifted only by a move from a test that ci ran at the change base, and a
part only by one that ci ran.
The static check also accepts the exact native Envoy refill declaration under its shared
budget exception. That exception requires no row in this file.
"""

import argparse
import hashlib
import contextlib
import json
import math
import os
import re
import subprocess
import sys
import unicodedata
import xml.etree.ElementTree as ElementTree
from collections import Counter, defaultdict
from pathlib import Path
from urllib.parse import unquote, urlsplit

LIMIT = 60
EXCEPTIONS = "bazel/slow-tests.tsv"
SIZES = ("small", "medium", "large", "enormous")
TIMEOUTS = ("short", "moderate", "long", "eternal")
BAZEL_TIMEOUTS = (60, 300, 900, 3600)
TARGET = "-"  # the case column of a row that moves a target's own limit
WHOLE = "*"  # the case column of a row for the time of a target whose test.xml holds no case
MOVED = re.compile(r"moved from (//\S+)(?: (.+))?")
ATTEMPT_DIR = re.compile(r"run-\d+-shard-\d+-attempt-\d+|[0-9a-f]{64}|shard_\d+_of_\d+|run_\d+_of_\d+|test_attempts")
REPORT = re.compile(r"test\.xml|attempt_\d+\.xml")
LOG = re.compile(r"test\.log|attempt_\d+\.log")  # its path shows the layout too
MISSING_LOG = "test.log is missing, so a pause cannot be read: its suite time"
SHARD_PART = r"_shard_\d+$"
CACHED = " (a cached result: this job did not run it; the time is its earlier run's)"


def read_rows(text, source):
    """{(label, case): (seconds, note)} of the exceptions file's text. seconds is the case's limit,
    None for a row that moves a target's own limit (case -)."""
    rows, spellings = {}, {}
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
        if re.search(SHARD_PART, fields[0]):
            raise ValueError(f"{source}:{number}: {fields[0]} names one part of a split target; a row names "
                             "the target itself, and covers each of its _shard_<n> parts")
        if (fields[0], fields[1]) in rows:
            raise ValueError(f"{source}:{number}: {fields[0]} {fields[1]} is listed twice")
        other = spellings.setdefault(path_of(fields[0]), fields[0])
        if other != fields[0]:
            raise ValueError(f"{source}:{number}: {fields[0]} and {other} name one report path; a report "
                             "without a build event file cannot tell them apart, so list one of them")
        rows[fields[0], fields[1]] = (None if fields[1] == TARGET else int(fields[2]), fields[3])
    return rows


def path_of(label):
    return label.removeprefix("//").replace(":", "/").lstrip("/")


def unshard(path):
    """A row of //pkg:name covers the parts //pkg:name_shard_<n> that split it, whichever part a case
    lands in at a commit. read_rows refuses a row that names a part, so both checks use one rule."""
    return re.sub(SHARD_PART, "", path)


def label_of(target):
    package, _, name = target.rpartition("/")
    return f"//{package}:{name}"


def rebuilt(tests):
    """{label: {report path: test}} as cases without --bep finds rows: it rebuilds a report's label from
    its path (//pkg/sub:x for pkg/sub/x, however the test spells it), so a row of a case covers the test
    at each report path that rebuilds to the row's label."""
    found = defaultdict(dict)
    for name in tests:
        found[unshard(label_of(path_of(name)))][unshard(path_of(name))] = unshard(name)
    return found


# The time check.

def seconds(element):
    text = element.get("time")
    try:
        value = float(text)
    except (TypeError, ValueError):
        value = None
    if value is None or not math.isfinite(value) or value < 0:
        raise ValueError(f"<{element.tag} name={element.get('name')!r}> has time {text!r}, no finite number "
                         "of seconds")
    return value


def go_times(suites, log, threshold=LIMIT):
    """(case, seconds, how) for each top-level test of the suites of a stock rules_go test.xml."""
    paused, read = None, False
    for suite in suites:
        cases = [case for case in suite.findall("testcase")  # a skipped case with no time did not run
                 if not (case.get("time") is None and case.find("skipped") is not None)]
        if not cases:
            continue
        top, timed = cases[0].get("name", "").split("/")[0], []
        for case in cases:
            try:
                timed.append(seconds(case))
            except ValueError as error:
                yield case.get("name", top), None, str(error)  # the other cases are still timed
        try:
            whole = seconds(suite)
        except ValueError as error:
            yield top, None, str(error)
            whole = None
        if not timed:
            continue  # no case of it has a time (each is named above); its suite time may include a pause
        longest = max(timed)
        whole = longest if whole is None else whole
        how = ""
        if whole > threshold and whole > longest:
            if not read:
                paused, read = read_paused(log), True
            if paused is not None:
                whole = longest if top in paused else whole
            else:  # no log: no pause can be read, so its suite time stands
                how = MISSING_LOG
        yield top, whole, how


GO_FRAMES = ("=== RUN   ", "=== PAUSE ", "=== CONT  ", "=== NAME  ", "=== PASS  ", "=== FAIL  ", "=== SKIP  ",
             "=== ATTR  ", "=== ARTIFACTS ")  # Go's cmd/internal/test2json: updates
GO_REPORTS = ("--- PASS: ", "--- FAIL: ", "--- SKIP: ", "--- BENCH: ")  # and reports, which may be indented
GO_BUFFER = 4096  # test2json's input buffer (inBuffer): a line that does not fit is cut into parts
GO_EOL = re.compile(rb"[\n\x16\x1b]")


def go_lines(data):
    """Each piece of test output as Go's test2json cuts it (lineBuffer.write, all output in one write), with
    whether test2json reads it as a line (handleInputLine); a part of a long line is output, never framing.
    A line ends at \\n, and before an unescaped ^V that does not begin the buffer's rest (indexEOL); a line
    that does not fit the buffer, and output without its end, is cut into parts."""
    buffer, at, mid, escaped = b"", 0, False, False
    while at < len(data):
        buffer, at = buffer + data[at:at + GO_BUFFER - len(buffer)], at + GO_BUFFER - len(buffer)
        start = 0
        while start < len(buffer):
            end, width, escaped = go_eol(buffer, start, escaped)
            if end < 0:
                tab = buffer.find(b"\t", start)
                if not mid and tab >= 0 and go_benchmark(buffer[start:tab].rstrip(b" ")):
                    yield buffer[start:tab + 1], False
                    mid, start = True, tab + 1
                break
            yield buffer[start:end + width], not mid
            mid, start = False, end + width
        if start == 0 and len(buffer) == GO_BUFFER:
            cut = go_utf8_cut(buffer)
            yield buffer[:cut], False
            buffer, mid = buffer[cut:], True
        else:
            buffer = buffer[start:]
    if buffer:
        yield buffer, False


def go_eol(buffer, start, escaped):
    """test2json's lineBuffer.indexEOL from start: (where the line ends or -1, the width of its end, escaped)."""
    at = start
    while at < len(buffer):
        if escaped:  # ^[ escapes the next byte, unless that is a \n
            if buffer[at] == 0x0A:
                return at, 1, escaped
            escaped, at = False, at + 1
            continue
        found = GO_EOL.search(buffer, at)
        if not found:
            break
        at = found.start()
        if buffer[at] == 0x0A:
            return at, 1, escaped
        if buffer[at] == 0x1B:
            escaped = True
        elif at > start:
            return at, 0, escaped
        at += 1
    return -1, 0, escaped


def go_benchmark(name):
    """test2json's isBenchmarkName."""
    rest = name.removeprefix(b"Benchmark")
    return rest != name and (not rest or unicodedata.category(rest.decode(errors="replace")[0]) != "Ll")


def go_utf8_cut(buffer):
    """test2json's trimUTF8: the length of buffer without a UTF-8 sequence its end cuts."""
    for back in range(1, min(4, len(buffer) + 1)):
        byte = buffer[-back]
        if byte & 0xC0 != 0x80:
            if (byte & 0xE0 == 0xC0 and back < 2 or byte & 0xF0 == 0xE0 and back < 3
                    or byte & 0xF8 == 0xF0 and back < 4):
                return len(buffer) - back
            break
    return len(buffer)


def go_frame(line):
    """Whether Go's test2json reads the line, without its ^V, as test framing."""
    trim = line.removesuffix("\n").removesuffix("\r")
    if trim in ("PASS", "FAIL", "=== NAME") or trim.startswith("FAIL\t") or line.startswith(GO_FRAMES):
        return True
    while line.startswith("    "):
        line = line[4:]
    return line.startswith(GO_REPORTS)


def read_paused(log):
    """The top-level tests that test.log shows paused, as Go's test2json splits and reads it, or None
    without the log. Once a framing line comes framed with ^V (Go writes its own lines so under
    -test.v=test2json), a line without ^V is the test's own output; before that, a plain framing line is
    Go's, as in `go test -v` output. A pause counts only between its test's RUN and its report (--- PASS
    and the like), as Go writes them, and only in its last run, the one rules_go's report times."""
    if not log.is_file():
        return None
    names, running, framed = set(), set(), False
    for raw, whole in go_lines(log.read_bytes()):
        mark = raw.startswith(b"\x16")
        if not whole or (framed and not mark):
            continue
        line = raw[mark:].decode(errors="replace")
        if not go_frame(line):
            continue
        framed |= mark
        action, _, name = line[len("=== "):].partition(" ") if line.startswith("=== ") else ("", "", "")
        if action == "RUN":  # under -test.count, the report holds the last run of a test: so does names
            running.add(name.strip())
            names.discard(name.strip())
        elif action == "PAUSE" and name.strip() in running:
            names.add(name.strip())
        elif line.startswith(GO_REPORTS[:3]):  # --- PASS: <test> (<seconds>s), not indented, ends a top-level test
            running.discard(line[len("--- PASS: "):].partition(" (")[0].strip())
    return names


def suite_cases(start):
    """(suite names, testcase) for each testcase below the children of start, in document order: each
    testsuite on the way adds its name. Iterative, so no nesting depth stops it."""
    pending = [(child, ()) for child in reversed(list(start))]
    while pending:
        element, path = pending.pop()
        if element.tag == "testsuite":
            pending.extend((child, (*path, element.get("name", ""))) for child in reversed(list(element)))
        elif element.tag == "testcase":
            yield path, element


def bun_times(start, skip=frozenset()):
    for path, case in suite_cases(start):
        if id(case) in skip or case.get("time") is None and case.find("skipped") is not None:
            continue  # a skipped case with no time did not run
        name = " > ".join((*path, case.get("name", "")))
        try:
            yield name, seconds(case), ""
        except ValueError as error:
            yield name, None, str(error)  # the other cases are still timed


GO_TEST = re.compile(r"(?:Test|Example|Fuzz|Benchmark)(?:(?![a-z])\w+)?")  # a Go test function's name


def go_base(path):
    """Go's path.Base."""
    return "." if not path else path.rstrip("/").rpartition("/")[2] or "/"


def rules_go_suite(suite, root):
    """Whether a testsuite of root is one that rules_go writes (go/tools/bzltestutil/xml.go, toXML), or
    None for one without a case or a suite: a suite of the root, holding no suite, for one top-level test,
    named <package>.<test> for a test that Go names, with the test's own case and its subtests', each of
    class path.Base(<package>). go_times charges the suite's time to that test, so another runner's suite
    (pytest's, of several tests, whose names may hold a / or look like Go's) is read case by case."""
    cases, nested = suite.findall("testcase"), suite.find("testsuite") is not None
    if not cases and not nested:
        return None
    if nested or not cases or not any(child is suite for child in root):
        return False
    top = cases[0].get("name", "").split("/")[0]
    package = suite.get("name", "").removesuffix(f".{top}")
    return (GO_TEST.fullmatch(top) is not None and package != suite.get("name", "")
            and any(case.get("name") == top for case in cases)
            and all(case.get("name", "").split("/")[0] == top and case.get("classname") == go_base(package)
                    for case in cases))


def case_times(xml, threshold=LIMIT):
    """('go' | 'bun' | 'bazel' | 'other', [(case, seconds, how)]) of one test.xml; ValueError where
    unreadable. Bazel's own report holds no case of the runner, so it is not timed. Another runner's
    (Playwright's) cases are timed like Bun's: <suite> > ... > <case>, by each testcase's time."""
    try:
        root = ElementTree.parse(xml).getroot()
    except (ElementTree.ParseError, OSError, LookupError, UnicodeError) as error:
        raise ValueError(f"{xml} does not parse: {error!r}") from error
    if root.get("name") == "bun test":
        return "bun", list(bun_times(root))
    cases, suites = list(root.iter("testcase")), list(root.iter("testsuite"))
    if (len(cases) == len(suites) == 1 and cases[0].get("duration") is not None
            and cases[0].get("name") == suites[0].get("name")):
        return "bazel", []  # Bazel's own report for a runner that writes none: one case named as its suite.
    kinds = {rules_go_suite(suite, root) for suite in root.iter("testsuite")} - {None}
    if root.tag != "testsuites" or root.attrib or kinds == {False}:
        return "other", list(bun_times([root] if root.tag == "testsuite" else root))  # Playwright's or pytest's, say
    log = xml.with_suffix(".log") if xml.name != "test.xml" else xml.with_name("test.log")
    if kinds == {True, False}:  # no runner writes both: each suite is read as its own runner's
        suites, cases = rules_go_part(root)
        return "mixed", [*go_times(suites, log, threshold), *bun_times(root, cases)]
    return "go", list(go_times(root.findall("testsuite"), log, threshold))


def rules_go_part(root):
    """The suites of a report that rules_go writes, and the ids of their cases."""
    suites = [suite for suite in root.findall("testsuite") if rules_go_suite(suite, root)]
    return suites, {id(case) for suite in suites for case in suite.findall("testcase")}


def failed_cases(xml, kind):
    """The cases of one test.xml, which case_times has read, that hold a failure or an error, named as
    case_times names them (a Go case by its own name; another runner's as <suite> > ... > <case>); None
    for Bazel's own report, which holds no case of the runner."""
    if kind == "bazel":
        return None
    try:
        root = ElementTree.parse(xml).getroot()
    except (ElementTree.ParseError, OSError, LookupError, UnicodeError, ValueError):
        return []

    failed = lambda case: any(child.tag in ("failure", "error") for child in case)
    if kind == "go":  # each testcase of each testsuite, at any depth, as go_times reads them
        return [case.get("name", "") for suite in root.iter("testsuite") for case in suite.findall("testcase")
                if failed(case)]
    suites, cases = rules_go_part(root) if kind == "mixed" else ([], set())
    start = root if kind in ("bun", "mixed") or root.tag != "testsuite" else [root]  # where case_times starts bun_times
    return ([case.get("name", "") for suite in suites for case in suite.findall("testcase") if failed(case)]
            + [" > ".join((*path, case.get("name", ""))) for path, case in suite_cases(start)
               if id(case) not in cases and failed(case)])


def found_reports(dirs, bep=None, targets=None):
    """({target path: {(report path below its directory, layout, directory or None): [each copy]}},
    {target path: [(directory with test.log and no test.xml, layout)]}). Each directory's layout comes
    from its own reports and logs (layout_of): the target's paths there, else every path there; another
    directory may hold another tree. A directory that ci's collector filled (collected_by_ci) shows
    ci's layout too. With targets, the target paths a build event file names, another target's stale
    paths show nothing. ci copies each attempt's report into one of the directories, so a report at the
    same path under two ci directories is one report; each copy is read, and the slower time of each
    case counts. In another layout each directory's report is its own. A directory that is absent is
    unreadable, except with a build event file, which counts the reports each target must have."""
    reports, bare = defaultdict(lambda: defaultdict(list)), defaultdict(list)
    for top in dirs:
        if not Path(top).is_dir():
            if not bep:
                raise ValueError(f"{top} is no directory")
            print(f"slow tests: {top} is no directory; {bep} says which reports each target must have")
            continue
        top = Path(top).resolve()
        found, logs, seen = defaultdict(list), defaultdict(list), defaultdict(list)
        for directory, subdirectories, files in os.walk(top):
            subdirectories[:] = [name for name in subdirectories if name != "test.outputs"]
            relative = Path(directory).relative_to(top)
            parts = relative.parts
            while parts and ATTEMPT_DIR.fullmatch(parts[-1]):
                parts = parts[:-1]
            target, below = "/".join(parts), Path(*relative.parts[len(parts):])
            for name in sorted(files):
                if REPORT.fullmatch(name):
                    found[target].append((str(relative / name), Path(directory, name)))
                if REPORT.fullmatch(name) or LOG.fullmatch(name):
                    seen[target].append(str(below / name))
            if "test.log" in files and "test.xml" not in files:
                logs[target].append(directory)
        collected = collected_by_ci(top)
        everywhere = layout_of([path for target, paths in seen.items() if targets is None or target in targets
                                for path in paths], collected)
        for target in set(found) | set(logs):
            layout = layout_of(seen[target], collected) if shows_layout(seen[target]) else everywhere
            for report, xml in found[target]:
                reports[target][(report, layout, None if layout == "ci" else str(top))].append(xml)
            bare[target] += [(directory, layout) for directory in logs[target]]
    return {target: dict(found) for target, found in reports.items() if found}, bare


COLLECTOR_DIRS = ("failed-tests", "test-reports")  # the directories ci's collector fills, below its BEP_DIR


def collected_by_ci(top):
    """Whether ci's collector filled the directory: one of the two it fills (.github/workflows/ci.yaml,
    `root = dest / ...`), beside the test-xml-index.json it writes there. The index's entries are not
    read: identical reports share a cache address, so one entry may stand for copies in both. A raw
    directory beside the index has another name and keeps its own layout."""
    return top.name in COLLECTOR_DIRS and (top.parent / "test-xml-index.json").is_file()


def read_bep(path):
    """({target path: {label, keys, cached, results, final}}, [never started], whether the file holds
    Bazel's last event, whether Bazel ended with exit 4: no test in what the caller selected). keys counts
    the results of each (run, shard, attempt), one per configuration, and cached those from the cache;
    results holds each result's attempt, configuration, whether it wrote a test.xml, the file its file://
    URI names (the exact report of that result in raw bazel-testlogs; None for the remote cache's), its
    status and time;
    final maps each configuration to the target's summary status."""
    attempts, summaries, read, last, no_tests = {}, defaultdict(dict), 0, False, False
    with open(path) as events:
        for line in events:
            try:
                event = json.loads(line)
            except json.JSONDecodeError:
                if line.endswith("\n"):
                    raise
                last = False
                break
            read += 1
            try:
                last = event.get("lastMessage") is True
                if "buildFinished" in event.get("id", {}):
                    code = (event.get("finished") or {}).get("exitCode") or {}
                    no_tests = code.get("name") == "NO_TESTS_FOUND" or code.get("code") == 4
                if "testSummary" in event.get("id", {}):  # an aborted summary has no status: not failed
                    ids = event["id"]["testSummary"]
                    summaries[ids["label"]][(ids.get("configuration") or {}).get("id", "")] = \
                        (event.get("testSummary") or {}).get("overallStatus", "")
                result = event.get("testResult")
                if result is None:
                    continue
                ids = event["id"]["testResult"]
                label, key = ids["label"], tuple(int(ids.get(field, 0)) for field in ("run", "shard", "attempt"))
                config = (ids.get("configuration") or {}).get("id", "")
                outputs = [output for output in result.get("testActionOutput") or [] if output.get("name") == "test.xml"]
                wrote, xml = bool(outputs), next(filter(None, (local_file(output.get("uri")) for output in outputs)), None)
                cached = bool(result.get("cachedLocally") or (result.get("executionInfo") or {}).get("cachedRemotely"))
                millis = result.get("testAttemptDurationMillis")
                if millis is not None and (isinstance(millis, bool) or not re.fullmatch(r"\d{1,18}", str(millis))):
                    raise ValueError(f"testAttemptDurationMillis {millis!r} is no whole number of milliseconds")
            except (AttributeError, KeyError, TypeError, ValueError) as error:
                raise ValueError(f"{path}: event {read} is no build event Bazel writes ({error!r})") from error
            entry = attempts.setdefault(path_of(label), {"label": label, "keys": Counter(), "cached": Counter(),
                                                         "results": [], "final": {}})
            entry["keys"][key] += 1
            entry["cached"][key] += cached
            entry["results"].append({"key": key, "config": config, "wrote": wrote, "status": result.get("status", ""),
                                     "millis": None if millis is None else int(millis), "xml": xml,
                                     "hash": hashlib.sha256(config.encode()).hexdigest()})  # ci's report path names it
    if not read:
        raise ValueError(f"{path} holds no build event")
    for entry in attempts.values():
        entry["final"] = summaries.get(entry["label"], {})
    started = {entry["label"] for entry in attempts.values()}
    never = [label + (f" ({'/'.join(given)})" if (given := sorted(set(summaries[label].values()) - NO_STATUS)) else "")
             for label in sorted(set(summaries) - started)]  # FAILED_TO_BUILD, say
    return attempts, never, last, no_tests


def local_file(uri):
    """The real path of the file a file:// URI names, or None for another URI (bytestream://, the remote
    cache's): ci's collector copies such a report, so the copy's path is no URI's."""
    parsed = urlsplit(uri if isinstance(uri, str) else "")
    return os.path.realpath(unquote(parsed.path)) if parsed.scheme == "file" and not parsed.netloc and parsed.path else None


def uri_owners(results, paths):
    """The indices of the results whose file:// URI names one of the paths: in raw bazel-testlogs, the
    results that wrote that very file. None of ci's collected copies is a file a URI names."""
    uris = {result["xml"] for result in results if result["xml"]}
    files = {os.path.realpath(path) for path in paths} if uris else set()
    return [index for index, result in enumerate(results) if result["xml"] in files]


def within(path, target):
    """The part of a report's path below its target's directory: no other directory name says its attempt."""
    text, marker = str(path), f"{target}/"
    at = text.rfind(f"/{marker}")
    return text[at + len(marker) + 1:] if at >= 0 else text[len(marker):] if text.startswith(marker) else text


CI_PATH = re.compile(r"(?:^|/)(?:run-\d+-shard-\d+-attempt-\d+|[0-9a-f]{64})(?:/|$)")
RAW_PATH = re.compile(r"(?:^|/)(?:test_attempts/attempt_\d+\.(?:xml|log)$|shard_\d+_of_\d+/|run_\d+_of_\d+/)")


def shows_layout(paths):
    return any(CI_PATH.search(path) or RAW_PATH.search(path) for path in paths)


def layout_of(paths, collected=False):
    """'ci' or 'raw' where the report and log paths (below their targets) show that layout alone, else
    None; collected: ci's collector filled the directory. ci's collector (.github/workflows/ci.yaml)
    writes the first attempt of run 1, shard 1 at the bare path and each other attempt under
    run-<r>-shard-<s>-attempt-<a>, or under the configuration's digest; raw bazel-testlogs hold the last
    attempt at the bare path, earlier ones under test_attempts/, and shards and runs under
    shard_<n>_of_<m>/ and run_<n>_of_<m>/."""
    ci = collected or any(CI_PATH.search(path) for path in paths)
    raw = any(RAW_PATH.search(path) for path in paths)
    return None if ci == raw else "ci" if ci else "raw"


def attempts_of(report, results, layout):
    """The results a report's path may name, as ((run, shard, attempt), configuration or None for any):
    one attempt where the path or the layout says, else the first attempt (ci's bare path) and each
    configuration's last (raw Bazel's); none where it names no attempt Bazel ran."""
    found = re.search(r"(?:^|/)run-(\d+)-shard-(\d+)-attempt-(\d+)(?:/|$)", report)
    if found:
        return [(tuple(map(int, found.groups())), None)]
    if re.search(r"(^|/)[0-9a-f]{64}(/|$)", report):
        return [((1, 1, 1), None)]  # ci names a first attempt run in two configurations by its configuration alone
    run = int(found.group(1)) if (found := re.search(r"(?:^|/)run_(\d+)_of_\d+/", report)) else 1
    shard = int(found.group(1)) if (found := re.search(r"(?:^|/)shard_(\d+)_of_\d+/", report)) else 1
    if found := re.search(r"test_attempts/attempt_(\d+)\.xml$", report):
        return [((run, shard, int(found.group(1))), None)]
    last = {}  # each configuration's last attempt of this run and shard: its configurations may retry apart
    for result in results:
        if result["key"][:2] == (run, shard):
            last[result["config"]] = max(last.get(result["config"], 0), result["key"][2])
    raw = [((run, shard, attempt), config) for config, attempt in sorted(last.items())]
    ci = [((1, 1, 1), None)] if (run, shard) == (1, 1) and last else []
    return raw if layout == "raw" else ci if layout == "ci" else ci + raw


PASSING = {"PASSED", "FLAKY"}
NO_STATUS = {"", "NO_STATUS"}  # an attempt Bazel gave no status: no failure, and no disagreement
OWN_REPORT = "is Bazel's own report, with no case of the runner, so the attempt's time stands for its cases"


def failed_itself(result):
    """Whether a result's own attempt failed: a status Bazel gives, and not a passing one."""
    return result["status"] not in PASSING | NO_STATUS


def judge(dirs, rows, bep=None):
    limits = {(label, case): seconds for (label, case), (seconds, _) in rows.items() if case != TARGET}
    lowest = defaultdict(lambda: LIMIT)
    for (label, _), limit in limits.items():
        lowest[label] = min(lowest[label], limit)
    attempts, never, complete, no_tests = read_bep(bep) if bep else ({}, [], True, False)
    reports, bare = found_reports(dirs, bep, set(attempts) if bep else None)
    refused, unreadable, kinds = [], [], defaultdict(int)
    timed = over = unknown = target_timed = cached_targets = failed_named = 0
    if not complete:
        unreadable.append(f"{bep} ends before Bazel's last event, so the attempts after it are unknown")
    if bep:
        stale = sorted(set(reports) - set(attempts))
        if stale:
            print(f"slow tests: {len(stale)} target(s) have a test.xml here and no attempt in {bep}; "
                  f"not judged: {', '.join(stale[:5])}")
        reports = {target: found for target, found in reports.items() if target in attempts}
    for target in sorted(set(reports) | set(attempts) | (set(bare) & set(attempts) if bep else set(bare))):
        found, entry = reports.get(target, {}), attempts.get(target)
        label = entry["label"] if entry else label_of(target)
        row_label = unshard(re.sub(r"^@@?", "", label))
        cached_targets += bool(entry and +entry["cached"])
        results, final = (entry["results"], entry["final"]) if entry else ([], {})

        def members(who):
            """The results that who stands for: one result's index, the indices of the results a report no
            single result owns may belong to, or None for every result."""
            return results if who is None else [results[who]] if isinstance(who, int) else [results[index] for index in who]

        def failing(who):
            """The failing summary statuses of the configurations of the results who stands for; empty unless
            Bazel failed them all. For one result, also empty unless its own attempt failed: a passing shard
            or attempt of a failed target, or one with no status, is judged like any other. Only a report
            that no single result owns keeps the status of the results it may belong to."""
            status_of = lambda result: final.get(result["config"], final.get("", ""))  # no summary: not failed
            statuses = {status_of(result) for result in members(who)} or {""}
            if statuses & (PASSING | NO_STATUS):
                return []
            return sorted(statuses) if not isinstance(who, int) or failed_itself(results[who]) else []

        def key_of(report):
            """The results a report's path may name, as attempts_of gives them, and the configuration digest,
            or None. report is (its path, its directory's layout, ...), as found_reports gives it."""
            path = within(report[0], target)
            digest = found_digest.group(1) if (found_digest := re.search(r"(?:^|/)([0-9a-f]{64})(?:/|$)", path)) else None
            return attempts_of(path, results, report[1]), digest

        def owner_of(report, exact=()):
            """The index of the one result that wrote the report, where exact (uri_owners) holds one index or
            its path says; else the indices of the results it may belong to (every result, where its path
            names no attempt of one); None without --bep."""
            if not entry:
                return None
            if len(exact) == 1:
                return exact[0]
            named, digest = key_of(report)
            mine = [index for index, result in enumerate(results) if digest in (None, result["hash"]) and
                    any(key == result["key"] and config in (None, result["config"]) for key, config in named)]
            return mine[0] if len(mine) == 1 else tuple(mine) or tuple(range(len(results)))

        owner = {report: owner_of(report, uri_owners(results, copies)) for report, copies in found.items()}
        loose = [report for report, who in owner.items() if not isinstance(who, int)]
        owned = {who for who in owner.values() if isinstance(who, int)}
        slowest, problems, conflicts = {}, [], {}  # problems: (who: as owner_of gives it, reason)
        for report in loose:  # only a report that names no single result is ambiguous, among the results it may be
            seen = defaultdict(set)  # the statuses Bazel gave each attempt key: a missing one disagrees with none
            for result in members(owner[report]):
                seen[result["key"]].update({result["status"]} - NO_STATUS)
            for key, statuses in sorted(seen.items()):
                if len(statuses) > 1:
                    conflicts[(owner[report], f"attempt {key} has the statuses {', '.join(sorted(statuses))} in its "
                                              "configurations, and a report of it names no one configuration, so "
                                              "which report is which is unknown")] = None
        if failed_summaries := sorted(set(final.values()) - PASSING - NO_STATUS):
            attempts_seen = ", ".join(f"{result['key']}" + (f" in configuration {result['config'][:12]}"
                                      if entry["keys"][result["key"]] > 1 else "") + " " +
                                      (result["status"] if result["status"] not in NO_STATUS else "status unknown")
                                      for result in results)
            print(f"slow tests: {label} ({'/'.join(failed_summaries)}): Bazel failed it; its attempts: {attempts_seen or 'none'}")
        unclaimed = [index for index, result in enumerate(results) if result["wrote"] and index not in owned]
        for index, result in enumerate(results):
            if not result["wrote"]:
                problems.append((index, f"attempt {result['key']} ran and left no test.xml"))
            elif index in unclaimed and len(loose) < len(unclaimed):
                problems.append((index, f"attempt {result['key']} wrote a test.xml that the directories do not hold"))
            elif index in unclaimed:
                problems.append((index, f"attempt {result['key']}'s test.xml cannot be told from another's by its path"))
            if result["status"] == "TIMEOUT":
                problems.append((index, f"attempt {result['key']} timed out, so its report may lack the case that hung"))
        gaps = []  # (who, reason, quiet where Bazel failed it): a report that is missing or holds no case of
        for directory, layout in bare.get(target, ()):  # the runner, unless another report of who has its cases
            reason = f"{directory} holds test.log and no test.xml"
            if entry:
                gaps.append((owner_of((f"{directory}/test.xml", layout), uri_owners(results, [Path(directory, "test.xml")])),
                             reason, False))
            else:
                problems.append((None, reason))
        failed = defaultdict(list)  # (key, configuration) of each owned attempt that failed itself: its failing cases
        usable_owners = set()  # who has a report with the runner's cases
        for report, copies in sorted(found.items(), key=lambda item: str(item[0])):
            who = owner[report]
            keys = sorted({result["key"] for result in members(who)}) if entry else []
            key = keys[0] if len(keys) == 1 else None  # several: the target's cache counts
            cached = bool(entry) and (entry["cached"][key] == entry["keys"][key] > 0 if key else
                                      +entry["cached"] == entry["keys"])
            own, usable = [], False  # copies that are Bazel's own report; whether a copy holds the runner's cases
            for xml in copies:
                try:
                    kind, times = case_times(xml, lowest[row_label])
                except ValueError as error:
                    problems.append((who, str(error)))
                    continue
                if isinstance(who, int) and failed_itself(results[who]):
                    failed[(results[who]["key"], results[who]["config"])].append(failed_cases(xml, kind))
                elif entry and not isinstance(who, int) and ((names := failed_cases(xml, kind)) or names is None and failing(who)):
                    print(f"slow tests: {label}: {within(report[0], target)} (no one attempt owns it, so its status is unknown)"
                          + (f", failing {', '.join(dict.fromkeys(names))}" if names else
                             " (Bazel's own report, with no case of the runner)"))
                kinds[kind] += 1
                if kind == "bazel":
                    own.append(xml)
                    continue
                usable = True
                if not times:
                    problems.append((who, f"{xml} holds no case"))
                    continue
                for case, took, how in times:
                    if took is None:
                        problems.append((who, how))
                        continue
                    if case not in slowest or took > slowest[case][0]:
                        slowest[case] = (took, how, cached)
            if own and not usable and entry:  # no case of the runner in this report: the attempt's own time
                gaps.append((who, f"{own[0]} {OWN_REPORT}", True))  # bounds each case in it
            usable_owners.update({who} if usable else set())

        def uncovered(who):
            """The results who stands for that no report of their own, with the runner's cases, times: an
            index, the indices of several, or () where each is timed."""
            if who in usable_owners:
                return ()
            if isinstance(who, int):
                return who
            left = tuple(index for index in who if index not in usable_owners)
            return left[0] if len(left) == 1 else left

        for who, reason, quiet in gaps:
            if (left := uncovered(who)) != () and not (quiet and failing(left)):
                problems.append((left, reason))
        for (key, config), found_names in sorted(failed.items()):
            status = next(result["status"] for result in results if (result["key"], result["config"]) == (key, config))
            where = f" in configuration {config[:12]}" if entry["keys"][key] > 1 else ""
            names = list(dict.fromkeys(name for found in found_names if found for name in found))
            if names:
                print(f"slow tests: {label}: attempt {key}{where} {status}, failing {', '.join(names)}")
            elif all(found is None for found in found_names):
                print(f"slow tests: {label}: attempt {key}{where} {status} (Bazel's own report, with no case of the runner)")
            else:
                print(f"slow tests: {label}: attempt {key}{where} {status}, and its test.xml names no failing case")
        named = False
        for who, reason in conflicts:
            if failing(who):
                print(f"slow tests: {label} ({'/'.join(failing(who))}): {reason}; Bazel failed it, so it is named, not judged")
                named = True
            else:
                unreadable.append(f"{label}: {reason}")
        by_time = defaultdict(list)
        for who, reason in problems:
            if not entry:
                unreadable.append(f"{label}: {reason}, and no build event file gives its time")
            elif failing(who):
                print(f"slow tests: {label} ({'/'.join(failing(who))}): {reason}; Bazel failed it, so it is named, not judged")
                named = True
            else:
                by_time[who].append(reason)
        failed_named += named
        if by_time:  # a report no single result owns: the slowest of the results it may belong to counts
            group = list({id(result): result for who in by_time for result in members(who)}.values())
            lacking = sorted({result["key"] for result in group if result["millis"] is None})
            known = [result["millis"] for result in group if result["millis"] is not None]
            reasons = "; ".join(sorted({reason for found_reasons in by_time.values() for reason in found_reasons}))
            if lacking:
                unreadable.append(f"{label}: {reasons}, and {bep} gives no time for attempt(s) {', '.join(map(str, lacking))}")
            if known:  # a known time over the limit is refused even when another attempt's time is unknown
                target_timed += 1
                took, limit = max(known) / 1000, limits.get((row_label, WHOLE))
                allowed = LIMIT if limit is None else limit
                listed = f", listed in {EXCEPTIONS} for {limit} s" if limit is not None else ""
                if took <= allowed:
                    if not lacking and not all(reason.endswith(OWN_REPORT) for found_reasons in by_time.values()
                                               for reason in found_reasons):  # one line for each sh_test is noise
                        print(f"slow tests: {label}: {reasons}; judged by its attempt time: {took:.1f} s{listed}")
                elif limit is None:
                    refused.append(f"{label} took {took:.1f} s in one attempt ({reasons}): over {LIMIT} s, and "
                                   f"{EXCEPTIONS} has no row `{label} {WHOLE}`: cut it to {LIMIT} s or less")
                else:
                    refused.append(f"{label} took {took:.1f} s in one attempt ({reasons}): over the {limit} s its "
                                   f"row `{label} {WHOLE}` gives: cut it to {limit} s or less")
        for case, (took, how, cached) in sorted(slowest.items()):
            timed += 1
            unknown += how == MISSING_LOG
            over += took > LIMIT
            limit = limits.get((row_label, case))
            allowed = LIMIT if limit is None else limit
            note = (f" ({how})" if how else "") + (CACHED if cached else "")
            if took <= allowed:
                if took > LIMIT:
                    print(f"slow tests: {label} {case} took {took:.1f} s and is listed in {EXCEPTIONS} "
                          f"for {limit} s{note}")
                elif how:
                    print(f"slow tests: {label} {case}: {how} ({took:.1f} s)")
            elif limit is None:
                refused.append(f"{label} {case} took {took:.1f} s, over {LIMIT} s, and {EXCEPTIONS} "
                               f"does not name it: cut it to {LIMIT} s or less{note}")
            else:
                refused.append(f"{label} {case} took {took:.1f} s, over the {limit} s its row in {EXCEPTIONS} "
                               f"gives: cut it to {limit} s or less{note}")
    if bep and not attempts and not never:  # the population the caller selected: none read
        if no_tests:
            print(f"slow tests: {bep} ends with Bazel's exit 4: no test in what the caller selected, so none is judged")
        else:
            unreadable.append(f"{bep} names no test target, and Bazel did not end with exit 4 (no test in what the "
                              "caller selected), so which tests ran is unknown")
    if bep and attempts and not timed and not target_timed and not kinds["bazel"] and not failed_named:
        unreadable.append(f"{bep} names {len(attempts)} test target(s) that ran, and the step judged none of them "
                          "(no case and no target time)")
    if not reports and not bep:
        unreadable.append(f"read no test.xml under {', '.join(map(str, dirs))}")
    annotate = "::error::" if os.environ.get("GITHUB_ACTIONS") == "true" else ""
    for line in refused:
        print(f"{annotate}slow test case: {line}")
    for line in unreadable:
        print(f"{annotate}slow tests UNREADABLE: {line}")
    if never:
        print(f"slow tests: {len(never)} test(s) never started, so none is judged: {', '.join(never[:10])}")
    print(f"slow tests: timed {timed} cases in {sum(kinds.values())} test.xml of {len(reports)} targets "
          f"(Go {kinds['go']}, Bun {kinds['bun']}, other runners' {kinds['other'] + kinds['mixed']}; not timed: Bazel's own {kinds['bazel']}); "
          f"{over} over {LIMIT} s, {len(refused)} refused, {len(unreadable)} unreadable, "
          f"{unknown} without test.log (a Go test whose suite took over {LIMIT} s and over its longest case, timed "
          "by its suite time); "
          f"{target_timed} target(s) judged by an attempt's time; {failed_named} failed target(s) named, not judged; "
          f"{cached_targets} target(s) with at least one attempt from the cache")
    return 2 if not complete else 1 if refused else 2 if unreadable else 0  # a cut file leaves the run unknown


# The static check.

def public_tests(graph):
    from size_ratchet import public_tests as ratchet_public_tests

    return ratchet_public_tests(graph)


def budgets(graph, caps, problems):
    """{label: (size, timeout, seconds)} of each public test: seconds is the CI limit of its timeout,
    which Bazel enforces. A deadline: tag counts for nothing here: no check shows a runner enforces it."""
    found = {}
    for label in public_tests(graph):
        size = (graph.values(label, "size") or ("medium",))[0]
        timeout = (graph.values(label, "timeout") or (None,))[0] or TIMEOUTS[SIZES.index(size)]
        if size not in SIZES or timeout not in TIMEOUTS:
            problems.append(f"{label}: cannot read size {size} or timeout {timeout}")
            continue
        found[label] = (size, timeout, caps[TIMEOUTS.index(timeout)])
    return found


def deadline_limits(graph, labels, problems):
    """{label: its CI limit, or its lowest deadline: tag where that is lower} of the tests. Only an
    existing target's tag is compared, so a change cannot raise it; a move counts the timeout alone."""
    found = {}
    for label in labels:
        size, timeout, limit = labels[label]
        tags = [tag.removeprefix("deadline:") for tag in graph.values(label, "tags") if tag.startswith("deadline:")]
        if not all(map(str.isdigit, tags)):
            problems.append(f"{label}: cannot read its deadline tags {tags}")
            continue
        found[label] = min([limit, *map(int, tags)])
    return found


def above(budget):
    size, timeout, limit = budget
    return size != "small" or timeout != "short" or limit > LIMIT


def ci_runs(graph, label, budget):
    """Whether ci's test step selects the test when a change affects it: `bazel test --test_tag_filters=-manual
    --test_size_filters=small` (.github/workflows/ci.yaml). Its platform is not read: a runner that cannot
    build it skips it, and one that can runs it."""
    return budget[0] == "small" and "manual" not in graph.values(label, "tags")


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
    """The largest value of each timeout category that any --test_timeout in .bazelrc or a workflow
    writes, compared as written; Bazel's own value for a category where none is written."""
    written = [[] for _ in TIMEOUTS]
    for path in tree.paths():
        for line in (tree.read(path) or "").splitlines():
            if line.lstrip().startswith("#"):
                continue
            line = re.sub(r"[\"'\\]", "", line)  # the shell joins --test_time"out" into one word
            for value in re.findall(r"--test_timeout(?:=|\s+)(\S+)", line):
                value = value.strip("\"'\\;")
                if not re.fullmatch(r"\d+(,\d+){3}|\d+", value):
                    problems.append(f"{tree.name}:{path}: --test_timeout {value} is no literal list of seconds")
                    continue
                pins = [int(pin) for pin in value.split(",")] * (4 if "," not in value else 1)
                for values, pin in zip(written, pins):
                    values.append(pin)
    return [max(values) if values else default for values, default in zip(written, BAZEL_TIMEOUTS)]


def rc_text(tree, name, seen=()):
    """(text, (text of each file it imports, ...)) of the rc file name names, or None where it is not a
    file of the tree."""
    named = name.strip("\"'").replace("%workspace%/", "").removeprefix("./")
    if not named or "$" in named or named.startswith("/") or named in seen:
        return None
    text = tree.read(named)
    if text is None:
        return None
    imports = [words[1] for words in map(str.split, text.splitlines()) if words[:1] in (["import"], ["try-import"]) and words[1:]]
    return text, tuple(rc_text(tree, nested, (*seen, named)) for nested in imports)


def rc_switches(tree):
    """Each line with an rc import of .bazelrc or a --bazelrc in a workflow, counted by the file it is
    in, the line and the text of the files it names (and theirs): an rc file whose --test_timeout
    timeout_caps does not read."""
    found = Counter()
    for path in tree.paths():
        for line in re.sub(r"\\\n\s*", " ", tree.read(path) or "").splitlines():  # one shell command a line
            if line.lstrip().startswith("#"):
                continue
            words = line.split()
            switches = [(words[0], (words[1:] or [""])[0])] if path == ".bazelrc" and words[:1] in (["import"], ["try-import"]) else []
            names = re.findall(r"--bazelrc(?:=|\s+)?(\S*)", re.sub(r"[\"'\\]", "", line))
            names += re.findall(r"--bazelrc(?:=|\s+)?(\"[^\"]*\"|'[^']*')", line)
            switches += [("--bazelrc", name) for name in names]
            for switch, name in switches:
                found[path, switch, name, line.strip(), rc_text(tree, name)] += 1
    return found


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
    from size_ratchet import NATIVE_REFILL, check_native_refill, native_refill_row_problem

    head = head or Tree()
    problems = []
    check_native_refill(graph, problems)
    try:
        rows = read_rows(head.read(EXCEPTIONS) or "", EXCEPTIONS)
    except ValueError as error:
        return [*problems, str(error)]
    sources, prohibited = {}, set()
    for (label, case), (_, note) in sorted(rows.items()):
        source = None
        if match := MOVED.fullmatch(note):
            source = match.group(1), TARGET if case == TARGET else match.group(2) or TARGET
            sources[label, case] = source
        if problem := native_refill_row_problem(label, source[0] if source else None):
            problems.append(f"{EXCEPTIONS}: {label} {case}: {problem}")
            prohibited.add((label, case))
    if base_graph is None or base is None:
        print("slow tests: comparison UNKNOWN (no change base). Checked the native declaration and exceptions only.")
        return problems
    if not base_graph.tests():
        return [*problems, "comparison UNKNOWN: the change base's rule graph holds no test"]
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
    for path, switch, name, _, _ in sorted(rc_switches(head) - rc_switches(base), key=str):
        problems.append(f"{path}: {switch}{'=' if switch == '--bazelrc' else ' '}{name} is new or on a changed line, "
                        "or a file it names changed: this check does not compare the --test_timeout of those files; "
                        "set test limits in .bazelrc itself")
    now, before = budgets(graph, base_caps, problems), budgets(base_graph, base_caps, problems)
    now.pop(NATIVE_REFILL, None)
    for label in sorted(now.keys() & before.keys()):
        (size, timeout, limit), (old_size, old_timeout, old_limit) = now[label], before[label]
        if SIZES.index(size) > SIZES.index(old_size):
            problems.append(f"{label}: size rose from {old_size} to {size}")
        if TIMEOUTS.index(timeout) > TIMEOUTS.index(old_timeout):
            problems.append(f"{label}: timeout rose from {old_timeout} to {timeout}")
    deadlines, old_deadlines = deadline_limits(graph, now, problems), deadline_limits(base_graph, before, problems)
    for label in sorted(deadlines.keys() & old_deadlines.keys()):
        if deadlines[label] > old_deadlines[label] and TIMEOUTS.index(now[label][1]) <= TIMEOUTS.index(before[label][1]):
            problems.append(f"{label}: its limit rose from {old_deadlines[label]} s to {deadlines[label]} s (deadline: tag)")
    shards, old_shards = shard_counts(graph, now, problems), shard_counts(base_graph, before, problems)
    for label, count in sorted(shards.items()):
        if count > old_shards.get(label, 1):
            problems.append(f"{label}: shard_count rose from {old_shards.get(label, 1)} to {count}; each shard "
                            "gets the whole limit, so use no more shards than the change base")
    # A row is known by its report path, however its label is spelled (read_rows keeps one spelling per
    # path in a file), and so is the test it names in either graph: //pkg:sub/x and //pkg/sub:x are one.
    base_by_path = {(path_of(label), case): row for (label, case), row in base_rows.items()}
    base_labels = {(path_of(label), case): label for label, case in base_rows}
    rows_by_path = {(path_of(label), case) for label, case in rows}
    test_now, test_before = ({path_of(label): label for label in tests} for tests in (now, before))
    # cases finds a case's row by the label of its test (a _shard_<n> part's, without the suffix), so a
    # row of a case covers the test its own label names, in either graph; without --bep, also each test
    # whose report path rebuilds to its label.
    named_now, named_before = ({unshard(label) for label in tests.tests()} for tests in (graph, base_graph))
    rebuilt_now, rebuilt_before = (rebuilt(tests.tests()) for tests in (graph, base_graph))
    source_tests = {}  # the change base's test that a moved row of a target's limit comes from, by the row's path
    moved = set()
    for (label, case), (seconds, _) in sorted(rows.items()):
        if (label, case) in prohibited:
            continue
        if (path_of(label), case) in base_by_path:
            old = base_by_path[path_of(label), case][0]
            if seconds is not None and old is not None and seconds > old:
                problems.append(f"{EXCEPTIONS}: {label} {case}: its limit rose from {old} s to {seconds} s; no "
                                "change may raise a row's limit")
            elif case != TARGET:
                old_label = base_labels[path_of(label), case]
                covered = old_label if old_label in named_before else None
                gained = (rebuilt_now.get(label, {}).keys() - rebuilt_before.get(old_label, {}).keys()
                          - ({path_of(label)} if label in named_now else set()))  # report paths, as cases finds them
                if label in named_now and covered != label and not (
                        covered and covered not in named_now and label not in named_before):
                    reason = f"it named {old_label} there" if old_label != label else f"no test {label} was there"
                    problems.append(f"{EXCEPTIONS}: {label} {case}: at the change base this row gave {label} no "
                                    f"limit ({reason}, and a row covers the test its own label names); it now gives "
                                    f"it {seconds} s, which only a row this change moves may do: cut the case to "
                                    f"{LIMIT} s")
                for test in sorted(rebuilt_now[label][path] for path in gained):  # covered only without --bep
                    problems.append(f"{EXCEPTIONS}: {label} {case}: cases without --bep rebuilds the label {label} "
                                    f"from the report path of {test}, so this row now gives {test} {seconds} s, "
                                    "which it did not give there at the change base and which only a row this change "
                                    f"moves may give: cut the case to {LIMIT} s, or keep the row's spelling")
            continue
        source = sources.get((label, case))
        origin = (path_of(source[0]), source[1]) if source else None
        if source is None or origin in moved:
            problems.append(f"{EXCEPTIONS}: {label} {case} is a row added after the change base; no change "
                            f"may add one (cut the {'target' if case == TARGET else 'case'} to {LIMIT} s), "
                            "except a move, whose note reads `moved from <label> <case>` once per removed row")
            continue
        moved.add(origin)
        if (case == WHOLE) != (source[1] == WHOLE):
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}: a row for a target's "
                            f"time ({WHOLE}) moves only from another such row")
        elif case == TARGET:
            # The source is the base graph's test at the row's source path. It is kept only when that label
            # is still in the head graph: a test moved to another package at the same path is the destination.
            source_test, dest = test_before.get(origin[0]), test_now.get(path_of(label))
            source_tests[path_of(label)] = source_test
            old = before.get(source_test)
            heir = test_now.get(origin[0])  # a test in another package at the source's report path
            if old is None or not above(old) or (source_test in now and above(now[source_test])):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, which is no test above {LIMIT} s "
                                "at the change base that this change removes or cuts")
            elif (heir not in (None, dest) and heir not in before and above(now[heir])
                  and (origin[0], TARGET) in rows_by_path and (origin[0], TARGET) in base_by_path):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, whose limit {heir} keeps: it is that "
                                "test, moved to another package at the same report path, and it keeps the row there; "
                                "one test's limit moves to one test")
            elif dest is not None and (SIZES.index(now[dest][0]) > SIZES.index(old[0]) or now[dest][2] > old[2]):
                problems.append(f"{EXCEPTIONS}: {label} ({now[dest][0]}, {now[dest][2]} s) is above "
                                f"{source[0]} ({old[0]}, {old[2]} s), the target it moves from")
        elif origin not in base_by_path or origin in rows_by_path:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}, which is no row of "
                            "the change base that this change removes")
        elif base_by_path[origin][0] is None or seconds > base_by_path[origin][0]:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves with {seconds} s, above the limit of "
                            f"{' '.join(source)}")

    def lifted(label):
        """Whether a row this change moves gives the test at label's report path its limit. A test that ci's
        test step runs is lifted only by a move from a test that ci ran at the change base, which frees ci
        time; a move from a test that ci did not run frees none. A row refused above for the native refill
        budget is named there alone, as on main."""
        if (path_of(label), TARGET) not in rows_by_path or (path_of(label), TARGET) in base_by_path:
            return False
        if any(case == TARGET and path_of(row) == path_of(label) for row, case in prohibited):
            return True
        source = source_tests.get(path_of(label))
        return not ci_runs(graph, label, now[label]) or (source in before and ci_runs(base_graph, source, before[source]))

    def unfunded(label):
        """Why a row this change moves to label's report path does not lift it, or ''."""
        if (path_of(label), TARGET) not in rows_by_path or (path_of(label), TARGET) in base_by_path:
            return ""
        return (f" (the row moved to it comes from {source_tests.get(path_of(label)) or 'no test'}, which ci's test step "
                "did not run at the change base, so the move frees no ci time)")

    def entering(label, old_graph, old_label):
        """Why ci's test step runs the test now and did not run the change base's old_label, or ''."""
        if not ci_runs(graph, label, now[label]) or ci_runs(old_graph, old_label, before[old_label]):
            return ""
        why = ["it is no longer tagged manual"] if "manual" in old_graph.values(old_label, "tags") else []
        return " and ".join(why + (["its size is small now"] if before[old_label][0] != "small" else []))

    def runs_now(label, why):
        size, timeout, limit = now[label]
        return (f"{label}: ci's test step now runs it ({why}), and it is a test above {LIMIT} s ({size}, {timeout}, "
                f'{limit} s): keep it out of ci\'s tests, make it size = "small" with timeout "short", or move a '
                f"test's limit in {EXCEPTIONS}{unfunded(label)}")

    for label in sorted(now.keys() & before.keys()):  # a test ci starts to run is new to ci
        if above(now[label]) and not lifted(label) and (why := entering(label, base_graph, label)):
            problems.append(runs_now(label, why))
    def take(spare, ci):
        """Whether one test the change frees is left for a test that ci's test step runs (ci), which only a
        test that ci ran pays for, or for another, which takes a test that ci did not run first."""
        for ran in (True,) if ci else (False, True):
            if spare[ran] > 0:
                spare[ran] -= 1
                return True
        return False

    def covered_shards():
        """The new _shard_<n> parts that a row this change moves covers: each of a target that row lifts, with
        the target's size, timeout and limit, while the change frees a test for it. A test above 60 s at the
        change base is freed when a row this change adds, by report path, names it, or its report path holds
        no test above 60 s now. Each such row takes the test it names first; a row whose test is taken
        takes another."""
        pool = {label for label, budget in before.items() if label != NATIVE_REFILL and above(budget)
                and not (test_now.get(path_of(label)) in now and above(now[test_now[path_of(label)]]))}
        named = {path: source_tests.get(path) for path, case in rows_by_path - base_by_path.keys() if case == TARGET}
        pool |= {source for source in named.values()
                 if source in before and source != NATIVE_REFILL and above(before[source])}
        unpaid = []
        for path, source in sorted(named.items()):
            if source in pool:
                pool.discard(source)
            else:
                unpaid.append(path)
        spare = Counter(ci_runs(base_graph, label, before[label]) for label in pool)
        for path in unpaid:
            take(spare, (target := test_now.get(path)) is not None and ci_runs(graph, target, now[target]))
        new = [label for label in sorted(now.keys() - before.keys())
               if above(now[label]) and not lifted(label) and unshard(label) != label]
        kept = {label for label in new if keeps(label, set(named.values()))}
        parts = [label for label in new if label not in kept and (whole := unshard(label)) in now
                 and now[whole] == now[label] and lifted(whole)]
        ci = [label for label in parts if ci_runs(graph, label, now[label])]
        return kept | {label for label in ci + [label for label in parts if label not in ci] if take(spare, label in ci)}

    def keeps(label, named):
        """Whether a part moved to another package at its report path keeps the budget of the change base's
        test there, as a row kept by report path does: both are parts of a split whose other targets the
        change base and the tree hold, that test is gone, no row this change adds names it, and the part is
        no higher and ci's test step does not start to run it."""
        same = test_before.get(path_of(label))
        return (same is not None and same not in now and same not in named and above(before[same])
                and unshard(same) != same and unshard(same) in before and unshard(label) in now
                and not higher(label, same) and not entering(label, base_graph, same))

    def higher(label, same):
        """How the budget of label is above that of same, the change base's test at its report path, or ''.
        Its timeout counts as well as the highest limit of its timeout: a profile may give the two timeouts
        different limits. A deadline: tag counts here too: the test keeps the limit a runner enforces on it."""
        mine, theirs = deadlines.get(label, now[label][2]), old_deadlines.get(same, before[same][2])
        if SIZES.index(now[label][0]) > SIZES.index(before[same][0]) or now[label][2] > before[same][2]:
            return f"{label} ({now[label][0]}, {now[label][2]} s) is above {same} ({before[same][0]}, {before[same][2]} s)"
        if TIMEOUTS.index(now[label][1]) > TIMEOUTS.index(before[same][1]):  # a profile may cap it lower
            return f"{label} (timeout {now[label][1]}) is above {same} (timeout {before[same][1]})"
        return f"{label} (deadline: {mine} s) is above {same} (deadline: {theirs} s)" if mine > theirs else ""

    covered = covered_shards()
    for label in sorted(now.keys() - before.keys()):  # a new test is lifted only by a row this change moves
        if not above(now[label]) or lifted(label) or label in covered:
            continue
        same = test_before.get(path_of(label))  # the change base's test at its report path, in another package
        if (path_of(label), TARGET) in rows_by_path and same and same not in now and above(before[same]):
            if why := higher(label, same):  # same keeps the row the change base gave it
                problems.append(f"{why}, the test at its report path at the change base, whose row it keeps")
            elif why := entering(label, base_graph, same):
                problems.append(runs_now(label, why))
            continue
        size, timeout, limit = now[label]
        problems.append(f"{label}: a new test above {LIMIT} s ({size}, {timeout}, {limit} s): make it "
                        f'size = "small" with timeout "short", or move a test\'s limit in {EXCEPTIONS}{unfunded(label)}')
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
