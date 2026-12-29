#!/usr/bin/env python3
"""No slow test comes back: a test case over 60 s, or a raise of a test target's limit, fails.

`slow_tests.py cases [--bep FILE] [--exceptions FILE] DIR...` reads every test.xml under each DIR
(a bazel-testlogs tree, or ci's collected test-reports and failed-tests). For Go, Bazel identifies
the cap fragment declared by the tested action, and test-case-exceptions.tsv beside the exceptions
file supplies its caps. A lower entry in the timing exceptions still applies. With neither entry
the limit is 60 s. With --bep, Bazel's build event file says which attempts ran, which came from the
cache and which tests never started. Each case counts once per target, at its slowest report:
  0  every case it timed took no more than its limit;
  1  it refused a case (the case is named);
  2  it refused nothing, but could not read everything it had to: a test.xml that does not parse,
     holds no case or gives a time that is no finite number of seconds; an attempt that ran and left
     no test.xml; a target that timed out with Bazel's own report alone; a build event file without
     Bazel's last event; or no test.xml at all.

A Go top-level test's time is its <testsuite time> (RUN to PASS, its parallel subtests included)
when it never paused; when test.log shows `=== PAUSE <test>`, the suite time also counts the wait,
so its time is the longest <testcase time> in its suite. A top-level test that calls t.Parallel()
is so timed by its longest subtest, not by the wall time its parallel subtests take together.

check(), which bazel/test-inventory.sh runs, compares the tree with the change base and refuses: a
raise of a test target's size, timeout or shard_count (a deadline: tag counts for nothing); a raise
of a --test_timeout value as written in .bazelrc or a workflow; a new or changed rc import or
--bazelrc; a new test target above 60 s; a row added to the exceptions file; a row that names a
_shard_<n> part; and a raise of a row's seconds. The one row a change may add is a move: it names,
in its note, the row or target it replaces, which the same change removes, and each removed row has
one destination, with no more seconds than the row it replaces. The row of a new target covers its
_shard_<n> parts too, one for each further target above 60 s that the same change removes or cuts.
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
import tempfile
import xml.etree.ElementTree as ElementTree
from collections import Counter, defaultdict
from itertools import chain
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
MISSING_LOG = "test.log is missing, so it is read as paused: the longest case of its suite"
SHARD_PART = r"_shard_\d+$"
GO_CASE_NAME = r"(?:Test|Fuzz|Example)\w*"
GO_CASE_ID = re.compile(r'\["(' + GO_CASE_NAME + r')"\]')
GO_CAP_FRAGMENTS = "//bazel/casecap/fragments:"
GO_SERVICE_LINK = {"timed_service_test": "service", "service_test": "test", "service_test_binary": "test"}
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


def read_case_caps(path):
    """Return the Go caps and the full fragment rows of each public target."""
    go_caps, fragments = defaultdict(dict), defaultdict(dict)
    for number, line in enumerate(path.read_bytes().decode("utf-8").split("\n"), 1):
        if not line or (number == 1 and line == "public_target\trunner\tcase_id\tcap_seconds\tfrom"):
            continue
        fields = line.split("\t")
        if len(fields) != 5 or fields[1] not in ("go", "bun"):
            raise ValueError(f"{path}:{number}: malformed case exception")
        label, runner, case_id, limit, _ = fields
        if not re.fullmatch(r"//[^:\s]*:[^:\s]+", label) or not re.fullmatch(r"[1-9][0-9]{0,8}", limit):
            raise ValueError(f"{path}:{number}: malformed case exception")
        if case_id in fragments[label]:
            raise ValueError(f"{path}:{number}: duplicate case exception for {label} {case_id}")
        fragments[label][case_id] = limit
        if runner == "go":
            case = GO_CASE_ID.fullmatch(case_id)
            if not case:
                raise ValueError(f"{path}:{number}: malformed Go case identity")
            go_caps[label][case[1]] = int(limit)
    return go_caps, fragments


def fragment_bytes(rows):
    return "".join(f"{case}\t{limit}\n" for case, limit in sorted(rows.items())).encode("utf-8")


def query_go_case_rules(labels, workspace):
    """Read the exact test rules and their service launchers from the tested checkout."""
    targets = " ".join(json.dumps(label) for label in labels)
    query = (f"let tests = set({targets}) in let runners = $tests + labels(service, $tests) in "
             "$runners + labels(test, $runners)")
    bazel = os.environ.get("BAZEL", "bazel")
    with tempfile.NamedTemporaryFile("w", suffix=".query") as request:
        request.write(query + "\n")
        request.flush()
        try:
            result = subprocess.run(
                [bazel, "query", "--lockfile_mode=error", "--output=streamed_jsonproto", "--noproto:locations",
                 "--noproto:rule_inputs_and_outputs", "--noproto:flatten_selects",
                 "--proto:output_rule_attrs=env,env_inherit,service,test", f"--query_file={request.name}"],
                cwd=workspace, capture_output=True, text=True, timeout=75,
            )
        except subprocess.TimeoutExpired as error:
            raise ValueError("Bazel query for Go case caps did not finish in 75 seconds") from error
    if result.returncode:
        errors = result.stderr.strip().splitlines()
        reason = errors[-1] if errors else f"exit {result.returncode}"
        raise ValueError(f"Bazel query for Go case caps failed: {reason}")
    rules = {}
    for line in result.stdout.splitlines():
        record = json.loads(line)
        if record.get("type") == "RULE":
            rule = record["rule"]
            rules[rule["name"]] = rule["ruleClass"], {attr["name"]: attr for attr in rule.get("attribute", [])}
    return rules


def go_case_fragment(rules, label):
    """Find the fragment the Go wrapper receives on this rule's execution route."""
    fields = {"LEGION_CASE_CAP_TARGET", "LEGION_CASE_CAPS"}
    declarations, visited, current = [], set(), label
    while current:
        if current in visited or current not in rules:
            raise ValueError(f"{label}: no unique Bazel test rule at {current}")
        visited.add(current)
        kind, attrs = rules[current]
        link = attrs.get(GO_SERVICE_LINK.get(kind), {})
        env = attrs.get("env", {})
        inherit = attrs.get("env_inherit", {})
        if any("selectorList" in attr for attr in (env, inherit, link)):
            raise ValueError(f"{current}: configurable Go cap attributes have no single declaration")
        if fields.intersection(inherit.get("stringListValue", ())):
            raise ValueError(f"{label}: case cap cannot come from inherited environment")
        values = {pair["key"]: pair["value"] for pair in env.get("stringDictValue", ())}
        if fields.intersection(values):
            declarations.append(values)
        current = link.get("stringValue")
    if not declarations:
        return None
    if len(declarations) != 1 or declarations[0].get("LEGION_CASE_CAP_TARGET") != label:
        raise ValueError(f"{label}: missing or conflicting Go case cap target declaration")
    reference = declarations[0].get("LEGION_CASE_CAPS")
    if reference == "default":
        return None
    fragment = re.fullmatch(r"\$\(rlocationpath (//bazel/casecap/fragments:[^\s)]+)\)", reference or "")
    if not fragment:
        raise ValueError(f"{label}: invalid Go case cap fragment declaration")
    return fragment[1]


def go_caps_for_reports(labels, ledger):
    if not labels or ledger is None or not ledger.is_file():
        return {}
    rules = query_go_case_rules(sorted(labels), ledger.resolve().parent.parent)
    go_caps, fragments = read_case_caps(ledger)
    owners = defaultdict(list)
    for owner in fragments:
        owners[GO_CAP_FRAGMENTS + path_of(owner) + ".tsv"].append(owner)
    caps_by_action, checked = {}, set()
    for label in labels:
        try:
            fragment = go_case_fragment(rules, label)
            if fragment is None:
                caps_by_action[label] = label, {}
                continue
            if len(owners[fragment]) != 1:
                raise ValueError(f"{fragment}: no unique public target in {ledger}")
            owner, = owners[fragment]
            if fragment not in checked:
                file = ledger.parent / "casecap/fragments" / fragment.removeprefix(GO_CAP_FRAGMENTS)
                if file.read_bytes() != fragment_bytes(fragments[owner]):
                    raise ValueError(f"{file}: case caps differ from {ledger}")
                checked.add(fragment)
            caps_by_action[label] = owner, go_caps[owner]
        except (OSError, ValueError) as error:
            caps_by_action[label] = str(error)
    return caps_by_action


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


def go_samples(root):
    """The suite and longest case durations for each top-level Go case."""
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
                yield case.get("name", top), None, None, str(error)
        try:
            whole = seconds(suite)
        except ValueError as error:
            yield top, None, None, str(error)
            whole = None
        if not timed:
            continue  # no case of it has a time (each is named above); its suite time may include a pause
        longest = max(timed)
        yield top, longest if whole is None else whole, longest, ""


def go_times(samples, log, threshold, caps):
    paused = None
    for top, whole, longest, how in samples:
        if whole is None:
            yield top, None, how
            continue
        if whole > min(threshold, caps.get(top, LIMIT)) and whole > longest:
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


def read_case_report(xml):
    """Read the runner, its case durations, and failed case names from one XML report."""
    try:
        root = ElementTree.parse(xml).getroot()
    except (ElementTree.ParseError, OSError, LookupError, UnicodeError) as error:
        raise ValueError(f"{xml} does not parse: {error!r}") from error
    if root.get("name") == "bun test":
        return "bun", list(bun_times(root)), failed_cases(root, "bun")
    cases, suites = list(root.iter("testcase")), list(root.iter("testsuite"))
    if (len(cases) == len(suites) == 1 and cases[0].get("duration") is not None
            and cases[0].get("name") == suites[0].get("name")):
        return "bazel", [], None  # Bazel's own report has one case named as its suite.
    if root.tag != "testsuites" or root.attrib:
        content = [root] if root.tag == "testsuite" else root
        return "other", list(bun_times(content)), failed_cases(root, "other")
    return "go", list(go_samples(root)), failed_cases(root, "go")


def failed_cases(root, kind):
    """Name each failure or error in the parsed report using its runner's case style."""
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


def read_case_reports(reports, report_labels):
    parsed, go_labels = {}, set()
    for target, found in reports.items():
        for xml in chain.from_iterable(found.values()):
            if xml not in parsed:
                try:
                    parsed[xml] = read_case_report(xml)
                except ValueError as error:
                    parsed[xml] = "unreadable", (), str(error)
            if parsed[xml][0] == "go":
                go_labels.add(report_labels[target])
    return parsed, go_labels


def found_reports(dirs, bep=None):
    """({target path: {report path below its directory: [each copy]}}, {target path: [directory with
    test.log and no test.xml]}). ci copies each attempt's report into one of the directories, so a
    report at the same path under two of them is one report; each copy is read, and the slower time
    of each case counts. A directory that is absent is unreadable, except with a build event file,
    which counts the reports each target must have."""
    reports, bare = defaultdict(lambda: defaultdict(list)), defaultdict(list)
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
                reports[target][str(relative / name)].append(Path(directory, name))
            if "test.log" in files and "test.xml" not in files:
                bare[target].append(directory)
    return {target: dict(found) for target, found in reports.items() if found}, bare


def read_bep(path):
    """({target path: {label, keys, cached, results, final}}, [never started], whether the file holds
    Bazel's last event). keys counts the results of each (run, shard, attempt), one per configuration,
    and cached those from the cache; results holds each result's attempt, configuration, whether it
    wrote a test.xml, status and time; final maps each configuration to the target's summary status."""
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
                wrote = any(output.get("name") == "test.xml" for output in result.get("testActionOutput") or [])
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
                                     "millis": None if millis is None else int(millis),
                                     "hash": hashlib.sha256(config.encode()).hexdigest()})  # ci's report path names it
    if not read:
        raise ValueError(f"{path} holds no build event")
    for entry in attempts.values():
        entry["final"] = summaries.get(entry["label"], {})
    started = {entry["label"] for entry in attempts.values()}
    return attempts, sorted(set(summaries) - started), last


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


def judge(dirs, rows, bep=None, case_exceptions=None):
    limits = {(label, case): seconds for (label, case), (seconds, _) in rows.items() if case != TARGET}
    lowest = defaultdict(lambda: LIMIT)
    for (label, _), limit in limits.items():
        lowest[label] = min(lowest[label], limit)
    reports, bare = found_reports(dirs, bep)
    attempts, never, complete = read_bep(bep) if bep else ({}, [], True)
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
    report_labels = {target: re.sub(r"^@@?", "", attempts[target]["label"] if bep else label_of(target))
                     for target in reports}
    parsed, go_labels = read_case_reports(reports, report_labels)
    action_caps = go_caps_for_reports(go_labels, case_exceptions)
    for target in sorted(set(reports) | set(attempts) | (set(bare) & set(attempts) if bep else set(bare))):
        found, entry = reports.get(target, {}), attempts.get(target)
        label = entry["label"] if entry else label_of(target)
        row_label = unshard(re.sub(r"^@@?", "", label))
        go_policy = action_caps.get(report_labels.get(target), (row_label, {}))
        go_problem = isinstance(go_policy, str)
        if go_problem:
            unreadable.append(f"{label}: {go_policy}")
            go_label, go_caps = row_label, {}
        else:
            go_label, go_caps = go_policy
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

        def owner_of(report):
            """The index of the one result that wrote the report, where its path says; else None."""
            if not entry:
                return None
            report = within(report, target)
            key = attempt_of(report, entry["keys"])
            digest = found_digest.group(1) if (found_digest := re.search(r"(?:^|/)([0-9a-f]{64})(?:/|$)", report)) else None
            if digest and key is None:
                key = (1, 1, 1)  # ci names a first attempt run in two configurations by its configuration alone
            mine = [index for index, result in enumerate(results) if result["key"] == key and digest in (None, result["hash"])]
            return mine[0] if len(mine) == 1 else None

        owner = {report: owner_of(report) for report in found}
        loose = [report for report, index in owner.items() if index is None]
        owner = {report: index for report, index in owner.items() if index is not None}
        slowest, problems, conflicts = {}, [], []  # problems: (index of the result, or None, reason)
        statuses = defaultdict(set)  # the statuses Bazel gave each attempt key: a missing one disagrees with none
        for result in results:
            statuses[result["key"]].update({result["status"]} - NO_STATUS)
        for key, seen in sorted(statuses.items()):
            if len(seen) > 1:
                conflicts.append(f"attempt {key} has the statuses {', '.join(sorted(seen))} in its configurations, "
                                 "so which report is which is unknown")
        conflicted = {key for key, seen in statuses.items() if len(seen) > 1}
        unclaimed = [index for index, result in enumerate(results) if result["wrote"] and index not in owner.values()]
        for index, result in enumerate(results):
            if not result["wrote"]:
                problems.append((index, f"attempt {result['key']} ran and left no test.xml"))
            elif index in unclaimed and len(loose) < len(unclaimed):
                problems.append((index, f"attempt {result['key']} wrote a test.xml that the directories do not hold"))
            elif index in unclaimed:
                problems.append((index, f"attempt {result['key']}'s test.xml cannot be told from another's by its path"))
            if result["status"] == "TIMEOUT" and len(statuses[result["key"]]) == 1:
                problems.append((index, f"attempt {result['key']} timed out, so its report may lack the case that hung"))
        for directory in bare.get(target, ()):
            problems.append((owner_of(f"{directory}/test.xml"), f"{directory} holds test.log and no test.xml"))
        failed = defaultdict(list)  # (key, configuration) of each owned attempt that failed itself: its failing cases
        for report, copies in sorted(found.items()):
            index = owner.get(report)
            key = results[index]["key"] if index is not None else attempt_of(within(report, target), entry["keys"]) if entry else None
            cached = bool(entry) and (entry["cached"][key] == entry["keys"][key] > 0 if key else
                                      +entry["cached"] == entry["keys"])
            for xml in copies:
                kind, times, failure_names = parsed[xml]
                if kind == "unreadable":
                    problems.append((index, failure_names))
                    continue
                if index is not None and failed_itself(results[index]):
                    failed[(results[index]["key"], results[index]["config"])].append(failure_names)
                kinds[kind] += 1
                if not times and kind != "bazel":
                    problems.append((index, f"{xml} holds no case"))
                    continue
                if kind == "bazel":
                    continue
                if kind == "go":
                    if go_problem:
                        continue
                    times = go_times(times, xml.with_suffix(".log"), lowest[go_label], go_caps)
                for case, took, how in times:
                    if took is None:
                        problems.append((index, how))
                        continue
                    case_key = case, kind == "go" and (go_label != row_label or case in go_caps)
                    if case_key not in slowest or took > slowest[case_key][0]:
                        slowest[case_key] = (took, how, cached)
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
        for (case, uses_go_caps), (took, how, cached) in sorted(slowest.items()):
            timed += 1
            unknown += how == MISSING_LOG
            over += took > LIMIT
            limit = limits.get((go_label if uses_go_caps else row_label, case))
            source = EXCEPTIONS
            declared = go_caps.get(case) if uses_go_caps else None
            if declared is not None and (limit is None or declared < limit):
                limit, source = declared, case_exceptions
            allowed = LIMIT if limit is None else limit
            note = (f" ({how})" if how else "") + (CACHED if cached else "")
            if took <= allowed:
                if took > LIMIT:
                    print(f"slow tests: {label} {case} took {took:.1f} s and is listed in {source} "
                          f"for {limit} s{note}")
                elif how:
                    print(f"slow tests: {label} {case}: {how} ({took:.1f} s)")
            elif limit is None:
                refused.append(f"{label} {case} took {took:.1f} s, over {LIMIT} s, and {EXCEPTIONS} "
                               f"does not name it: cut it to {LIMIT} s or less{note}")
            else:
                refused.append(f"{label} {case} took {took:.1f} s, over the {limit} s its row in {source} "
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
    if never:
        print(f"slow tests: {len(never)} test(s) never started, so none is judged: {', '.join(never[:10])}")
    print(f"slow tests: timed {timed} cases in {sum(kinds.values())} test.xml of {len(reports)} targets "
          f"(Go {kinds['go']}, Bun {kinds['bun']}, other runners' {kinds['other']}; not timed: Bazel's own {kinds['bazel']}); "
          f"{over} over {LIMIT} s, {len(refused)} refused, {len(unreadable)} unreadable, "
          f"{unknown} unknown (a parallel test whose suite exceeded a timing limit and whose test.log is missing); "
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
    moved, base_by_path = set(), {(path_of(label), case): row for (label, case), row in base_rows.items()}
    for (label, case), (seconds, _) in sorted(rows.items()):
        if (label, case) in prohibited:
            continue
        if (path_of(label), case) in base_by_path:  # one row however its label is spelled
            old = base_by_path[path_of(label), case][0]
            if seconds is not None and old is not None and seconds > old:
                problems.append(f"{EXCEPTIONS}: {label} {case}: its limit rose from {old} s to {seconds} s; no "
                                "change may raise a row's limit")
            continue
        source = sources.get((label, case))
        if source is None or (path_of(source[0]), source[1]) in moved:
            problems.append(f"{EXCEPTIONS}: {label} {case} is a row added after the change base; no change "
                            f"may add one (cut the {'target' if case == TARGET else 'case'} to {LIMIT} s), "
                            "except a move, whose note reads `moved from <label> <case>` once per removed row")
            continue
        moved.add((path_of(source[0]), source[1]))
        if (case == WHOLE) != (source[1] == WHOLE):
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}: a row for a target's "
                            f"time ({WHOLE}) moves only from another such row")
        elif case == TARGET:
            old = before.get(source[0])
            if old is None or not above(old) or (source[0] in now and above(now[source[0]])):
                problems.append(f"{EXCEPTIONS}: {label} moves from {source[0]}, which is no test above {LIMIT} s "
                                "at the change base that this change removes or cuts")
            elif label in now and (SIZES.index(now[label][0]) > SIZES.index(old[0]) or now[label][2] > old[2]):
                problems.append(f"{EXCEPTIONS}: {label} ({now[label][0]}, {now[label][2]} s) is above "
                                f"{source[0]} ({old[0]}, {old[2]} s), the target it moves from")
        elif source not in base_rows or (path_of(source[0]), source[1]) in {(path_of(l), c) for l, c in rows}:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves from {' '.join(source)}, which is no row of "
                            "the change base that this change removes")
        elif base_rows[source][0] is None or seconds > base_rows[source][0]:
            problems.append(f"{EXCEPTIONS}: {label} {case} moves with {seconds} s, above the limit of "
                            f"{' '.join(source)}")
    added = {label for label, case in rows.keys() - base_rows.keys() if case == TARGET}
    freed = sum(above(budget) and not (label in now and above(now[label]))
                for label, budget in before.items() if label != NATIVE_REFILL) - len(added)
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
        exceptions = Path(args.exceptions)
        rows = read_rows(exceptions.read_text(), exceptions)
        return judge(args.dirs, rows, args.bep, exceptions.with_name("test-case-exceptions.tsv"))
    except (OSError, ValueError) as error:
        print(f"slow tests UNREADABLE: {error}")
        return 2


if __name__ == "__main__":
    sys.exit(main())
