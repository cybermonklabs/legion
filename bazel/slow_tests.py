#!/usr/bin/env python3
"""No slow test comes back: a test case over 60 s, or a raise of a test target's limit, fails.

`slow_tests.py cases [--bep FILE] [--exceptions FILE] DIR...` reads every test.xml under each DIR
(a bazel-testlogs tree, or ci's collected test-reports and failed-tests) and refuses each Go or Bun
case that took more than 60 s and that the exceptions file does not name, and each listed case that
took more than the seconds its row gives. A command case, the one case of the report a
command-result writer writes (suite `command`, case `command`), that the exceptions file does
not name may take up to the deadline its legion.command-deadline property records, where that is
over 60 s: the seconds at which deadline.sh sends the command TERM. The deadline only raises the
60 s limit: a command still running at its deadline is stopped and fails, so a lower limit would
refuse only an attempt that already failed, or a timer's skew. Above 60 s, the deadline is the
limit: the recorded time also holds the writer's own work, so a passing run that records within
that overhead of its deadline, or a killed attempt before a passing retry, is refused at the
deadline. That case is already at its limit: it raises its deadline or gets faster. A row decides
as for any case. With --bep, Bazel's build event file identifies cached results and targets with a
summary but no test result. Each case counts once per target, at the report furthest over its own
limit (where all its reports have one limit, the slowest), and on a tie, at the one with the lower
limit. Exit status:
  0  every case it timed took no more than its limit: its row's seconds; else 60 s, or a command
     case's recorded deadline where that is higher;
  1  it refused a case (the case is named);
  2  it refused nothing, but could not read everything it had to: a test.xml that does not parse,
     holds no case or gives a time that is no finite number of seconds; a command case that no row
     names and whose deadline is no whole number of seconds above 0, or is given twice; an attempt
     that ran and left no test.xml; a target that timed out with Bazel's own report alone; a build
     event file without Bazel's last event; or no test.xml at all.

A native Go case clock records a top-level test's seconds and the time that every running part of
the test spent waiting for a shared slot. Use seconds minus that wait. When the report has no
native clock for a case, fall back to its Go XML suite time (RUN to PASS). If test.log is missing
or shows `=== PAUSE <test>`, use the longest testcase in the suite instead of counting that pause.

check(), which bazel/test-inventory.sh runs, compares the tree with the change base and refuses: a
raise of a test target's size, timeout, shard_count or limit by a deadline: tag; a raise of a
--test_timeout value as written in .bazelrc or a workflow; a new or changed rc import or --bazelrc;
a new test target above 60 s; a row added to the exceptions file; and a raise of a row's seconds.
A new row must name the row or target it replaces, which the same change removes or cuts.
Each source has one destination, with no more seconds than the source. A new target of one shard may
instead take one shard of a target above 60 s that the change keeps, whose shard_count drops by at
least the number of new targets that take one; the new target has its size and timeout, and no higher
limit by a deadline: tag. The row of a newly moved target covers its _shard_<n> parts, one for each
further slow target that the change removes or cuts.
An added part of a family with a whole-target row at the change base needs its own moved allowance.
Case limits always name the whole family. //pkg:name of a split test is no test, but the suite of its
parts: in this comparison, in each row and in each refusal, it stands for the first part,
//pkg:name_shard_1.

targetless_rows(), which bazel/test-inventory.sh also runs, needs no change base: it refuses each row
whose label is no test target of the tree. A row for //pkg:name also stays while a target
//pkg:name_shard_<n> exists; a row that names one part needs that part.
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
import xml.etree.ElementTree as ElementTree
from collections import Counter, defaultdict
from pathlib import Path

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
GO_CLOCK = "native Go case clock"
GO_XML_CLOCK = "test.outputs/casecap/go-cases.jsonl"
GO_OUTPUT = re.compile(r"test[.]outputs/(?:[^/]+[.][^/]+/)?casecap/go-(?:cases|[0-9]+)[.]jsonl")
ATTEMPT_OUTPUTS = re.compile(r"(?:test|attempt_[0-9]+)[.]outputs")
MISSING_LOG = "test.log is missing, so it is read as paused: the longest case of its suite"
SHARD_PART = r"_shard_\d+$"
FIRST_PART = "_shard_1"
CACHED = " (a cached result: this job did not run it; the time is its earlier run's)"
COMMAND = "command"  # the suite and case name of a command-result writer's report
COMMAND_DEADLINE = "legion.command-deadline"  # its case's property: deadline.sh's deadline, in whole seconds
MOST_SECONDS = 86400  # a day, longer than any CI job runs: a row or deadline above it is malformed (and stays a float)


def shown(text, most=40):
    """repr(text), cut to its first `most` characters, so a huge value prints short."""
    return repr(text) if text is None or len(text) <= most else f"{text[:most]!r}... ({len(text)} characters)"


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
        if fields[1] != TARGET and not (re.fullmatch(r"[1-9][0-9]{0,4}", fields[2]) and int(fields[2]) <= MOST_SECONDS):
            raise ValueError(f"{source}:{number}: {shown(fields[2])} is no whole number of seconds above 0 and up to "
                             f"{MOST_SECONDS}")
        if fields[1] != TARGET and re.search(SHARD_PART, fields[0]):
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
    lands in at a commit. Target-level rows may name individual added parts."""
    return re.sub(SHARD_PART, "", path)


def split_names(now, before):
    """{label: its name in the comparison} of the tests of both trees. The first part of a split test
    has the name of that test, so that one name holds its limits whether or not the other tree splits
    it. A first part that stands beside a test of that name in one tree keeps its own label in both."""
    beside = {label + FIRST_PART for tree in (now, before) for label in tree if label + FIRST_PART in tree}
    return {label: label if label in beside else label.removesuffix(FIRST_PART) for label in now.keys() | before.keys()}


def held_to(now, before):
    """{test: the test of the change base whose limits it may not exceed}, by split_names: itself, or for
    a new test beside its own first part, that part."""
    return {label: old for label in sorted(now) for old in [label if label in before else label + FIRST_PART] if old in before}


def label_of(target):
    package, _, name = target.rpartition("/")
    return f"//{package}:{name}"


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


def read_go_clock(path):
    """Top-level case times from one complete record written by the Go test wrapper."""
    timed = {}
    complete = False
    with path.open(encoding="utf-8") as lines:
        for number, line in enumerate(lines, 1):
            try:
                row = json.loads(line)
                if complete or not isinstance(row, dict):
                    raise ValueError
                if row == {"complete": True} and row["complete"] is True:
                    complete = True
                    continue
                case, status, total = row["case"], row["status"], row["seconds"]
                wait = row.get("wait")
                if wait is None:
                    wait = 0
                if (row.keys() - {"case", "status", "seconds", "wait"}
                        or not isinstance(case, str) or not case.isidentifier()
                        or not case.startswith(("Test", "Fuzz", "Example"))
                        or status not in ("pass", "fail", "skip")
                        or type(total) not in (int, float) or type(wait) not in (int, float)
                        or not math.isfinite(total) or not math.isfinite(wait) or not 0 <= wait <= total):
                    raise ValueError
            except (KeyError, OverflowError, ValueError) as error:
                raise ValueError(f"{path}:{number}: malformed Go clock record") from error
            timed[case] = max(timed.get(case, 0), total - wait)
    if not complete:
        raise ValueError(f"{path}: missing completion footer")
    return timed


def go_clock_paths(outputs):
    for pattern in ("casecap/go-*.jsonl", "*/casecap/go-*.jsonl"):
        for path in sorted(outputs.glob(pattern)):
            name = f"test.outputs/{path.relative_to(outputs).as_posix()}"
            if GO_OUTPUT.fullmatch(name):
                yield name, path


def go_clocks(paths):
    """Return all complete case times and the cases from the clock of this XML's binary.

    The ordinary wrapper writes go-cases.jsonl beside its XML. Numbered clocks are
    from native invocations with XML disabled, and clocks in subdirectories are
    from another invocation. They still supply independent case times.
    """
    timed, xml_cases, problems = {}, set(), []
    for name, path in paths:
        try:
            cases = read_go_clock(path)
        except (OSError, ValueError) as error:
            problems.append(str(error))
            continue
        if name == GO_XML_CLOCK:
            xml_cases.update(cases)
        for case, took in cases.items():
            timed[case] = max(timed.get(case, 0), took)
    return timed, xml_cases, problems


def go_times(root, log, threshold=LIMIT):
    """(case, seconds, how) for each top-level test of a stock rules_go test.xml."""
    paused = None
    for suite in root.iter("testsuite"):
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
        elif child.tag == "testcase" and not (child.get("time") is None and child.find("skipped") is not None):
            name = " > ".join((*path, child.get("name", "")))  # a skipped case with no time did not run
            try:
                yield name, seconds(child), ""
            except ValueError as error:
                yield name, None, str(error)  # the other cases are still timed


def command_deadline(case):
    """The seconds of a command case's legion.command-deadline property, None where it has none;
    ValueError where it gives the property twice, or a value that is no whole number of seconds above 0
    and up to MOST_SECONDS."""
    values = [found.get("value") for found in case.findall("properties/property") if found.get("name") == COMMAND_DEADLINE]
    if len(values) > 1:
        raise ValueError(f"<testcase name={COMMAND!r}> has {len(values)} {COMMAND_DEADLINE} properties, not one")
    if values and not (re.fullmatch(r"[1-9][0-9]{0,4}", values[0] or "") and int(values[0]) <= MOST_SECONDS):
        raise ValueError(f"<testcase name={COMMAND!r}> has {COMMAND_DEADLINE} {shown(values[0])}, no whole number of "
                         f"seconds above 0 and up to {MOST_SECONDS}")
    return int(values[0]) if values else None


def case_times(xml, threshold=LIMIT):
    """('go' | 'bun' | 'command' | 'bazel' | 'other', [(case, seconds, how)], deadline) of one test.xml;
    ValueError where unreadable. Bazel's own report holds no case of the runner, so it supplies no case times.
    Another runner's (Playwright's) cases are timed like Bun's: <suite> > ... > <case>, by each
    testcase's time. A command report's one case is so named and timed too; deadline is the seconds
    its legion.command-deadline property records, None where it has no such property and for every
    other report, and the ValueError where it gives the property twice or a value that is no whole
    number of seconds above 0 and up to MOST_SECONDS (unreadable only where no row decides the case)."""
    try:
        root = ElementTree.parse(xml).getroot()
    except (ElementTree.ParseError, OSError, LookupError, UnicodeError) as error:
        raise ValueError(f"{xml} does not parse: {error!r}") from error
    if root.get("name") == "bun test":
        return "bun", list(bun_times(root)), None
    cases, suites = list(root.iter("testcase")), list(root.iter("testsuite"))
    if (len(cases) == len(suites) == 1 and cases[0].get("duration") is not None
            and cases[0].get("name") == suites[0].get("name")):
        return "bazel", [], None
    if (root.tag == "testsuites" and root.get("name") == COMMAND and len(cases) == len(suites) == 1
            and root.findall("testsuite") == suites and suites[0].findall("testcase") == cases
            and suites[0].get("name") == cases[0].get("name") == COMMAND):
        try:  # a command-result writer's report: its one case, timed as another runner's, and its deadline
            deadline = command_deadline(cases[0])
        except ValueError as error:
            deadline = error
        return "command", list(bun_times(root)), deadline
    if root.tag != "testsuites" or root.attrib:
        return "other", list(bun_times([root] if root.tag == "testsuite" else root)), None  # Playwright's, say
    log = xml.with_suffix(".log") if xml.name != "test.xml" else xml.with_name("test.log")
    return "go", list(go_times(root, log, threshold)), None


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
    start = root if kind == "bun" or root.tag != "testsuite" else [root]  # where case_times starts bun_times
    names, pending = [], [(child, ()) for child in reversed(list(start))]
    while pending:  # bun_times's order and names, without recursion
        element, path = pending.pop()
        if element.tag == "testsuite":
            pending.extend((child, (*path, element.get("name", ""))) for child in reversed(list(element)))
        elif element.tag == "testcase" and failed(element):
            names.append(" > ".join((*path, element.get("name", ""))))
    return names


def found_reports(dirs, bep=None):
    """XML copies and Go clocks by target and attempt path, and directories with a bare test.log."""
    reports = defaultdict(lambda: defaultdict(list))
    bare = defaultdict(list)
    clocks = defaultdict(lambda: defaultdict(list))
    for top in dirs:
        if not Path(top).is_dir():
            if not bep:
                raise ValueError(f"{top} is no directory")
            print(f"slow tests: {top} is no directory; {bep} says which reports each target must have")
            continue
        top = Path(top).resolve()
        for directory, subdirectories, files in os.walk(top):
            relative = Path(directory).relative_to(top)
            outputs = [name for name in subdirectories if name == "test.outputs"]
            if relative.name == "test_attempts":
                outputs.extend(name for name in subdirectories if ATTEMPT_OUTPUTS.fullmatch(name)
                               and name != "test.outputs" and not Path(directory, name, "test.outputs").is_dir())
            subdirectories[:] = [name for name in subdirectories if name != "test.outputs"]
            parts = relative.parts
            while parts and ATTEMPT_DIR.fullmatch(parts[-1]):
                parts = parts[:-1]
            target = "/".join(parts)
            for name in sorted(name for name in files if REPORT.fullmatch(name)):
                reports[target][str(relative / name)].append(Path(directory, name))
            for name in sorted(outputs):
                paths = list(go_clock_paths(Path(directory, name)))
                if paths:
                    report = (relative / name).with_suffix(".xml")
                    clocks[target][report.as_posix()].append((top / report, paths))
            if "test.log" in files and "test.xml" not in files:
                bare[target].append(directory)
    return reports, bare, clocks


def read_bep(path):
    """({target path: {label, keys, cached, results, final}}, [labels without results], whether the file holds
    Bazel's last event). keys counts the results of each (run, shard, attempt), one per configuration,
    and cached those from the cache; results holds each result's attempt, configuration, report
    names, status and time; final maps each configuration to the target's summary status."""
    attempts, summaries, read, last = {}, defaultdict(dict), 0, False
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
                outputs = [output.get("name") for output in result.get("testActionOutput") or []]
                clocks = {name for name in outputs if isinstance(name, str) and GO_OUTPUT.fullmatch(name)}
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
            entry["results"].append({"key": key, "config": config, "wrote": "test.xml" in outputs, "clocks": clocks,
                                     "status": result.get("status", ""),
                                     "millis": None if millis is None else int(millis),
                                     "hash": hashlib.sha256(config.encode()).hexdigest()})  # ci's report path names it
    if not read:
        raise ValueError(f"{path} holds no build event")
    for entry in attempts.values():
        entry["final"] = summaries.get(entry["label"], {})
    with_results = {entry["label"] for entry in attempts.values()}
    return attempts, sorted(set(summaries) - with_results), last


def within(path, target):
    """The part of a report's path below its target's directory: no other directory name says its attempt."""
    text, marker = str(path), f"{target}/"
    at = text.rfind(f"/{marker}")
    return text[at + len(marker) + 1:] if at >= 0 else text[len(marker):] if text.startswith(marker) else text


def attempt_of(report, keys):
    """The (run, shard, attempt) a report's path names, or None where it does not say."""
    found = re.search(r"(?:^|/)run-(\d+)-shard-(\d+)-attempt-(\d+)(?:/|$)", report)
    if found:
        return tuple(map(int, found.groups()))
    if re.search(r"(^|/)[0-9a-f]{64}(/|$)", report):
        return None
    run = int(found.group(1)) if (found := re.search(r"(?:^|/)run_(\d+)_of_\d+/", report)) else 1
    shard = int(found.group(1)) if (found := re.search(r"(?:^|/)shard_(\d+)_of_\d+/", report)) else 1
    if found := re.search(r"test_attempts/attempt_(\d+)\.xml$", report):
        return run, shard, int(found.group(1))
    tried = [key[2] for key in keys if key[:2] == (run, shard)]
    return (run, shard, max(tried)) if tried else None


PASSING = {"PASSED", "FLAKY"}
NO_STATUS = {"", "NO_STATUS"}  # an attempt Bazel gave no status: no failure, and no disagreement


def failed_itself(result):
    """Whether a result's own attempt failed: a status Bazel gives, and not a passing one."""
    return result["status"] not in PASSING | NO_STATUS


def judge(dirs, rows, bep=None):
    limits = {(label, case): seconds for (label, case), (seconds, _) in rows.items() if case != TARGET}
    lowest = defaultdict(lambda: LIMIT)
    for (label, _), limit in limits.items():
        lowest[label] = min(lowest[label], limit)
    reports, bare, clock_paths = found_reports(dirs, bep)
    archive_dirs = {Path(bep).resolve().parent / name for name in ("test-reports", "failed-tests")} if bep else set()
    attempts, without_results, complete = read_bep(bep) if bep else ({}, [], True)
    refused, unreadable, kinds = [], [], defaultdict(int)
    timed = native_timed = missing_clocks = over = unknown = target_timed = cached_targets = failed_named = 0
    if not complete:
        unreadable.append(f"{bep} ends before Bazel's last event, so the attempts after it are unknown")
    if bep:
        stale = sorted(set(reports) - set(attempts))
        if stale:
            print(f"slow tests: {len(stale)} target(s) have a test.xml here and no attempt in {bep}; "
                  f"not judged: {', '.join(stale[:5])}")
        reports = {target: found for target, found in reports.items() if target in attempts}
        clock_paths = {target: found for target, found in clock_paths.items() if target in attempts}
    for target in sorted(set(reports) | set(attempts) | set(clock_paths)
                         | (set(bare) & set(attempts) if bep else set(bare))):
        found, entry = reports.get(target, {}), attempts.get(target)
        found_clocks = clock_paths.get(target, {})
        label = entry["label"] if entry else label_of(target)
        row_label = unshard(re.sub(r"^@@?", "", label))
        cached_targets += bool(entry and +entry["cached"])
        results, final = (entry["results"], entry["final"]) if entry else ([], {})

        def failing(index, whole=False):
            """The failing summary statuses of a result's configuration (every configuration's, for a report
            no result owns); empty unless Bazel failed it. For one result whose attempt key has one status,
            unless whole, also empty unless the attempt itself failed: a passing shard or attempt of a
            failed target, or one with no status, is judged like any other. A report no result owns, and an
            attempt whose configurations disagree, keep the target's status alone."""
            status_of = lambda result: final.get(result["config"], final.get("", ""))  # no summary: not failed
            statuses = {status_of(results[index])} if index is not None else {status_of(result) for result in results} or {""}
            if statuses & (PASSING | {""}):
                return []
            if whole or index is None or results[index]["key"] in conflicted:
                return sorted(statuses)
            return sorted(statuses) if failed_itself(results[index]) else []

        report_paths = found.keys() | found_clocks.keys()
        collected_retry = any(re.match(r"run-1-shard-1-attempt-(?!1/)\d+/", within(path, target))
                              for path in report_paths)
        unsuffixed = (Path(target) / "test.xml").as_posix()
        first_report_paths = [*found.get(unsuffixed, ()), *(xml for xml, _ in found_clocks.get(unsuffixed, ()))]
        collected_retry |= any(xml.is_relative_to(root) for xml in first_report_paths for root in archive_dirs)

        def owner_of(report):
            """The index of the one result that wrote the report, where its path says; else None."""
            if not entry:
                return None
            report = within(report, target)
            key = attempt_of(report, entry["keys"])
            if report == "test.xml" and collected_retry:
                key = (1, 1, 1)
            digest = found_digest.group(1) if (found_digest := re.search(r"(?:^|/)([0-9a-f]{64})(?:/|$)", report)) else None
            if digest and key is None:
                key = (1, 1, 1)  # ci names a first attempt run in two configurations by its configuration alone
            mine = [index for index, result in enumerate(results) if result["key"] == key and digest in (None, result["hash"])]
            return mine[0] if len(mine) == 1 else None

        owners = [owner_of(report) for report in found]
        loose = owners.count(None)
        counted, problems, conflicts = {}, [], []  # problems: (index of the result, or None, reason)
        statuses = defaultdict(set)  # the statuses Bazel gave each attempt key: a missing one disagrees with none
        for result in results:
            statuses[result["key"]].update({result["status"]} - NO_STATUS)
        for key, seen in sorted(statuses.items()):
            if len(seen) > 1:
                conflicts.append(f"attempt {key} has the statuses {', '.join(sorted(seen))} in its configurations, "
                                 "so which report is which is unknown")
        conflicted = {key for key, seen in statuses.items() if len(seen) > 1}
        unclaimed = [index for index, result in enumerate(results) if result["wrote"] and index not in owners]
        for index, result in enumerate(results):
            if not result["wrote"]:
                problems.append((index, f"attempt {result['key']} ran and left no test.xml"))
            elif index in unclaimed and loose < len(unclaimed):
                problems.append((index, f"attempt {result['key']} wrote a test.xml that the directories do not hold"))
            elif index in unclaimed:
                problems.append((index, f"attempt {result['key']}'s test.xml cannot be told from another's by its path"))
            if result["status"] == "TIMEOUT" and len(statuses[result["key"]]) == 1:
                problems.append((index, f"attempt {result['key']} timed out, so its report may lack the case that hung"))
        for directory in bare.get(target, ()):
            problems.append((owner_of(f"{directory}/test.xml"), f"{directory} holds test.log and no test.xml"))
        failed = defaultdict(list)  # (key, configuration) of each owned attempt that failed itself: its failing cases
        observed_clocks = defaultdict(set)
        for report in sorted(report_paths):
            index = owner_of(report)
            key = results[index]["key"] if index is not None else attempt_of(within(report, target), entry["keys"]) if entry else None
            cached = bool(entry) and (entry["cached"][key] == entry["keys"][key] > 0 if key else
                                      +entry["cached"] == entry["keys"])
            has_companion = not bep or (index is not None and results[index]["wrote"]
                                        and GO_XML_CLOCK in results[index]["clocks"])
            clocks_by_xml, timings = {}, []
            for xml, paths in found_clocks.get(report, ()):
                observed_clocks[index].update(name for name, _ in paths)
                clocks, xml_cases, clock_problems = go_clocks(paths)
                clocks_by_xml[xml] = xml_cases if has_companion else set()
                for reason in clock_problems:
                    print(f"slow tests: {label}: Go clock unavailable: {reason}")
                missing_clocks += len(clock_problems)
                timings.extend((case, took, GO_CLOCK, None) for case, took in clocks.items())
            copies = found.get(report, ())
            for xml in copies:
                try:
                    kind, times, deadline = case_times(xml, lowest[row_label])
                except ValueError as error:
                    problems.append((index, str(error)))
                    continue
                if index is not None and failed_itself(results[index]):
                    failed[(results[index]["key"], results[index]["config"])].append(failed_cases(xml, kind))
                kinds[kind] += 1
                if not times and kind != "bazel":
                    problems.append((index, f"{xml} holds no case"))
                xml_cases = clocks_by_xml.get(xml, ())
                if index is not None and len(copies) == len(clocks_by_xml) == 1:
                    xml_cases = next(iter(clocks_by_xml.values()))
                xml_counts = Counter(case for case, took, _ in times if took is not None)
                for case, took, how in times:
                    if took is None:
                        problems.append((index, how))
                    elif kind != "go" or case not in xml_cases or xml_counts[case] != 1:
                        timings.append((case, took, how, deadline))
            for case, took, how, deadline in timings:
                row = limits.get((row_label, case))
                if isinstance(deadline, ValueError):  # a row decides without it; else the case is unreadable
                    if row is None:
                        problems.append((index, str(deadline)))
                        continue
                    deadline = None
                own = row if row is not None else max(LIMIT, deadline or 0)  # this report's own limit
                rank = (took - own, -own, took)  # furthest over its own limit; with one limit, the slowest
                if case not in counted or rank > counted[case][0]:
                    counted[case] = (rank, took, how, cached, deadline)
        for index, result in enumerate(results):
            for name in sorted(result["clocks"] - observed_clocks[index]):
                print(f"slow tests: {label}: Go clock unavailable: attempt {result['key']} lists {name}, "
                      "but the directories do not hold it")
                missing_clocks += 1
        for (key, config), found_names in sorted(failed.items()):
            status = next(result["status"] for result in results if (result["key"], result["config"]) == (key, config))
            where = f" in configuration {config[:12]}" if sum(result["key"] == key for result in results) > 1 else ""
            names = list(dict.fromkeys(name for found in found_names if found for name in found))
            if names:
                print(f"slow tests: {label}: attempt {key}{where} {status}, failing {', '.join(names)}")
            elif all(found is None for found in found_names):
                print(f"slow tests: {label}: attempt {key}{where} {status} (Bazel's own report, with no case of the runner)")
            else:
                print(f"slow tests: {label}: attempt {key}{where} {status}, and its test.xml names no failing case")
        named = False
        for reason in conflicts:
            if failing(None, whole=True):
                print(f"slow tests: {label} ({'/'.join(failing(None, whole=True))}): {reason}; Bazel failed it, so it is named, not judged")
                named = True
            else:
                unreadable.append(f"{label}: {reason}")
        by_time = defaultdict(list)
        for index, reason in problems:
            if not entry:
                unreadable.append(f"{label}: {reason}, and no build event file gives its time")
            elif failing(index):
                print(f"slow tests: {label} ({'/'.join(failing(index))}): {reason}; Bazel failed it, so it is named, not judged")
                named = True
            else:
                by_time[index].append(reason)
        failed_named += named
        if by_time:
            group = [results[index] for index in by_time if index is not None]
            group += results if None in by_time else []  # a report no result owns: the slowest result counts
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
                    if not lacking:
                        print(f"slow tests: {label}: {reasons}; judged by its attempt time: {took:.1f} s{listed}")
                elif limit is None:
                    refused.append(f"{label} took {took:.1f} s in one attempt ({reasons}): over {LIMIT} s, and "
                                   f"{EXCEPTIONS} has no row `{label} {WHOLE}`: cut it to {LIMIT} s or less")
                else:
                    refused.append(f"{label} took {took:.1f} s in one attempt ({reasons}): over the {limit} s its "
                                   f"row `{label} {WHOLE}` gives: cut it to {limit} s or less")
        for case, (_, took, how, cached, deadline) in sorted(counted.items()):
            timed += 1
            native_timed += how == GO_CLOCK
            unknown += how == MISSING_LOG
            over += took > LIMIT
            limit = limits.get((row_label, case))
            recorded = limit is None and deadline is not None and deadline > LIMIT  # it only raises 60 s; a row decides
            if recorded:
                limit = deadline
            allowed = LIMIT if limit is None else limit
            note = (f" ({how})" if how else "") + (CACHED if cached else "")
            if took <= allowed:
                if took > LIMIT and recorded:
                    print(f"slow tests: {label} {case} took {took:.1f} s, within the {limit} s deadline its command "
                          f"report records{note}")
                elif took > LIMIT:
                    print(f"slow tests: {label} {case} took {took:.1f} s and is listed in {EXCEPTIONS} "
                          f"for {limit} s{note}")
                elif how == MISSING_LOG:
                    print(f"slow tests: {label} {case}: {how} ({took:.1f} s)")
            elif limit is None:
                refused.append(f"{label} {case} took {took:.1f} s, over {LIMIT} s, and {EXCEPTIONS} "
                               f"does not name it: cut it to {LIMIT} s or less{note}")
            elif recorded:
                refused.append(f"{label} {case} took {took:.1f} s, over the {limit} s deadline its command report "
                               f"records: cut it to {limit} s or less{note}")
            else:
                refused.append(f"{label} {case} took {took:.1f} s, over the {limit} s its row in {EXCEPTIONS} "
                               f"gives: cut it to {limit} s or less{note}")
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
    if without_results:
        print(f"slow tests: {len(without_results)} target(s) without a test result, not judged: "
              f"{', '.join(without_results[:10])}")
    print(f"slow tests: timed {timed} cases in {sum(kinds.values())} test.xml of {len(reports)} targets "
          f"(Go {kinds['go']}, Bun {kinds['bun']}, command {kinds['command']}, other runners' {kinds['other']}; "
          f"not timed: Bazel's own {kinds['bazel']}); "
          f"{native_timed} from native Go case clocks, {missing_clocks} Go clock file(s) unavailable; "
          f"{over} over {LIMIT} s, {len(refused)} refused, {len(unreadable)} unreadable, "
          f"{unknown} unknown (a parallel test whose suite took over {LIMIT} s and whose test.log is missing); "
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
    """{label: its CI limit, or its lowest deadline: tag where that is lower} of the tests. check()
    compares an existing target's limit with its limit at the change base, and the limit of a new
    target that takes a shard with its source's; any other move counts the timeout alone."""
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


def targetless_rows(graph, rows):
    """A refusal for each row whose label is no test target of the tree. A row for //pkg:name also
    stays while a target //pkg:name_shard_<n> exists, since it covers those parts; a row that names
    one part needs that part. Labels are compared as Bazel writes them, so a target that moved to
    another package leaves its old row refused. Such a row outlives the test it was written for: it
    allows nothing, and it reads as an allowance that still holds."""
    tests = set(graph.tests())
    families = {unshard(label) for label in tests}
    refused = []
    for label, case in sorted(rows):
        if label in tests:
            continue
        if re.search(SHARD_PART, label):
            refused.append(f"{EXCEPTIONS}: {label} {case}: no test target is {label}; remove the row")
        elif label not in families:
            refused.append(f"{EXCEPTIONS}: {label} {case}: no test target is {label} or one of its "
                           "_shard_<n> parts; remove the row")
    return refused


def check(graph, base_graph, head=None, base=None):
    """The problems of the tree against the change base. base_graph None: no base to compare."""
    from ratchet_moves import take_shard

    head = head or Tree()
    problems = []
    try:
        rows = read_rows(head.read(EXCEPTIONS) or "", EXCEPTIONS)
    except ValueError as error:
        return [str(error)]
    if base_graph is None or base is None:
        print("slow tests: comparison UNKNOWN (no change base). Checked exception row syntax only.")
        return problems
    if not base_graph.tests():
        return [*problems, "comparison UNKNOWN: the change base's rule graph holds no test"]
    base_text = base.read(EXCEPTIONS)
    if base_text is None and base.read("bazel/slow_tests.py") is None:
        print(f"slow tests: the change base has no {EXCEPTIONS}; this change brings it, so its rows are its seed")
        base_rows = {key: row for key, row in rows.items() if key[0] == unshard(key[0])}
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
    deadlines, old_deadlines = deadline_limits(graph, now, problems), deadline_limits(base_graph, before, problems)
    shards, old_shards = shard_counts(graph, now, problems), shard_counts(base_graph, before, problems)
    names = split_names(now, before)
    now, before, deadlines, old_deadlines, shards, old_shards = (
        {names[label]: value for label, value in found.items()}
        for found in (now, before, deadlines, old_deadlines, shards, old_shards))
    held = held_to(now, before)
    for label, source in held.items():
        (size, timeout, limit), (old_size, old_timeout, old_limit) = now[label], before[source]
        if SIZES.index(size) > SIZES.index(old_size):
            problems.append(f"{label}: size rose from {old_size} to {size}")
        if TIMEOUTS.index(timeout) > TIMEOUTS.index(old_timeout):
            problems.append(f"{label}: timeout rose from {old_timeout} to {timeout}")
    for label, source in held.items():
        if label not in deadlines or source not in old_deadlines:
            continue
        if deadlines[label] > old_deadlines[source] and TIMEOUTS.index(now[label][1]) <= TIMEOUTS.index(before[source][1]):
            problems.append(f"{label}: its limit rose from {old_deadlines[source]} s to {deadlines[label]} s (deadline: tag)")
    moved_from, taken = {}, {}
    moved, base_by_path = set(), {(path_of(label), case): row for (label, case), row in base_rows.items()}
    for (label, case), (seconds, note) in sorted(rows.items()):
        if (path_of(label), case) in base_by_path:  # one row however its label is spelled
            old = base_by_path[path_of(label), case][0]
            if seconds is not None and old is not None and seconds > old:
                problems.append(f"{EXCEPTIONS}: {label} {case}: its limit rose from {old} s to {seconds} s; no "
                                "change may raise a row's limit")
            continue
        whole = unshard(label)
        if whole != label:
            if (base_text is None or (path_of(whole), TARGET) not in base_by_path
                    or whole not in before or not above(before[whole])):
                problems.append(f"{EXCEPTIONS}: {label} has no whole-target allowance at the change base")
                continue
            if label not in now or label in before or whole not in now:
                problems.append(f"{EXCEPTIONS}: {label} must be added as a shard of the existing {whole}")
                continue
        source = None
        if match := MOVED.fullmatch(note):
            named = names.get(match.group(1), match.group(1).removesuffix(FIRST_PART))
            source = named, TARGET if case == TARGET else match.group(2) or TARGET
        shard = case == TARGET and source is not None and source[0] in now and above(now[source[0]])
        if source is None or (path_of(source[0]), source[1]) in moved:
            problems.append(f"{EXCEPTIONS}: {label} {case} is a row added after the change base; no change "
                            f"may add one (cut the {'target' if case == TARGET else 'case'} to {LIMIT} s), "
                            "except a move, whose note reads `moved from <label> <case>` once per removed row")
            continue
        if not shard:
            moved.add((path_of(source[0]), source[1]))
        if (case == WHOLE) != (source[1] == WHOLE):
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}: a row for a target's "
                            f"time ({WHOLE}) moves only from another such row")
        elif case == TARGET:
            old = before.get(source[0])
            if old is None or not above(old):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, which is no test above {LIMIT} s "
                                "at the change base that this change removes or cuts")
            elif label in now and (SIZES.index(now[label][0]) > SIZES.index(old[0]) or now[label][2] > old[2]):
                problems.append(f"{EXCEPTIONS}: {label} ({now[label][0]}, {now[label][2]} s) is above "
                                f"{source[0]} ({old[0]}, {old[2]} s), the target it moves from")
            elif shard and label in now and now[label][:2] != old[:2]:
                problems.append(f"{EXCEPTIONS}: {label} ({now[label][0]}, {now[label][1]}) takes a shard of "
                                f"{source[0]} ({old[0]}, {old[1]}): a test that takes a shard keeps the size and "
                                "timeout of its source")
            elif shard and label in deadlines and deadlines[label] > old_deadlines.get(source[0], old[2]):
                problems.append(f"{EXCEPTIONS}: {label}: its limit of {deadlines[label]} s is above the "
                                f"{old_deadlines.get(source[0], old[2])} s of {source[0]}, the target it takes a "
                                "shard of")
            elif shard and (problem := take_shard(taken, source[0], label, shards, old_shards)):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, which this change keeps above "
                                f"{LIMIT} s rather than removes or cuts, and {problem}")
            elif not shard and label in shards and label not in before and (
                source[0] not in now or shards.get(source[0]) == 1
            ):
                moved_from[label] = source[0]
        elif source not in base_rows or (path_of(source[0]), source[1]) in {(path_of(l), c) for l, c in rows}:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}, which is no row of "
                            "the change base that this change removes")
        elif base_rows[source][0] is None or seconds > base_rows[source][0]:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves with {seconds} s, above the limit of "
                            f"{' '.join(source)}")
    for label, count in sorted(shards.items()):
        old = old_shards.get(moved_from.get(label, label), 1)
        if count > old:
            problems.append(f"{label}: shard_count rose from {old} to {count}; each shard "
                            "gets the whole limit, so use no more shards than the change base")
    added = {label for label, case in rows.keys() - base_rows.keys() if case == TARGET}
    takers = {label for labels in taken.values() for label in labels}
    freed = sum(above(budget) and not (label in now and above(now[label]))
                for label, budget in before.items()) - len(added - takers)
    for label in sorted(now.keys() - before.keys()):
        if not above(now[label]) or label in added:
            continue
        whole = unshard(label)
        if whole in added and now.get(whole) == now[label] and freed > 0:
            freed -= 1
        else:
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
