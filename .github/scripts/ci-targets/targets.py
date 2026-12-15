#!/usr/bin/env python3
"""What each test leg of .github/workflows/ci.yaml runs, read from the Bazel graph alone.

The `targets` job runs this program after .github/scripts/ci-route.sh has named the run's route
and .github/scripts/edited-migrations-base.sh its base. Two commands:

select --route <route> [--job <job>] --execution <file> [--impacted <file> --base <sha>] --out <dir>
  1. The population: `tests(<universe>)` without the tests tagged ci-inner, the inner tests of the
     wrappers, which only their wrapper runs, without the test executables a rig_binaries
     collector (packages/daemon/rig_binaries.bzl) holds, which the skill-scenario rig runs with
     its own -test.run selection, and without the tests tagged graph-audit, the graph
     audits that .github/scripts/graph-checks.sh runs itself exactly once per admitted route:
     last in test-arm64 leg 1 on pull_request, group, full and named test-arm64 dispatches, or in
     targets on release and other named dispatches. This placement changes no test population.
     The repository-cache fill still fetches the audits. The universe is the impacted targets
     .github/scripts/ci-targets/impacted.sh wrote on the pull_request route (all of them, //...,
     where it wrote that pattern), and //... on every other route: group (a merge group, the
     train or the merge bot's dispatch) requests every required test, and Bazel's test cache
     answers the ones the change did not touch (root R6), so bazel-diff serves pull requests alone.
     On the pull_request route an empty answer is a fault, not a pass: every tracked file is data
     of a //:tree check, so a change always reaches a test. The route refuses, as UNKNOWN, an
     impacted file whose lines name no target of this repository, and a change between --base and
     HEAD whose impacted targets hold no test; an empty change selects nothing and passes.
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
     is one test job: test-browser, test-x86_64 and test-arm64. A test that reads the listener
     image (ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE in its env_inherit) must be of the
     x86_64 class, as the image is linux/amd64: one of another class refuses the selection. So
     does a test of the arm64 class that carries a leg-prepare:<preparation> tag, since only a
     test-x86_64 or test-browser leg makes those preparations (dispatch-e2e-prepare.sh).
  3. What the route leaves out or keeps: every route leaves out tests tagged ci-shared-image, the
     image targets the image leg's preparation builds (step 4), and native-envoy-go, whose tests
     the retained native envoy-go-legs or envoy-go-race-docs job runs, so no test runs twice in a run (the change that
     moves such a job's tests to Bazel takes the tag off with the job); pull_request leaves out the
     tests tagged slow (placed in the merge group) and those tagged
     merge-group-placement (a placement that rests on no reading: the work the two dispatch-two-builds jobs ran
     in the merge group before the graph chose CI's work, and the worker image, the image job of
     the suite whose tests need an image built at the head); group, and full when a
     workflow_dispatch starts it (a manual dispatch of main or main-bypass-check.yaml's), leave out
     the tests tagged merge-group-excluded; full keeps every other test; release keeps only the tests tagged
     release-comparison, which must all be x86_64, since the route starts test-x86_64 alone; named
     keeps only the named job's class, slow and merge-group-placement included (a retained native
     leg job selects nothing here).
  4. The legs of each class and its partition across them, which decide only where a test runs,
     never whether. Each test's estimate: with .github/ci/test-times.json, its uncached_seconds and
     its build lead, lead_seconds (0 where the row names none); a test without a row runs,
     estimated at the nearest-rank 90th percentile of the job's selected measurements (or of all
     rows, or at 60 seconds if there are no measurements), and a notice names it; without the
     table, 60 seconds each. A leg's wall time is modeled as Bazel's scheduler runs its part on a
     runner of LEG_CPUS and the memory .bazelrc gives --config=ci (wall): no test starts before its
     lead; tests whose reservations cannot share the runner (more than half its memory, or every
     CPU) run one after another; exclusive tests run one at a time after every other; the rest
     share the CPUs. A class's target is its longest test's own wall, at least LEG_SECONDS, and
     its tests pack the longest first so that each leg's wall stays within it, in as few legs as
     that takes, never more than its job's maximum in JOBS (the targets job warns where that
     maximum cannot hold the target). The listener image's
     readers all go to one more leg, test-x86_64's last, the image leg, whose preparation builds
     the image once for them (ci-leg.sh prepare), and the class's other tests to the legs before
     it, so only that leg builds the image and no other waits for it; a selection with no reader
     has no image leg. A class that selects no test still takes one leg, with an empty part:
     GitHub fails a job whose matrix has no row, and no job's `if:` reads a selection, so the
     job's one leg validates its empty part and skips its setup (ci-leg.sh restores' empty=true).
     The manifest records each leg's estimated serial work (predicted_test_seconds) and modeled
     wall (predicted_wall_seconds), and the job's log each class's target, longest leg and
     runner-minutes at LEG_SETUP_SECONDS a leg.
  5. For each leg: its labels; bun_checkout, true where a test of it reaches @bun_checkout's
     install through its data; playwright, true where one reaches //packages/dispatch:e2e_data,
     the data of every Dispatch Playwright target, whose contracts bundle the leg then builds;
     dispatch_host, true where a test has the tag leg-prepare:dispatch-host (a Dispatch
     Playwright target that runs on the host: the leg installs packages/dispatch's Chromium and
     pulls the pinned Postgres image); docs_chromium, true where one has the tag
     leg-prepare:docs-chromium (the leg installs docs/site's Chromium); machine_watch, true where
     a test has the requires-userns tag; dispatch_build_cache, true where a public test declares
     DISPATCH_BUILD_CACHE in env_inherit; daily, its tests tagged daily-compare. The leg's
     preparation (.github/scripts/ci-leg.sh, dispatch-e2e-prepare.sh) reads these facts, never
     the labels, so a target gets a preparation by declaring it.
  6. Each leg's time limit, in minutes: its family's limit from the table where it names one (the
     pair limit on the scheduled run of main, which runs the daily pair), else its setup plus
     LEG_WORK_FACTOR times its modeled wall plus LEG_BUILD_MINUTES; where the leg holds a
     test whose own deadline (its tag deadline:<seconds>) plus the family's setup is longer, that.
     GitHub cancels a leg that runs past it, and ci-ok fails a cancelled leg.
  It writes, under --out: parts/<job>-<leg>.txt for each leg of each test job, 1 to the job's
  count (one label a line, empty for a class's one empty leg); selection.json, the manifest every
  leg validates before it runs (.github/scripts/ci-leg.sh validate); and browser-expected.json,
  each selected browser test's identity from its tags (e2e-lane and e2e-shard, or e2e-project),
  which ci-ok's browser row accounting reads. A browser test with neither identity, or both,
  refuses the selection. It appends to $GITHUB_OUTPUT the two outputs ci.yaml reads:
  `legs=<JSON>`, each test job's leg numbers, from which the job builds its matrix, and
  `timeouts=<JSON>`, each leg's time limit by `<job>-<leg>`, which its timeout-minutes reads.
  No job's `if:` reads either.

slow
  Checks the slow tag, which keeps a test off pull requests, against the table, both ways: every
  test tagged slow must measure above SLOW_SECONDS uncached in .github/ci/test-times.json, the
  developing-ci bar above which a suite runs in the merge group only, and a test tagged slow with
  no row, or a row at or below it, refuses by name; a row above it whose test carries neither slow
  nor merge-group-placement refuses by name too. No test carries both slow and
  merge-group-placement, the placement that rests on no reading. The table never places a test:
  select reads the tags alone.

Run from the repository's root. BAZEL names the Bazel command (default: bazel). select reads
GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_SHA, GITHUB_EVENT_NAME and GITHUB_REF from the
environment, as Actions sets them. A refusal prints an ::error:: line and exits 1.
"""

import argparse
import heapq
import json
import math
import os
import subprocess
import sys
import tempfile
import typing
import xml.etree.ElementTree as ET
from pathlib import Path

# The test jobs of ci.yaml, each the class it runs and the most legs its matrix may take. A job's
# matrix is the leg numbers this program writes for it (the output `legs`), 1 to the count its
# selection needs, never more than this: 12, 15 and 7, the fixed counts every run took before the
# count followed the selection. .github/scripts/ci-route.test.sh counts the jobs each route starts
# at them.
JOBS = {"test-arm64": ("arm64", 12), "test-x86_64": ("x86_64", 15), "test-browser": ("browser", 7)}
# A class's target for each leg's modeled wall time, at least: ten minutes, developing-ci's bar for
# a pull-request job. A class whose longest test takes longer on its own (its build lead and its
# run) holds every leg to that test's time instead, since no leg ends before its longest test.
LEG_SECONDS = 600
# What Bazel's scheduler hands out to a leg's local actions (ResourceManager, Bazel 8.9.0): every
# test job runs on a hosted runner of 4 CPUs and 16 GB (ubuntu-24.04 and ubuntu-24.04-arm,
# .github/ci-notes/ci-job-test-arm64.md), whose CPUs it counts whole (HOST_CPUS), and whose memory
# it counts as .bazelrc's --local_resources=memory=<MB> for --config=ci says (leg_memory_mb), or
# as 67% of the runner's where it says nothing. A test reserves one CPU and at most 800 MB unless
# a tag names more (cpu:<n>, resources:cpu:<n>, resources:memory:<MB>), and starts only once its
# reservation fits beside the ones already running.
LEG_CPUS = 4
LEG_RAM_MB = 16384
# The memory a test reserves by its size where no tag names one (TestTargetProperties, Bazel 8.9.0).
SIZE_MEMORY_MB = {"small": 20, "medium": 100, "large": 300, "enormous": 800}
BAZELRC = Path(".bazelrc")
# The most tests a leg holds. A test's build lead was measured in legs of at most 50 tests (groups
# 245 to 247, runs 49590683601, 49594336063 and 49606881298); a leg of more compiles more of the
# graph before its tests can start, which no measured lead holds, so the model would not see it.
LEG_TESTS = 50
# A leg's time outside its ordinary bazel test step (setup before it, evidence and uploads after),
# the median over every leg of groups 245 and 246 (runs 49590683601 and 49594336063): the cost of
# one more leg, which the targets job reports in runner-minutes.
LEG_SETUP_SECONDS = {"test-arm64": 336, "test-x86_64": 327, "test-browser": 172}
# The variables through which a test reads the listener image, which the image leg alone builds.
IMAGE_VARIABLES = ("ENVOY_SMOKE_IMAGE", "ENVOY_SMOKE_HELD_PORT_IMAGE")
# The image leg: where a selection holds a reader of the listener image, test-x86_64's last leg
# holds every such reader and nothing else, so ci-leg.sh prepare builds the image there once.
IMAGE_JOB = "test-x86_64"
# A test tagged slow leaves pull requests; the table must measure it above this many uncached
# seconds, the developing-ci bar above which a suite runs in the merge group only.
SLOW_SECONDS = 600
ROUTES = ("pull_request", "group", "full", "release", "named")
# The retained native leg jobs a dispatch may name: they select no test of the graph.
NATIVE_JOBS = ("envoy-go-legs", "envoy-go-race-docs")
# The tag of the tests a retained native leg job runs: no route selects them.
NATIVE_TAG = "native-envoy-go"
# The tag of the graph audits that .github/scripts/graph-checks.sh runs itself, once per admitted
# route in arm64 leg 1 or targets: no route selects them, so no leg's part holds one.
AUDIT_TAG = "graph-audit"
# The image targets the image leg's preparation builds (ci-leg.sh prepare): no route selects them.
SHARED_IMAGE_TAG = "ci-shared-image"
TIMES = Path(".github/ci/test-times.json")
# The leg allows unprivileged user namespaces before running tests with this tag.
USERNS_TAG = "requires-userns"
# The browser preparations a test target declares by tag, which dispatch-e2e-prepare.sh makes for
# its leg: a Dispatch Playwright target on the host needs packages/dispatch's Chromium and the
# pinned Postgres image, and a target that runs docs/site's screenshots docs/site's Chromium. Only
# a test-x86_64 or test-browser leg runs dispatch-e2e-prepare.sh, so a test of another class that
# carries a tag of this prefix refuses the selection.
LEG_PREPARE_PREFIX = "leg-prepare:"
LEG_PREPARE_JOBS = ("test-x86_64", "test-browser")
DISPATCH_HOST_TAG = "leg-prepare:dispatch-host"
DOCS_CHROMIUM_TAG = "leg-prepare:docs-chromium"
PLAYWRIGHT_DATA = "//packages/dispatch:e2e_data"
# @bun_checkout's install, as a label of the module's repository: `@bun_checkout//:install`, or
# its canonical form `@@+_repo_rules+bun_checkout//:install`, as query output prints it.
BUN_CHECKOUT_INSTALL = "bun_checkout//:install"
# The most a hosted runner gives one job.
MAX_MINUTES = 360
# A family's setup, before the table measures it: checkout, restores, installs and setup-bazel.
DEFAULT_SETUP_MINUTES = 15
# A leg's limit where the table names none: its setup, twice its modeled wall time (wall, below)
# and 15 minutes for its builds and evidence, so a leg that stalls is cut within about an hour, not
# after GitHub's 360 minutes.
LEG_WORK_FACTOR = 2
LEG_BUILD_MINUTES = 15
# How many wrappers deep a test's data is followed for bun_checkout and playwright.
DATA_DEPTH = 4


class Refusal(Exception):
    pass


def bazel():
    return os.environ.get("BAZEL", "bazel")


def quoted_set(labels):
    return "set(" + " ".join(f'"{label}"' for label in sorted(labels)) + ")"


def query_xml(expression):
    """The rules `bazel query` answers for expression, by label: kind, tags, data, env_inherit and
    size (medium where the rule sets none, as --noxml:default_values leaves it out).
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
        env_inherit = ([value.get("value") for value in lists["env_inherit"].findall("string")]
                       if "env_inherit" in lists else [])
        strings = {item.get("name"): item.get("value") for item in element.findall("string")}
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data,
                                      "env_inherit": env_inherit, "size": strings.get("size", "medium")}
    return rules


def one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit] + "…"


def population(universe):
    """The tests of universe (a list of labels, or None for //...), without generated inners and
    without the rig's test executables (a rig_binaries collector's binaries), which the
    skill-scenario rig runs with its own selection, so no leg runs them whole."""
    if universe is not None and not universe:
        return {}
    pattern = "//..." if universe is None else quoted_set(universe)
    return query_xml(f'let t = tests({pattern}) in $t except attr(tags, "\\bci-inner\\b", $t) '
                     'except attr(tags, "\\bci-service-inner\\b", $t) '
                     'except labels(binaries, kind("^rig_binaries rule$", //...))')


def main_repository_label(label):
    for prefix in ("@@//", "@//"):
        if label.startswith(prefix):
            return label[len(prefix) - 2:]
    return label if label.startswith("//") else None


def read_impacted(path):
    """The universe the impacted file names: None where it holds //..., else its labels of this
    repository (bazel-diff also hashes external repositories' targets, which hold no test of ours).
    A file whose lines name targets, none of them this repository's, refuses as UNKNOWN: a change
    bazel-diff saw reaches some target of ours, so such an answer is one the selection cannot read."""
    labels, others = set(), []
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if not line:
            continue
        if line == "//...":
            return None
        label = main_repository_label(line)
        if label is not None:
            labels.add(label)
        else:
            others.append(line)
    if others and not labels:
        raise Refusal(f"UNKNOWN: {path} names {len(others)} impacted target(s), none of them this repository's "
                      f"({', '.join(others[:5])}{' and more' if len(others) > 5 else ''}), so which tests the change "
                      f"reaches is unknown, not none")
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


def estimates(labels, table, job):
    """Each selected test's estimated uncached seconds. A test the table holds no row for runs: it
    is estimated at the nearest-rank 90th percentile of the job's measured tests, or of all measured
    rows, or at 60 seconds if neither exists, and a notice names each estimated test. Before a table
    exists each test is estimated at 60 seconds. A row whose test is gone is never selected."""
    if table is None:
        if labels:
            print(f"::notice::{job}: no table at {TIMES}; the default estimate is 60 s for each selected test: "
                  f"{', '.join(sorted(labels))}", file=sys.stderr)
        return {label: 60 for label in labels}
    rows = table["targets"]

    def measured(label):
        seconds = (rows.get(label) or {}).get("uncached_seconds")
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
    return times


def leads(labels, table):
    """Each selected test's build lead from the table, the seconds from the start of its leg's
    bazel test command until Bazel queued it, its inputs built: 0 where its row names none. A lead
    holds every compile the test waited for, the whole-runner compiles of the largest packages
    (patches/rules_go-action-memory.patch: 8,500 MB from 1,140 sources) among them; the model takes
    the lead measured rather than the compiles, since which compiles a test needs is a query of its
    dependencies through external repositories (the Pulumi SDKs), which this program never fetches."""
    rows = (table or {}).get("targets") or {}
    return {label: lead if is_seconds(lead := (rows.get(label) or {}).get("lead_seconds")) else 0
            for label in labels}


def leg_memory_mb(path=BAZELRC):
    """The memory Bazel hands a leg's local actions under --config=ci: the last
    --local_resources=memory=<MB> that a common, build or test line of .bazelrc sets, with or
    without :ci, or 67% of the runner's memory, Bazel's default, where none does."""
    memory = None
    lines = path.read_text().splitlines() if path.exists() else []
    for line in lines:
        words = line.split("#", 1)[0].split()
        if not words or words[0] not in ("common", "build", "test", "common:ci", "build:ci", "test:ci"):
            continue
        for word in words[1:]:
            if word.startswith("--local_resources=memory="):
                value = word.split("=", 2)[2]
                if not value.isdigit():
                    raise Refusal(f"{path} sets {word}: the leg model reads whole megabytes, not {value!r}")
                memory = int(value)
    return memory if memory is not None else round(0.67 * LEG_RAM_MB)


class Test(typing.NamedTuple):
    """A selected test as its leg's scheduler sees it: its estimated uncached seconds, its build lead,
    whether it is exclusive, and the CPUs and memory it reserves."""
    seconds: float
    lead: float
    exclusive: bool
    cpus: float
    memory_mb: float

    @classmethod
    def of(cls, seconds, lead, tags, size="medium"):
        """The test of an estimate, a lead, the tags Bazel schedules it by and its size. A test
        reserves one CPU and its size's memory (TestTargetProperties, Bazel 8.9.0: 20, 100, 300 or
        800 MB), and the tags cpu:<n>, resources:cpu:<n> and resources:memory:<MB> replace either
        (parseTags). `exclusive` and `exclusive-if-local` both run it alone after every other test,
        since CI's legs run tests locally (.bazelrc's --spawn_strategy ends in local)."""
        cpus, memory = 1.0, float(SIZE_MEMORY_MB.get(size, SIZE_MEMORY_MB["medium"]))
        for tag in tags:
            for prefix in ("cpu:", "resources:cpu:", "resources:memory:"):
                if tag.startswith(prefix):
                    try:
                        amount = float(tag[len(prefix):])
                    except ValueError:
                        raise Refusal(f"the tag {tag} names no amount, as Bazel would refuse it") from None
                    if prefix == "resources:memory:":
                        memory = amount
                    else:
                        cpus = amount
        return cls(seconds, lead, bool({"exclusive", "exclusive-if-local"} & set(tags)), cpus, memory)

    def holds_leg(self, memory_mb):
        """Whether it holds the whole runner while it runs: it reserves more than half the leg's
        memory, beside which no compile of a large package (8,500 MB) starts, or every CPU, beside
        which nothing starts."""
        return self.memory_mb > memory_mb / 2 or self.cpus >= LEG_CPUS


def fits(test, used_cpus, used_memory, memory_mb):
    """Whether Bazel 8.9.0's ResourceManager starts the test beside the reservations in use: each
    resource is free where nothing holds it, the test asks none of it, or what is used plus what it
    asks fits, the CPU asked counted at 0.6 of its reservation (MIN_NECESSARY_RATIO)."""
    return ((test.cpus == 0 or used_cpus <= 0 or used_cpus + 0.6 * test.cpus <= LEG_CPUS)
            and (test.memory_mb == 0 or used_memory <= 0 or used_memory + test.memory_mb <= memory_mb))


def wall(tests, memory_mb):
    """A leg's modeled wall time: the seconds from the start of its bazel test command until its last
    test ends, as Bazel's scheduler runs them on the leg's runner of LEG_CPUS and memory_mb.

    Each test is queued at its lead, when its inputs are built, except that a test that holds the
    leg waits also for the runs of every such test queued before it, which held the runner while its
    compile waited. Whenever a test is queued or one ends, the queued tests start in queue order
    wherever each fits beside the running ones (fits), as Bazel grants waiting requests; a test runs
    its seconds and releases its reservation. The exclusive tests then run one at a time, as Bazel
    runs an exclusive test alone after every other.

    Group 246's test-arm64 leg 6: api_pg_stat_test (288 s) and api_group2_test (891 s), 7,500 MB
    each, queued at 536 and 538 s once their compiles ended, one after the other, then a 23 s
    exclusive tail: 1,740 s modeled, 1,743 s measured."""
    queue, held = [], 0.0
    for test in sorted((test for test in tests if not test.exclusive), key=lambda test: test.lead):
        ready = test.lead
        if test.holds_leg(memory_mb):
            ready += held
            held += test.seconds
        queue.append((ready, test))
    queue.sort(key=lambda item: item[0])
    now = end = used_cpus = used_memory = 0.0
    running, waiting, queued = [], [], 0
    while queued < len(queue) or waiting:
        while queued < len(queue) and queue[queued][0] <= now:
            waiting.append(queue[queued][1])
            queued += 1
        still = []
        for test in waiting:
            if fits(test, used_cpus, used_memory, memory_mb):
                used_cpus += test.cpus
                used_memory += test.memory_mb
                heapq.heappush(running, (now + test.seconds, test.cpus, test.memory_mb))
                end = max(end, now + test.seconds)
            else:
                still.append(test)
        waiting = still
        events = ([running[0][0]] if running else []) + ([queue[queued][0]] if queued < len(queue) else [])
        if not events:
            break
        now = min(events)
        while running and running[0][0] <= now:
            _, cpus, memory = heapq.heappop(running)
            used_cpus = 0.0 if not running else used_cpus - cpus
            used_memory = 0.0 if not running else used_memory - memory
    for test in sorted((test for test in tests if test.exclusive), key=lambda test: test.lead):
        end = max(end, test.lead) + test.seconds
    return end


def target(tests, memory_mb):
    """A class's target for each leg's modeled wall time: its longest test's own wall, at least
    LEG_SECONDS, since no leg ends before its longest test."""
    return max([LEG_SECONDS] + [wall([test], memory_mb) for test in tests.values()])


def pack(tests, most, memory_mb):
    """A class's parts: each leg's modeled wall time at or under the class's target and its tests at
    most LEG_TESTS, in as few legs as that takes, never more than most. The tests go the longest own
    wall first (the lower label on a tie), each onto the leg whose wall stays within the target and
    is least after it (the lower leg on a tie) among the legs holding fewer than LEG_TESTS, and onto
    a new leg where none does. A second packing then deals the same tests over that many legs from
    the start, each onto the least such leg, which spreads tests that opened legs late; the packing
    whose longest leg is shorter stands, the first on a tie. Where most legs cannot hold the target,
    a test goes onto the leg whose wall is least after it among those holding fewer than LEG_TESTS
    (among all of them where none does), and the caller names the overrun. Returns the parts, each
    sorted, none empty, and their walls."""
    if not tests:
        return [], []
    limit = target(tests, memory_mb)
    order = sorted(tests, key=lambda label: (-wall([tests[label]], memory_mb), label))

    def fill(legs, grow):
        parts = [[] for _ in range(legs)]
        for label in order:
            after = [wall([tests[item] for item in part] + [tests[label]], memory_mb) for part in parts]
            room = [leg for leg in range(len(parts)) if len(parts[leg]) < LEG_TESTS]
            fitting = [leg for leg in room if after[leg] <= limit]
            if fitting:
                parts[min(fitting, key=lambda leg: (after[leg], leg))].append(label)
            elif grow and len(parts) < most:
                parts.append([label])
            else:
                parts[min(room or range(len(parts)), key=lambda leg: (after[leg], leg))].append(label)
        parts = [sorted(part) for part in parts if part]
        return parts, [wall([tests[label] for label in part], memory_mb) for part in parts]

    first = fill(0, True)
    dealt = fill(len(first[0]), False)
    return dealt if max(dealt[1]) < max(first[1]) else first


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
    """The family's limit from the table (None where it names none) and its setup minutes."""
    limits = ((table or {}).get("limits") or {}).get(job) or {}
    limit = limits.get("pair_minutes" if pair else "ordinary_minutes")
    setup = limits.get("setup_minutes")
    return (limit if isinstance(limit, int) and limit > 0 else None,
            setup if isinstance(setup, int) and setup >= 0 else DEFAULT_SETUP_MINUTES)


def leg_minutes(limit, setup, wall_seconds):
    """A leg's limit before its tests' own deadlines: the table's, else its modeled wall's."""
    if limit is not None:
        return limit
    return setup + math.ceil(LEG_WORK_FACTOR * wall_seconds / 60) + LEG_BUILD_MINUTES


def select(args):
    if args.route not in ROUTES:
        raise Refusal(f"route {args.route!r} is none of {', '.join(ROUTES)}")
    if args.route == "named" and args.job not in (*JOBS, *NATIVE_JOBS):
        raise Refusal(f"the named route names job {args.job!r}, which is no job a dispatch can name")
    changed = set()
    if args.route == "pull_request":
        if not args.impacted or not args.base:
            raise Refusal(f"the {args.route} route selects the impacted tests: pass --impacted and --base")
        universe = read_impacted(args.impacted)
        changed = changed_files(args.base)
        widening = sorted(changed & execution_inputs(args.execution))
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
        # group (a merge group, the train or the merge bot's dispatch) requests every required
        # test, as full does, and Bazel's test cache answers the ones the change did not touch: root R6.
        universe = None
    tests = population(universe)
    if args.route == "pull_request" and not tests and changed:
        # Every tracked file is data of a //:tree check (//.github/scripts:check_private_names among
        # them), so a change always reaches a test: an empty answer means bazel-diff saw less than
        # the change, and a green verdict over it would test nothing.
        names = sorted(changed)
        raise Refusal(f"UNKNOWN: the change touches {len(names)} file(s) ({', '.join(names[:10])}"
                      f"{f' and {len(names) - 10} more' if len(names) > 10 else ''}) and the impacted targets in "
                      f"{args.impacted} hold no test, so which tests it reaches is unknown, not none")
    table = read_table()

    chosen = {job: [] for job in JOBS}
    readers = []
    expected = []
    for label in sorted(tests):
        tags = tests[label]["tags"]
        klass = class_of(tags)
        job = next(job for job, (name, _) in JOBS.items() if name == klass)
        prepared = sorted(tag for tag in tags if tag.startswith(LEG_PREPARE_PREFIX))
        if prepared and job not in LEG_PREPARE_JOBS:
            raise Refusal(f"{label} carries {', '.join(prepared)} and runs in the {klass} class, but only a "
                          f"{' or '.join(LEG_PREPARE_JOBS)} leg makes a leg-prepare preparation "
                          f"(dispatch-e2e-prepare.sh), so its leg would run it unprepared: tag it x86_64 or "
                          f"browser, or take the tag off")
        if NATIVE_TAG in tags or AUDIT_TAG in tags or SHARED_IMAGE_TAG in tags:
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
        if args.route == "named" and job != args.job:
            continue
        read = [variable for variable in IMAGE_VARIABLES if variable in tests[label]["env_inherit"]]
        if read and job != IMAGE_JOB:
            raise Refusal(f"{label} inherits {' and '.join(read)} and runs in the {klass} class, but the image is "
                          f"linux/amd64 and only {IMAGE_JOB}'s image leg, its last, builds it: make it an x86_64 "
                          f"test (tag x86_64, not browser) or take the variable out of its env_inherit")
        chosen[job].append(label)
        if read:
            readers.append(label)
        if klass == "browser":
            expected.append(browser_identity(label, tags))

    selected = [label for labels in chosen.values() for label in labels]
    reach = data_reach(selected, tests)
    pair = os.environ.get("GITHUB_EVENT_NAME") == "schedule" and os.environ.get("GITHUB_REF") == "refs/heads/main"

    out = Path(args.out)
    (out / "parts").mkdir(parents=True, exist_ok=True)
    legs, timeouts, models = {}, {}, {}
    memory_mb = leg_memory_mb()
    for job, (_, most) in JOBS.items():
        limit, setup = limit_minutes(table, job, pair)
        times = estimates(chosen[job], table, job)
        lead = leads(times, table)
        modeled = {label: Test.of(seconds, lead[label], tests[label]["tags"], tests[label].get("size", "medium"))
                   for label, seconds in times.items()}
        image = sorted(label for label in readers if label in times)
        others = {label: test for label, test in modeled.items() if label not in image}
        room = most - 1 if image else most
        parts, walls = pack(others, room, memory_mb)
        bound = target(others, memory_mb)
        if others and (max(walls) > bound or max(map(len, parts)) > LEG_TESTS):
            print(f"::warning::{job}: its {len(others)} tests need more than its {room} legs to stay within its target "
                  f"of {bound:g} s and {LEG_TESTS} tests a leg; its longest leg is modeled at {max(walls):g} s and its "
                  f"largest holds {max(map(len, parts))} tests", file=sys.stderr)
        if image:
            # The readers fill one more leg, the job's last, the image leg, alone.
            parts.append(image)
            walls.append(wall([modeled[label] for label in image], memory_mb))
        if not parts:
            # A class with no test still takes one leg: GitHub fails a job whose matrix has no row.
            parts, walls = [[]], [0]
        models[job] = (bound, walls)
        legs[job] = {}
        for number, part in enumerate(parts, start=1):
            (out / "parts" / f"{job}-{number}.txt").write_text("".join(f"{label}\n" for label in part))
            reached = set().union(*(reach[label] for label in part)) if part else set()
            legs[job][str(number)] = {
                "labels": part,
                "predicted_test_seconds": round(sum(times[label] for label in part), 1),
                "predicted_wall_seconds": round(walls[number - 1], 1),
                "bun_checkout": any(BUN_CHECKOUT_INSTALL in item for item in reached),
                "playwright": PLAYWRIGHT_DATA in reached,
                "dispatch_host": any(DISPATCH_HOST_TAG in tests[label]["tags"] for label in part),
                "docs_chromium": any(DOCS_CHROMIUM_TAG in tests[label]["tags"] for label in part),
                "machine_watch": any(USERNS_TAG in tests[label]["tags"] for label in part),
                "dispatch_build_cache": any("DISPATCH_BUILD_CACHE" in tests[label]["env_inherit"] for label in part),
                "daily": [label for label in part if "daily-compare" in tests[label]["tags"]],
            }
            deadlines = [deadline_of(label, tests[label]["tags"]) or 0 for label in part]
            minutes = max([leg_minutes(limit, setup, walls[number - 1])]
                          + [math.ceil(seconds / 60) + setup for seconds in deadlines if seconds])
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
        numbers = {job: [int(number) for number in legs[job]] for job in JOBS}
        with open(output, "a") as handle:
            handle.write(f"legs={json.dumps(numbers, sort_keys=True, separators=(',', ':'))}\n")
            handle.write(f"timeouts={json.dumps(timeouts, sort_keys=True, separators=(',', ':'))}\n")
    for job in JOBS:
        sizes = ", ".join(f"leg {leg}: {len(entry['labels'])}" for leg, entry in legs[job].items())
        print(f"{job}: {len(chosen[job])} tests over {len(legs[job])} leg(s) of at most {JOBS[job][1]} ({sizes})",
              file=sys.stderr)
        limit, walls = models[job]
        minutes = sum(LEG_SETUP_SECONDS[job] + seconds for seconds in walls) / 60
        print(f"{job}: target {limit:g} s; longest leg modeled at {max(walls):g} s; about {minutes:.0f} runner-minutes, "
              f"each leg's tests as modeled plus {LEG_SETUP_SECONDS[job]} s of setup", file=sys.stderr)
    print(f"partition: {'packed by ' + str(TIMES) if table is not None else 'every test at 60 s (no ' + str(TIMES) + ')'}",
          file=sys.stderr)


def is_seconds(value):
    return not isinstance(value, bool) and isinstance(value, (int, float))


def check_slow(_args):
    """The slow tag keeps a test off pull requests, which developing-ci allows only for a suite
    measured above ten minutes: every tagged test must have a table row above SLOW_SECONDS, and
    every row above it must name a test tagged slow or merge-group-placement, so a pull request
    runs no suite the table measures above ten minutes."""
    rules = query_xml('attr(tags, "\\bslow\\b", tests(//...))')
    tagged = {label for label, rule in rules.items() if "slow" in rule["tags"]}
    placed = set(query_xml('attr(tags, "\\bmerge-group-placement\\b", tests(//...))'))
    faults = [f"{label} is tagged slow and merge-group-placement: a test takes one of the two placements"
              for label in sorted(tagged) if "merge-group-placement" in rules[label]["tags"]]
    rows = (read_table() or {}).get("targets") or {}
    for label in sorted(tagged):
        seconds = (rows.get(label) or {}).get("uncached_seconds")
        if not is_seconds(seconds):
            faults.append(f"{label} is tagged slow and {TIMES} holds no uncached_seconds for it: measure it, or "
                          f"take the tag off so pull requests run it")
        elif seconds <= SLOW_SECONDS:
            faults.append(f"{label} is tagged slow and measures {seconds:g} s uncached in {TIMES}, not above "
                          f"{SLOW_SECONDS} s: take the tag off so pull requests run it")
    for label, row in sorted(rows.items()):
        seconds = (row or {}).get("uncached_seconds")
        if is_seconds(seconds) and seconds > SLOW_SECONDS and label not in tagged and label not in placed:
            faults.append(f"{label} measures {seconds:g} s uncached in {TIMES}, above {SLOW_SECONDS} s, and is "
                          f"tagged neither slow nor merge-group-placement: tag it slow so pull requests leave it "
                          f"out, or drop its row if the target is gone")
    if faults:
        raise Refusal("; ".join(faults))
    print(f"slow: {len(tagged)} tests carry the tag, each measured above {SLOW_SECONDS} s uncached in {TIMES}, "
          f"and every row above it is tagged slow or merge-group-placement", file=sys.stderr)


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
