#!/usr/bin/env python3
"""What each test leg of .github/workflows/ci.yaml runs, read from the Bazel graph alone.

The `targets` job runs this program after .github/scripts/ci-route.sh has named the run's route
and .github/scripts/edited-migrations-base.sh its base. Two commands:

select --route <route> [--job <job>] --execution <file> [--impacted <file> --base <sha>] --out <dir>
  1. The population: `tests(<universe>)` without the tests tagged ci-inner, the inner tests of the
     wrappers, which only their wrapper runs, and without the tests tagged graph-audit, the graph
     audits that .github/scripts/graph-checks.sh runs itself exactly once per admitted route:
     last in test-arm64 leg 3 on pull_request, group, full and named test-arm64 dispatches, or in
     targets on release and other named dispatches. This placement changes no test population.
     The repository-cache fill still fetches the audits. The universe is the impacted targets
     .github/scripts/ci-targets/impacted.sh wrote on the pull_request route (all of them, //...,
     where it wrote that pattern), and //... on every other route: group (a merge group or the
     train) requests every required test, and Bazel's test cache answers the ones the change did
     not touch (root R6), so bazel-diff serves pull requests alone.
     The widening rules, on the pull_request route: a change between --base and HEAD to a file a
     run of ci.yaml executes selects //..., every test the run can select, and Bazel's test cache
     then decides what executes. Those files are no input of any test, so the graph cannot reach the
     tests from them. --execution is the JSON that `bazel run //tools/bazelci/cmd/ci-executed`
     prints from repositoryinputs.ExecutedByCI: its Files and Data, plus the source and BUILD
     files of the Bazel tools it runs (`deps(set(<Tools>))`). Another workflow, action or script
     reaches only the targets that declare it. So does a change that adds, removes or edits a line
     of .bazelrc that sets an option, which can change what any test runs while no test's data
     holds the file; a change to a comment or a blank line alone widens nothing.
  2. The classes, from the tags: `browser`; `x86_64` without browser; arm64, the rest. Each class
     is one test job: test-browser, test-x86_64 and test-arm64.
  3. What the route leaves out or keeps: every route leaves out the tests tagged native-envoy-go,
     whose tests the retained native envoy-go-legs or envoy-go-race-docs job runs, so no test runs
     twice in a run (the change that moves such a job's tests to Bazel takes the tag off with the
     job); pull_request leaves out the tests tagged slow (placed in the merge group) and those tagged
     merge-group-placement (a placement that rests on no reading: the work the two dispatch-two-builds jobs ran
     in the merge group before the graph chose CI's work, and the worker image, the image job of
     the suite whose tests need an image built at the head); group, and full when a
     workflow_dispatch starts it (a manual dispatch of main or main-bypass-check.yaml's), leave out
     the tests tagged merge-group-excluded; full keeps every other test; release keeps only the tests tagged
     release-comparison, which must all be x86_64, since the route starts test-x86_64 alone; named
     keeps only the named job's class, slow and merge-group-placement included (a retained native
     leg job selects nothing here).
  4. The partition of each class across its job's legs, which decides only where a test runs,
     never whether: with .github/ci/test-times.json, longest-processing-time packing over each
     test's pack_s; a test without a row runs, packed at the nearest-rank 90th percentile of the
     job's selected measurements (or of all rows, or at 60 seconds if there are no measurements).
     A notice names every estimated test. Without the table, sorted labels are dealt to the legs in
     turn.
  5. For each leg: its labels; bun_checkout, true where a test of it reaches @bun_checkout's
     install through its data; playwright, true where one reaches //packages/dispatch:e2e_data,
     the data of every Playwright consumer; machine_watch, true where it holds a test that needs
     unprivileged user namespaces (USERNS_TESTS); daily, its tests tagged daily-compare.
  6. Each leg's time limit, in minutes: its family's measured limit from the table (the pair limit
     on the scheduled run of main, which runs the daily pair), or the default while that is
     pending; where the leg holds a test whose own deadline (its tag deadline:<seconds>) plus the
     family's setup is longer, that.
  It writes, under --out: parts/<job>-<leg>.txt for every leg of every test job (one label a line,
  empty for an empty leg); selection.json, the manifest every leg validates before it runs
  (.github/scripts/ci-leg.sh validate); and browser-expected.json, each selected browser test's
  identity from its tags (e2e-lane and e2e-shard, or e2e-project), which ci-ok's browser row
  accounting reads. A browser test with neither identity, or both, refuses the selection. It
  appends `timeouts=<JSON>` to $GITHUB_OUTPUT, the one output ci.yaml reads, and only in each
  leg's timeout-minutes.

slow
  Checks the tag slow against the table's rows. A row's `slow` is true or false (absent is false): a test
  tagged slow whose row is not slow, and a slow row whose test lacks the tag, each refuse by name;
  a slow row whose test is gone only warns, since the change that deletes a test need not rewrite
  the table.
  A test measured above 600 seconds at its pull-request p90 runs in the merge group, not on pull
  requests: a row of placement pull_request whose pr_p90_s is above 600 must be slow, and one that
  is not refuses by name. A row may become slow at any time from those readings, and its slow names
  no issue and does not expire. A slow row keeps the evidence it was read from while its test ran on
  pull requests: a pr_p90_s above 600 seconds, the runs it was read from (pr_runs) and its number of
  samples (pr_samples). Placement pull_request reads them from the test's own pull-request runs;
  placement pre-cut, a test with no such run, also needs every owner of its work to have been kept
  off pull requests before the cut (each owner's `held` is true), and carries those owners' reading
  from before then. The tag merge-group-placement rests on no reading: such a test needs no slow
  row, and a test tagged both slow and merge-group-placement refuses. Without the table no test may
  carry slow.

Run from the repository's root. BAZEL names the Bazel command (default: bazel). select reads
GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_SHA, GITHUB_EVENT_NAME and GITHUB_REF from the
environment, as Actions sets them. A refusal prints an ::error:: line and exits 1.
"""

import argparse
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

# The test jobs of ci.yaml, each the class it runs and the legs of its literal matrix.
JOBS = {"test-arm64": ("arm64", 3), "test-x86_64": ("x86_64", 2), "test-browser": ("browser", 2)}
ROUTES = ("pull_request", "group", "full", "release", "named")
# The retained native leg jobs a dispatch may name: they select no test of the graph.
NATIVE_JOBS = ("envoy-go-legs", "envoy-go-race-docs")
# The tag of the tests a retained native leg job runs: no route selects them.
NATIVE_TAG = "native-envoy-go"
# The tag of the graph audits that .github/scripts/graph-checks.sh runs itself, once per admitted
# route in arm64 leg 3 or targets: no route selects them, so no leg's part holds one.
AUDIT_TAG = "graph-audit"
TIMES = Path(".github/ci/test-times.json")
# The tests that need unprivileged user namespaces, which the leg's preparation allows with
# `sysctl kernel.apparmor_restrict_unprivileged_userns=0` before any test runs: the machine
# watch's two (disk_watch.test.sh and scripts/e2e/lib's mount and PID namespaces) and the
# launcher's role-namespace tests, which today's daemon-go race job allowed them for.
USERNS_TESTS = frozenset({
    "//.github/scripts:disk_watch_test",
    "//scripts/e2e/lib:bun_test",
    "//packages/daemon/internal/launcher:launcher_test",
})
PLAYWRIGHT_DATA = "//packages/dispatch:e2e_data"
# @bun_checkout's install, as a label of the module's repository: `@bun_checkout//:install`, or
# its canonical form `@@+_repo_rules+bun_checkout//:install`, as query output prints it.
BUN_CHECKOUT_INSTALL = "bun_checkout//:install"
# GitHub's limit for a job that sets no timeout-minutes, and the most a hosted runner gives one.
DEFAULT_MINUTES = 360
MAX_MINUTES = 360
# A family's setup, before the table measures it: checkout, restores, installs and setup-bazel.
DEFAULT_SETUP_MINUTES = 15
# The pull-request 90th percentile above which a test is slow: it runs in the merge group, not on pull requests.
SLOW_P90_SECONDS = 600
# How many wrappers deep a test's data is followed for bun_checkout and playwright.
DATA_DEPTH = 4


class Refusal(Exception):
    pass


def bazel():
    return os.environ.get("BAZEL", "bazel")


def quoted_set(labels):
    return "set(" + " ".join(f'"{label}"' for label in sorted(labels)) + ")"


def query_xml(expression):
    """The rules `bazel query` answers for expression, by label: each one's kind, tags and data.
    The expression goes through --query_file, since an impacted set can hold thousands of labels."""
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(expression + "\n")
        path = handle.name
    try:
        result = subprocess.run([bazel(), "query", "--output=xml", "--noxml:default_values", f"--query_file={path}"],
                                capture_output=True, text=True)
    finally:
        os.unlink(path)
    if result.returncode != 0:
        sys.stderr.write(result.stderr)
        raise Refusal(f"bazel query exited {result.returncode} on {one_line(expression)}")
    rules = {}
    for element in ET.fromstring(result.stdout):
        if element.tag != "rule":
            continue
        lists = {item.get("name"): item for item in element.findall("list")}
        tags = [value.get("value") for value in lists["tags"].findall("string")] if "tags" in lists else []
        data = [value.get("value") for value in lists["data"].findall("label")] if "data" in lists else []
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data}
    return rules


def one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit] + "…"


def population(universe):
    """The tests of universe (a list of labels, or None for //...) without ci-inner."""
    if universe is not None and not universe:
        return {}
    pattern = "//..." if universe is None else quoted_set(universe)
    return query_xml(f'let t = tests({pattern}) in $t except attr(tags, "\\bci-inner\\b", $t)')


def main_repository_label(label):
    for prefix in ("@@//", "@//"):
        if label.startswith(prefix):
            return label[len(prefix) - 2:]
    return label if label.startswith("//") else None


def read_impacted(path):
    """The universe the impacted file names: None where it holds //..., else its labels of this
    repository (bazel-diff also hashes external repositories' targets, which hold no test of ours)."""
    labels = set()
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        if line == "//...":
            return None
        label = main_repository_label(line)
        if label is not None:
            labels.add(label)
    return sorted(labels)


def execution_inputs(path):
    """The shared Go closure's files/data and the source/build files of its Bazel-run tools."""
    try:
        execution = json.loads(Path(path).read_text())
    except (OSError, json.JSONDecodeError) as error:
        raise Refusal(f"cannot read CI execution inputs from {path}: {error}") from error
    if not isinstance(execution, dict) or any(
            not isinstance(execution.get(field), list)
            or not all(isinstance(item, str) for item in execution[field])
            for field in ("Files", "Data", "Tools")) or not execution["Files"]:
        raise Refusal(f"{path}: want Files, Data and Tools string lists, with nonempty Files")
    paths = set(execution["Files"]) | set(execution["Data"])
    if execution["Tools"]:
        dependencies = f'deps({quoted_set(execution["Tools"])})'
        expression = f'kind("source file", {dependencies}) + buildfiles({dependencies})'
        result = subprocess.run([bazel(), "query", "--output=label", expression],
                                capture_output=True, text=True)
        if result.returncode != 0:
            raise Refusal(f"cannot read CI tool dependencies: {one_line(result.stderr)}")
        for item in result.stdout.splitlines():
            label = main_repository_label(item)
            if label is not None:
                paths.add(label[2:].replace(":", "/", 1).lstrip("/"))
    return paths


def changed_files(base):
    """The repository paths that differ between base and HEAD, deleted and renamed ones included."""
    result = subprocess.run(["git", "diff", "--name-only", "--no-renames", base, "HEAD"],
                            capture_output=True, text=True)
    if result.returncode != 0:
        raise Refusal(f"git diff {base} HEAD failed, so whether the change touches what the run executes is "
                      f"unknown: {one_line(result.stderr)}")
    return set(result.stdout.split())


def bazelrc_options_changed(base):
    """Whether a line of .bazelrc that sets an option differs between base and HEAD: one added,
    removed or edited. Such a line can change what any test runs, and no test's data holds the
    file, so the graph reaches no test from it. A comment or a blank line sets nothing."""
    result = subprocess.run(["git", "diff", "--no-ext-diff", "--no-color", "--unified=0", base, "HEAD", "--", ".bazelrc"],
                            capture_output=True, text=True)
    if result.returncode != 0:
        raise Refusal(f"git diff {base} HEAD -- .bazelrc failed, so whether the change sets another option is "
                      f"unknown: {one_line(result.stderr)}")
    in_hunk = False
    for line in result.stdout.splitlines():
        if line.startswith("@@"):
            in_hunk = True
        elif in_hunk and line[:1] in ("+", "-") and line[1:].strip() and not line[1:].lstrip().startswith("#"):
            return True
    return False


def class_of(tags):
    if "browser" in tags:
        return "browser"
    return "x86_64" if "x86_64" in tags else "arm64"


def deadline_of(label, tags):
    values = [tag.split(":", 1)[1] for tag in tags if tag.startswith("deadline:")]
    if not values:
        return None
    if len(values) > 1 or not values[0].isdigit():
        raise Refusal(f"{label} carries the deadline tags {values}: a public test carries one, deadline:<whole seconds>")
    return int(values[0])


def browser_identity(label, tags):
    lanes = [tag.split(":", 1)[1] for tag in tags if tag.startswith("e2e-lane:")]
    shards = [tag.split(":", 1)[1] for tag in tags if tag.startswith("e2e-shard:")]
    projects = [tag.split(":", 1)[1] for tag in tags if tag.startswith("e2e-project:")]
    if projects and not lanes and not shards and len(projects) == 1:
        return {"label": label, "project": projects[0]}
    if lanes and shards and not projects and len(lanes) == 1 and len(shards) == 1 and shards[0].isdigit():
        return {"label": label, "lane": lanes[0], "shard": int(shards[0])}
    raise Refusal(f"browser test {label} carries no single identity: its tags must hold e2e-lane:<lane> and "
                  f"e2e-shard:<n>, or e2e-project:<project>, and not both (it holds {sorted(lanes + shards + projects)})")


def read_table(path=TIMES):
    if not path.exists():
        return None
    try:
        table = json.loads(path.read_text())
    except json.JSONDecodeError as error:
        raise Refusal(f"{path} is not JSON: {error}")
    if not isinstance(table, dict) or not isinstance(table.get("targets"), dict):
        raise Refusal(f"{path} holds no `targets` object")
    return table


def nearest_rank_p90(values):
    ordered = sorted(values)
    return ordered[math.ceil(0.9 * len(ordered)) - 1]


def pack(labels, legs, table, job):
    """Longest processing time first: each test, the longest first, onto the leg with the least
    time so far (the lower leg on a tie). Without the table, the sorted labels dealt in turn.

    A test the table holds no row for runs: it is packed at the nearest-rank 90th percentile
    of the job's measured tests, or of all measured rows, or at 60 seconds if neither exists.
    A notice names each estimated test. Returns parts and their estimated serial test work.
    Before a table exists each test is estimated at 60 seconds. A row whose test is gone is never selected."""
    parts = [[] for _ in range(legs)]
    if table is None:
        for index, label in enumerate(sorted(labels)):
            parts[index % legs].append(label)
        if labels:
            print(f"::notice::{job}: no table at {TIMES}; the default estimate is 60 s for each selected test: "
                  f"{', '.join(sorted(labels))}", file=sys.stderr)
        return parts, [60 * len(part) for part in parts]
    rows = table["targets"]

    def measured(label):
        seconds = (rows.get(label) or {}).get("pack_s")
        return seconds if is_seconds(seconds) else None

    times = {label: measured(label) for label in labels}
    missing = sorted(label for label, seconds in times.items() if seconds is None)
    if missing:
        known = [seconds for seconds in times.values() if seconds is not None]
        where = "the job's rows this run"
        if not known:
            known = [seconds for seconds in map(measured, rows) if seconds is not None]
            where = "the table's rows"
        if known:
            estimate = nearest_rank_p90(known)
            source = f"the 90th percentile of {where}"
        else:
            estimate = 60
            source = "the default estimate (no measured rows)"
        for label in missing:
            times[label] = estimate
        print(f"::notice::{job}: {len(missing)} test{'' if len(missing) == 1 else 's'} {'has' if len(missing) == 1 else 'have'} "
              f"no row in {TIMES} and {'is' if len(missing) == 1 else 'are'} packed at {estimate:g} s, "
              f"{source}: {', '.join(missing)}", file=sys.stderr)
    loads = [0.0] * legs
    for label in sorted(labels, key=lambda label: (-times[label], label)):
        leg = min(range(legs), key=lambda leg: (loads[leg], leg))
        parts[leg].append(label)
        loads[leg] += times[label]
    return [sorted(part) for part in parts], loads


def data_reach(labels, rules):
    """For each label, every data label it reaches through the data of this repository's rules,
    up to DATA_DEPTH wrappers deep. It loads only labels of this repository, so no external
    repository is fetched to answer it."""
    known = dict(rules)
    frontier = {data for label in labels for data in known[label]["data"]}
    for _ in range(DATA_DEPTH):
        load = {label for label in (main_repository_label(item) for item in frontier) if label} - set(known)
        if not load:
            break
        loaded = query_xml(quoted_set(load))
        known.update(loaded)
        for label in load - set(loaded):
            known[label] = {"kind": "file", "tags": [], "data": []}
        frontier = {data for label in loaded for data in loaded[label]["data"]}
    reach = {}
    for label in labels:
        seen, stack = set(), list(known[label]["data"])
        while stack:
            item = stack.pop()
            if item in seen:
                continue
            seen.add(item)
            inner = main_repository_label(item)
            if inner in known:
                stack.extend(known[inner]["data"])
        reach[label] = seen
    return reach


def limit_minutes(table, job, pair):
    limits = ((table or {}).get("limits") or {}).get(job) or {}
    limit = limits.get("pair_minutes" if pair else "ordinary_minutes")
    setup = limits.get("setup_minutes")
    return (limit if isinstance(limit, int) and limit > 0 else DEFAULT_MINUTES,
            setup if isinstance(setup, int) and setup >= 0 else DEFAULT_SETUP_MINUTES)


def select(args):
    if args.route not in ROUTES:
        raise Refusal(f"route {args.route!r} is none of {', '.join(ROUTES)}")
    if args.route == "named" and args.job not in (*JOBS, *NATIVE_JOBS):
        raise Refusal(f"the named route names job {args.job!r}, which is no job a dispatch can name")
    if args.route == "pull_request":
        if not args.impacted or not args.base:
            raise Refusal(f"the {args.route} route selects the impacted tests: pass --impacted and --base")
        universe = read_impacted(args.impacted)
        widening = sorted(changed_files(args.base) & execution_inputs(args.execution))
        if widening and universe is not None:
            print(f"select: the change touches what a run of ci.yaml executes ({', '.join(widening[:10])}"
                  f"{f' and {len(widening) - 10} more' if len(widening) > 10 else ''}), so every test is selected",
                  file=sys.stderr)
            universe = None
        if universe is not None and bazelrc_options_changed(args.base):
            print("select: the change adds, removes or edits an option line of .bazelrc, which can change what "
                  "any test runs, so every test is selected", file=sys.stderr)
            universe = None
    elif args.route == "named" and args.job in NATIVE_JOBS:
        universe = []
    else:
        # group (a merge group or the train) requests every required test, as full does, and
        # Bazel's test cache answers the ones the change did not touch: root R6.
        universe = None
    tests = population(universe)
    table = read_table()

    chosen = {job: [] for job in JOBS}
    expected = []
    for label in sorted(tests):
        tags = tests[label]["tags"]
        klass = class_of(tags)
        if NATIVE_TAG in tags or AUDIT_TAG in tags:
            continue
        if args.route == "pull_request" and ("slow" in tags or "merge-group-placement" in tags):
            continue
        manual_full = args.route == "full" and os.environ.get("GITHUB_EVENT_NAME") == "workflow_dispatch"
        if (args.route == "group" or manual_full) and "merge-group-excluded" in tags:
            continue
        if args.route == "release":
            if "release-comparison" not in tags:
                continue
            if klass != "x86_64":
                raise Refusal(f"{label} is tagged release-comparison and runs in the {klass} class, but the release "
                              f"route starts test-x86_64 alone: tag it x86_64 or take the tag off")
        job = next(job for job, (name, _) in JOBS.items() if name == klass)
        if args.route == "named" and job != args.job:
            continue
        chosen[job].append(label)
        if klass == "browser":
            expected.append(browser_identity(label, tags))

    selected = [label for labels in chosen.values() for label in labels]
    reach = data_reach(selected, tests)
    pair = os.environ.get("GITHUB_EVENT_NAME") == "schedule" and os.environ.get("GITHUB_REF") == "refs/heads/main"

    out = Path(args.out)
    (out / "parts").mkdir(parents=True, exist_ok=True)
    legs, timeouts = {}, {}
    for job, (_, count) in JOBS.items():
        limit, setup = limit_minutes(table, job, pair)
        legs[job] = {}
        parts, predicted = pack(chosen[job], count, table, job)
        for number, part in enumerate(parts, start=1):
            (out / "parts" / f"{job}-{number}.txt").write_text("".join(f"{label}\n" for label in part))
            reached = set().union(*(reach[label] for label in part)) if part else set()
            legs[job][str(number)] = {
                "labels": part,
                "predicted_test_seconds": predicted[number - 1],
                "bun_checkout": any(BUN_CHECKOUT_INSTALL in item for item in reached),
                "playwright": PLAYWRIGHT_DATA in reached,
                "machine_watch": any(label in USERNS_TESTS for label in part),
                "daily": [label for label in part if "daily-compare" in tests[label]["tags"]],
            }
            deadlines = [deadline_of(label, tests[label]["tags"]) or 0 for label in part]
            minutes = max([limit] + [math.ceil(seconds / 60) + setup for seconds in deadlines if seconds])
            if minutes > MAX_MINUTES:
                print(f"::warning::{job} leg {number} would need {minutes} minutes, above the {MAX_MINUTES} a hosted "
                      f"runner gives a job; it gets {MAX_MINUTES}", file=sys.stderr)
                minutes = MAX_MINUTES
            timeouts[f"{job}-{number}"] = minutes

    selection = {
        "run_id": os.environ.get("GITHUB_RUN_ID", ""),
        "run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT", ""),
        "head_sha": os.environ.get("GITHUB_SHA", ""),
        "route": args.route,
        "complete": True,
        "legs": legs,
    }
    (out / "selection.json").write_text(json.dumps(selection, indent=2, sort_keys=True) + "\n")
    (out / "browser-expected.json").write_text(json.dumps({"targets": expected}, indent=2) + "\n")
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a") as handle:
            handle.write(f"timeouts={json.dumps(timeouts, sort_keys=True, separators=(',', ':'))}\n")
    for job in JOBS:
        sizes = ", ".join(f"leg {leg}: {len(entry['labels'])}" for leg, entry in legs[job].items())
        print(f"{job}: {len(chosen[job])} tests ({sizes})", file=sys.stderr)
    print(f"partition: {'packed by ' + str(TIMES) if table is not None else 'dealt in turn (no ' + str(TIMES) + ')'}",
          file=sys.stderr)


def is_seconds(value):
    return not isinstance(value, bool) and isinstance(value, (int, float))


def row_slow(label, row):
    """The row's `slow`. A row of placement pull_request read above 600 seconds must be slow, since
    such a test runs in the merge group. A slow row must carry the pull-request p90 it was read at,
    above 600 seconds, with the runs it was read from and its number of samples: a slow test runs on
    no pull request and so gets no later sample, and the row keeps that evidence. A pre-cut row's
    reading is that of its work's owners before the cut, every one of which must have been kept off
    pull requests then."""
    slow = row.get("slow", False)
    if not isinstance(slow, bool):
        raise Refusal(f"{TIMES}'s row {label} says slow is {slow!r}, neither true nor false")
    placement = row.get("placement")
    p90, runs, samples = row.get("pr_p90_s"), row.get("pr_runs"), row.get("pr_samples")
    if not slow:
        if placement == "pull_request" and is_seconds(p90) and p90 > SLOW_P90_SECONDS:
            raise Refusal(f"{TIMES}'s row {label} reads a pull-request p90 of {p90} s, above {SLOW_P90_SECONDS}, and "
                          f"is not slow: a test measured above {SLOW_P90_SECONDS} s on pull-request runs runs in the "
                          f"merge group, so its row's slow is true and the test carries the tag slow")
        return False
    if placement == "pre-cut":
        owners = row.get("owners")
        if not isinstance(owners, list) or not owners:
            raise Refusal(f"{TIMES}'s row {label} is slow with placement pre-cut, and names no owner")
        if not all(isinstance(owner, dict) and owner.get("held") is True for owner in owners):
            raise Refusal(f"{TIMES}'s row {label} is slow with placement pre-cut, but not every owner of its work "
                          f"was kept off pull requests before the cut")
    elif placement != "pull_request":
        raise Refusal(f"{TIMES}'s row {label} is slow with placement {placement!r}, neither pull_request nor pre-cut")
    if (not is_seconds(p90) or not isinstance(runs, list) or not runs
            or isinstance(samples, bool) or not isinstance(samples, int) or samples < 1):
        raise Refusal(f"{TIMES}'s row {label} is slow with placement {placement}, and names no pr_p90_s, no pr_runs or "
                      f"no pr_samples it was read from on pull requests")
    if p90 <= SLOW_P90_SECONDS:
        raise Refusal(f"{TIMES}'s row {label} is slow, but its pull-request p90, {p90} s, is not "
                      f"above {SLOW_P90_SECONDS}")
    return True


def check_slow(_args):
    table = read_table()
    slow = set() if table is None else {label for label, row in table["targets"].items() if row_slow(label, row)}
    rules = query_xml('attr(tags, "\\bslow\\b", tests(//...))')
    tagged = {label for label, rule in rules.items() if "slow" in rule["tags"]}
    faults = [f"{label} is tagged slow and merge-group-placement: a test takes one of the two placements"
              for label in sorted(tagged) if "merge-group-placement" in rules[label]["tags"]]
    faults += [f"{label} is tagged slow, and {TIMES} records no slow row for it" +
               ("" if table is not None else f" (there is no {TIMES}, so no test may carry it)")
               for label in sorted(tagged - slow)]
    untagged = slow - tagged
    gone = untagged - set(population(None)) if untagged else set()
    for label in sorted(gone):
        print(f"::warning::{TIMES}'s row {label} is slow, and no such test exists: the next table drops it",
              file=sys.stderr)
    faults += [f"{TIMES}'s row {label} is slow, and the test lacks the tag" for label in sorted(untagged - gone)]
    if faults:
        raise Refusal("; ".join(faults))
    print(f"slow: {len(tagged)} tests carry the tag, one for each slow row of {TIMES} whose test exists"
          if table is not None else f"slow: no test carries the tag, and there is no {TIMES}", file=sys.stderr)


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    commands = parser.add_subparsers(dest="command", required=True)
    chooser = commands.add_parser("select")
    chooser.add_argument("--route", required=True)
    chooser.add_argument("--job", default="")
    chooser.add_argument("--impacted")
    chooser.add_argument("--base", help="the change's base, on the pull_request route")
    chooser.add_argument("--execution", required=True, help="the shared ci-executed command's JSON output")
    chooser.add_argument("--out", required=True)
    chooser.set_defaults(run=select)
    commands.add_parser("slow").set_defaults(run=check_slow)
    args = parser.parse_args(argv)
    try:
        args.run(args)
    except Refusal as refusal:
        print(f"::error::{refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
