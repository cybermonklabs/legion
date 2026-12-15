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
     never whether. Each test's estimate: with .github/ci/test-times.json, its uncached_seconds; a
     test without a row runs, estimated at the nearest-rank 90th percentile of the job's selected
     measurements (or of all rows, or at 60 seconds if there are no measurements), and a notice
     names it; without the table, 60 seconds each. A class takes one leg for each LEG_SECONDS of
     its estimated work, or of its longest test's where that is longer, since no leg ends before
     its longest test: at least one, never more legs than tests, and never more than its job's
     maximum in JOBS. Its tests pack onto those legs longest processing time first, which, with
     every estimate equal, deals the sorted labels to the legs in turn. The listener image's
     readers all go to one more leg, test-x86_64's last, the image leg, whose preparation builds
     the image once for them (ci-leg.sh prepare), and the class's other tests to the legs before
     it, so only that leg builds the image and no other waits for it; a selection with no reader
     has no image leg. In test-arm64 and test-x86_64 the tests tagged host-go, which start the
     host go command, pack into legs of their own before the class's other tests. The two groups
     share the legs the class's tests would take together, each starting from its own leg count,
     and while the two counts exceed that number the group whose legs would carry the least work
     each gives one up, so the split adds no leg. The split stands only where its longest leg
     finishes no later than the longest leg of the class packed together, each leg counted as its
     test seconds plus the Go setup it pays (HOST_GO_SECONDS where its part holds a host-go test,
     none otherwise); otherwise the class packs together, its legs that hold a host-go test
     first. Only a leg whose part holds a host-go test restores the host Go caches, and in every
     other leg the host go refuses to run (ci-leg.sh hostgo). A class that selects no test still
     takes one leg, with an empty part: GitHub fails a job whose matrix has no row, and no job's
     `if:` reads a selection, so the job's one leg validates its empty part and skips its setup
     (ci-leg.sh restores' empty=true).
  5. For each leg: its labels; bun_checkout, true where a test of it reaches @bun_checkout's
     install through its data; playwright, true where one reaches //packages/dispatch:e2e_data,
     the data of every Dispatch Playwright target, whose contracts bundle the leg then builds;
     dispatch_host, true where a test has the tag leg-prepare:dispatch-host (a Dispatch
     Playwright target that runs on the host: the leg installs packages/dispatch's Chromium and
     pulls the pinned Postgres image); docs_chromium, true where one has the tag
     leg-prepare:docs-chromium (the leg installs docs/site's Chromium); machine_watch, true where
     a test has the requires-userns tag; host_go, true where an arm64 or x86_64 test has the
     host-go tag; go_envoy_infra, true where such a test also has the go-envoy-infra tag;
     dispatch_build_cache, codex and docker_plugin, each true where a public test declares its
     variable (DISPATCH_BUILD_CACHE, LEGION_TEST_CODEX, ENVOY_INFRA_DOCKER_PLUGIN) in env_inherit;
     daily, its tests tagged daily-compare. The leg's preparation (.github/scripts/ci-leg.sh,
     dispatch-e2e-prepare.sh) and its step conditions read these facts, never the labels, so a
     target gets a preparation by declaring it.
  6. Each leg's time limit, in minutes: its family's limit from the table where it names one (the
     pair limit on the scheduled run of main, which runs the daily pair), else its setup plus
     LEG_WORK_FACTOR times its estimated test work plus LEG_BUILD_MINUTES; where the leg holds a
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
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import xml.etree.ElementTree as ET
from pathlib import Path

# The test jobs of ci.yaml, each the class it runs and the most legs its matrix may take. A job's
# matrix is the leg numbers this program writes for it (the output `legs`), 1 to the count its
# selection needs, never more than this: 12, 15 and 7, the fixed counts every run took before the
# count followed the selection. .github/scripts/ci-route.test.sh counts the jobs each route starts
# at them.
JOBS = {"test-arm64": ("arm64", 12), "test-x86_64": ("x86_64", 15), "test-browser": ("browser", 7)}
# A leg's share of estimated test work: ten minutes, developing-ci's bar for a pull-request job,
# so a leg's tests end near that bar while its setup (about four minutes, run 49459588372) stays a
# small part of it. A class takes one leg for each such share of its work, or of its longest
# test's where that is longer.
LEG_SECONDS = 600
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
# The tests that start the host go command (go build, go list, go vet, go run and the rest) carry
# this tag. Only an arm64 or x86_64 leg whose part holds one restores the host Go caches
# (go-daemon, go-envoy-test, go-envoy-race, and go-envoy-infra where one carries INFRA_CACHE_TAG);
# in every other leg of those classes the host go refuses to run (ci-leg.sh hostgo), naming the
# tag. So each class packs its tagged tests into legs of their own, its first legs, and its other
# tests into the rest, where that leaves its longest leg finishing no later than the class packed
# together. A browser leg restores no Go cache, so the tag places no browser test.
HOST_GO_TAG = "host-go"
# The Go setup a leg without host-go saves, in seconds: setup-go, every cache restore step (the Go
# caches, the elan restore that every test-arm64 leg makes, and the image leg's) and the chmod steps,
# the median per leg of the host-go legs less that of the others, in runs 49546740381 (test-arm64)
# and 49546708557 (test-x86_64).
HOST_GO_SECONDS = {"test-arm64": 103, "test-x86_64": 78}
# The tests whose host go reads the go-envoy-infra entry, the infra module's modules and the objects
# its fill compiles (both vets, its test binaries, plugin_schema's provider build), carry this tag
# beside host-go: they vet, list, build or download the module's packages or modules (the module's
# own tests, check_go_work_sum's workspace download, go_release_notices' list of its commands). A
# leg restores that 1.2 GB entry only where its part holds one. A test with the tag and without
# host-go refuses the selection, since its leg's host go would refuse to run.
INFRA_CACHE_TAG = "go-envoy-infra"
# The leg-provided variables whose install steps run only in a leg whose part holds a test that
# declares the variable in env_inherit, by the leg fact that says so. Each install writes only
# $GITHUB_ENV, so a leg without it changes no other test's key, and each reader fails naming the
# variable where it is unset (codex-real.test.ts, pulumitest.go).
INSTALL_VARIABLES = {"codex": "LEGION_TEST_CODEX", "docker_plugin": "ENVOY_INFRA_DOCKER_PLUGIN"}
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
# A leg's limit where the table names none: its setup, twice its estimated test work (its tests'
# uncached seconds summed as if they ran one at a time) and 15 minutes for its builds and evidence,
# so a leg that stalls is cut within about an hour, not after GitHub's 360 minutes.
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
    """The rules `bazel query` answers for expression, by label: kind, tags, data and env_inherit.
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
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data,
                                      "env_inherit": env_inherit}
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


def leg_count(times, most):
    """The legs the estimated tests need: one for each LEG_SECONDS of their work, or of the longest
    test's where that is longer, since no leg ends before its longest test, so a leg more would
    shorten no run; at least one, no more than the tests, and no more than most. None for no test.
    A leg's share is at least the longest test, so the count is at most the number of tests with
    work, and the longest-first packing below gives each leg one of them first: no leg is empty."""
    if not times:
        return 0
    share = max(LEG_SECONDS, max(times.values()))
    return max(1, min(most, len(times), math.ceil(sum(times.values()) / share)))


def pack(times, legs):
    """Longest processing time first: each test, the longest first, onto the leg with the least
    time so far (the lower leg on a tie). With every estimate equal, as before a table exists, that
    deals the sorted labels to the legs in turn. Returns the parts and their estimated serial test
    work."""
    parts, loads = [[] for _ in range(legs)], [0] * legs
    for label in sorted(times, key=lambda label: (-times[label], label)):
        leg = min(range(legs), key=lambda leg: (loads[leg], leg))
        parts[leg].append(label)
        loads[leg] += times[label]
    return [sorted(part) for part in parts], loads


def group_counts(groups, room):
    """The legs each group of a class's tests takes, the groups packed apart: each group's own
    leg_count, then, while they sum to more than room, one leg fewer for the group whose legs would
    carry the least work each after it (the earlier group on a tie), never below one for a group
    with tests. None where room holds fewer legs than the groups that have tests."""
    counts = [leg_count(times, room) for times in groups]
    while sum(counts) > room:
        shrinkable = [index for index, count in enumerate(counts) if count > 1]
        if not shrinkable:
            return None
        index = min(shrinkable, key=lambda index: (sum(groups[index].values()) / (counts[index] - 1), index))
        counts[index] -= 1
    return counts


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


def leg_minutes(limit, setup, predicted_seconds):
    """A leg's limit before its tests' own deadlines: the table's, else its estimated work's."""
    if limit is not None:
        return limit
    return setup + math.ceil(LEG_WORK_FACTOR * predicted_seconds / 60) + LEG_BUILD_MINUTES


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
        if INFRA_CACHE_TAG in tags and HOST_GO_TAG not in tags:
            raise Refusal(f"{label} carries {INFRA_CACHE_TAG} and not {HOST_GO_TAG}, so its leg could restore the "
                          f"infra module's Go cache and still refuse the host go that would read it: tag it "
                          f"{HOST_GO_TAG} too, or take {INFRA_CACHE_TAG} off")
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
    legs, timeouts = {}, {}
    for job, (_, most) in JOBS.items():
        limit, setup = limit_minutes(table, job, pair)
        times = estimates(chosen[job], table, job)
        image = sorted(label for label in readers if label in times)
        others = {label: seconds for label, seconds in times.items() if label not in image}
        # The host-go tests pack into legs of their own, before the class's other tests, so only
        # their legs restore the host Go caches. The two groups share the legs the class's tests
        # would take together (leg_count over both), so the split adds no leg, each paying its own
        # setup: each group on its own would be held only to its own longest test, and the other
        # tests' group, without the longest tests, would take more legs. The split stands only
        # where its longest leg finishes no later than the longest leg of the class packed
        # together: a leg that holds a host-go test pays the Go setup (HOST_GO_SECONDS) in either
        # layout, and a leg without one pays none, so each layout's longest leg is its legs'
        # longest predicted seconds plus the setup that leg pays, and nothing else decides. A
        # split whose longest leg finishes later is dropped, and so is a split of one shared leg;
        # the class then packs together, its legs that hold a host-go test first (a stable sort of
        # pack's order). In either layout each part's host_go fact says whether that leg restores
        # the caches, and test-arm64's leg 1, which runs the graph checks' `go list`, restores
        # them whenever the class has a host-go test.
        host = {label: seconds for label, seconds in others.items()
                if job in HOST_GO_SECONDS and HOST_GO_TAG in tests[label]["tags"]}
        plain = {label: seconds for label, seconds in others.items() if label not in host}
        room = most - 1 if image else most
        together = leg_count(others, room)
        whole, whole_loads = pack(others, together)
        order = sorted(range(len(whole)), key=lambda index: not any(label in host for label in whole[index]))
        whole, whole_loads = [whole[index] for index in order], [whole_loads[index] for index in order]
        counts = group_counts([host, plain], together) if host and plain else None
        parts, predicted = whole, whole_loads
        if counts is not None:
            split, split_loads = [], []
            for group, count in zip((host, plain), counts):
                packed, loads = pack(group, count)
                split += packed
                split_loads += loads
            # Each layout's longest leg, in predicted seconds: its tests' predicted seconds plus
            # the Go setup that leg pays, HOST_GO_SECONDS where the leg holds a host-go test and
            # none otherwise. The two layouts' other per-leg costs are left out, among them the
            # ceiling check's Bazel build, which only a leg without a host-go test pays.
            split_wall = max(max(split_loads[:counts[0]]) + HOST_GO_SECONDS[job],
                             max(split_loads[counts[0]:]))
            whole_wall = max(load + (HOST_GO_SECONDS[job] if any(label in host for label in part) else 0)
                             for part, load in zip(whole, whole_loads))
            if split_wall <= whole_wall:
                parts, predicted = split, split_loads
        if image:
            # The readers fill one more leg, the job's last, the image leg, alone.
            parts.append(image)
            predicted.append(sum(times[label] for label in image))
        if not parts:
            # A class with no test still takes one leg: GitHub fails a job whose matrix has no row.
            parts, predicted = [[]], [0]
        legs[job] = {}
        for number, part in enumerate(parts, start=1):
            (out / "parts" / f"{job}-{number}.txt").write_text("".join(f"{label}\n" for label in part))
            reached = set().union(*(reach[label] for label in part)) if part else set()
            legs[job][str(number)] = {
                "labels": part,
                "predicted_test_seconds": predicted[number - 1],
                "bun_checkout": any(BUN_CHECKOUT_INSTALL in item for item in reached),
                "playwright": PLAYWRIGHT_DATA in reached,
                "dispatch_host": any(DISPATCH_HOST_TAG in tests[label]["tags"] for label in part),
                "docs_chromium": any(DOCS_CHROMIUM_TAG in tests[label]["tags"] for label in part),
                "machine_watch": any(USERNS_TAG in tests[label]["tags"] for label in part),
                "host_go": job in HOST_GO_SECONDS and any(HOST_GO_TAG in tests[label]["tags"] for label in part),
                "go_envoy_infra": job in HOST_GO_SECONDS and any(
                    HOST_GO_TAG in tests[label]["tags"] and INFRA_CACHE_TAG in tests[label]["tags"] for label in part),
                "dispatch_build_cache": any("DISPATCH_BUILD_CACHE" in tests[label]["env_inherit"] for label in part),
                **{fact: any(variable in tests[label]["env_inherit"] for label in part)
                   for fact, variable in INSTALL_VARIABLES.items()},
                "daily": [label for label in part if "daily-compare" in tests[label]["tags"]],
            }
            deadlines = [deadline_of(label, tests[label]["tags"]) or 0 for label in part]
            minutes = max([leg_minutes(limit, setup, predicted[number - 1])]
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
    print(f"partition: {'packed by ' + str(TIMES) if table is not None else 'dealt in turn (no ' + str(TIMES) + ')'}",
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
