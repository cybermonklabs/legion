#!/usr/bin/env python3
"""What each test leg of .github/workflows/ci.yaml runs, from the Bazel graph and a pull request's state.

The `targets` job runs this program after .github/scripts/ci-route.sh has named the run's route
and .github/scripts/edited-migrations-base.sh its base. Its commands:

select --route <route> [--job <job>] --execution <file> [--impacted <file> --base <sha>] --out <dir>
  1. The population: `tests(<universe>)` without the tests tagged ci-inner, the inner tests of the
     wrappers, which only their wrapper runs, without the tests tagged ci-step, which a leg runs
     as a step of its own and never in its part (the test Docker's canary, ci.yaml's "Check the
     test Docker's contract"; the ci-step tests of the same universe are read apart, for step 5),
     without the test executables a rig_binaries collector (packages/daemon/rig_binaries.bzl)
     holds, which the skill-scenario rig runs with its own -test.run selection, and without the
     tests tagged graph-audit, the graph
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
     test-x86_64 or test-browser leg makes those preparations (dispatch-e2e-prepare.sh), and a
     test of the browser class tagged requires-docker, ci-step or not, since only a test-arm64 or
     test-x86_64 leg starts the test Docker and checks its contract: a test-browser leg runs in a
     container image with no dockerd, and its job has no canary step.
  3. What the route leaves out or keeps: every route leaves out tests tagged ci-shared-image, the
     image targets the image leg's preparation builds (step 4); pull_request leaves out the
     tests tagged slow (placed in the merge group) and those tagged
     merge-group-placement (a placement that rests on no reading: the work the two dispatch-two-builds jobs ran
     in the merge group before the graph chose CI's work, and the worker image, the image job of
     the suite whose tests need an image built at the head); group, and full when a
     workflow_dispatch starts it (a manual dispatch of main or main-bypass-check.yaml's), leave out
     the tests tagged merge-group-excluded; full keeps every other test; release keeps only the tests tagged
     release-comparison, which must all be x86_64, since the route starts test-x86_64 alone; named
     keeps only the named job's class, slow and merge-group-placement included. A ci-step test is
     kept or left out by the same rules, by its own tags.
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
     has no image leg. A class that selects no test still takes one leg, with an empty part:
     GitHub fails a job whose matrix has no row, and no job's `if:` reads a selection, so the
     job's one leg validates its empty part and skips its setup (ci-leg.sh restores' empty=true),
     unless step 5 gives it a ci-step test's fact (docker): then it sets up, runs that step, and
     passes its empty part (ci-leg.sh restores' empty=false).
  5. For each leg: its labels; bun_checkout, true where a test of it reaches @bun_checkout's
     install through its data (a filegroup's srcs counting as its data); playwright, true where
     one reaches //packages/dispatch:e2e_data the same way, the data of every Dispatch
     Playwright target, whose contracts bundle the leg then builds;
     dispatch_host, true where a test has the tag leg-prepare:dispatch-host (a Dispatch
     Playwright target that runs on the host: the leg installs packages/dispatch's Chromium and
     pulls the pinned Postgres image); docs_chromium, true where one has the tag
     leg-prepare:docs-chromium (the leg installs docs/site's Chromium); machine_watch, true where
     a test has the requires-userns tag; dispatch_build_cache, true where a public test declares
     DISPATCH_BUILD_CACHE in env_inherit; daily and daily_withheld; docker, true where a test has
     the requires-docker tag (the leg starts the test Docker and runs its canary first), and, for
     each ci-step test the route keeps whose tags name it (requires-docker), on one leg of that
     test's class where no leg of it has the fact already: the leg with the least estimated test
     work, which is the class's one empty leg where it selected no test. The canary is such a test,
     in no part, so a change to it alone, which reaches no requires-docker test, still runs it. And
     env_inherit, every variable its public tests, or a rule their data reaches (a wrapper's inner,
     a timed service test's service), declare in env_inherit, sorted, from which ci-leg.sh restores
     decides which tools the leg installs. The leg's preparation (.github/scripts/ci-leg.sh,
     dispatch-e2e-prepare.sh) reads these facts, never the labels, so a target gets a preparation
     by declaring it.
  6. Each leg's time limit, in minutes: its family's limit from the table where it names one (the
     pair limit on a run that owes the daily pair), else its setup plus LEG_WORK_FACTOR times its
     estimated test work plus LEG_BUILD_MINUTES; where the leg holds a test whose own deadline (its
     tag deadline:<seconds>) plus the family's setup is longer, that. GitHub cancels a leg that runs
     past it, and ci-ok fails a cancelled leg.
  It writes, under --out: parts/<job>-<leg>.txt for each leg of each test job, 1 to the job's
  count (one label a line, empty for a class's one empty leg); selection.json, the manifest every
  leg validates before it runs (.github/scripts/ci-leg.sh validate), whose `started` names the
  test jobs the route starts (started_jobs): every job keeps its partition entry, so it is the one
  record of which legs run and owe a reader of the run's evidence an artifact
  (.github/scripts/leg_selection.py); and browser-expected.json,
  each selected browser test's identity from its tags (e2e-lane and e2e-shard, or e2e-project),
  which ci-ok's browser row accounting reads. A browser test with neither identity, or both,
  refuses the selection. It appends to $GITHUB_OUTPUT the two outputs ci.yaml reads:
  `legs=<JSON>`, each test job's leg numbers, from which the job builds its matrix, and
  `timeouts=<JSON>`, each leg's time limit by `<job>-<leg>`, which its timeout-minutes reads.
  No job's `if:` reads either.

gate --route pull_request --event <payload> --state <pr-state.json> --head-runs <file> --out <dir>
  On a pull request, after select and .github/scripts/ci-targets/pr-state.sh, whether the run tests
  its head (`decide`, the first row that matches): a state that could not be read tests as select
  chose; a head that is no longer the pull request's is `stale`; a pull request that carries
  merge-window:held is `held`; on a run of that label's event, a head whose ci-ok passed in another
  run is `tested-before`, and one another run tests now is `testing-now`; a pull request whose
  required review GitHub does not read as approved is `unapproved`; else `test`. Every decision but
  test rewrites the selection under --out as no test job started (`no_test_selection`). It writes
  gate.json beside the selection, and appends `decision`, `tests` (`none` for a decision that tests
  nothing, else empty), `head`, `run` and `why` to $GITHUB_OUTPUT, with `legs` and `timeouts`
  again where it rewrote the selection, which the job's outputs then read. A label run reads
  --head-runs, which it refuses to miss; a push run reads none.

approved --state <pr-state.json> --head-runs <file>
  For .github/workflows/ci-approved.yaml, after an approval: prints whether to re-run the head's
  newest run whose gate tested nothing, wait for a run of the head that has not decided, fail on a
  state it could not read, or do nothing, and why.

Run from the repository's root. BAZEL names the Bazel command (default: bazel). select and gate
read GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_SHA and GITHUB_EVENT_NAME from the environment, as
Actions sets them, and select CI_DAILY_PAIR. A refusal prints an ::error:: line and exits 1.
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
ROUTES = ("pull_request", "group", "full", "release", "named")
# The tag of the graph audits that .github/scripts/graph-checks.sh runs itself, once per admitted
# route in arm64 leg 1 or targets: no route selects them, so no leg's part holds one.
AUDIT_TAG = "graph-audit"
# The image targets the image leg's preparation builds (ci-leg.sh prepare): no route selects them.
SHARED_IMAGE_TAG = "ci-shared-image"
# The test that holds such a test runs it, so no route selects it.
HELD_TAGS = ("ci-inner", "ci-service-inner")
# The skill-scenario rig runs these executables with its own selection.
RIG_RULE = "rig_binaries"
TIMES = Path(".github/ci/test-times.json")
# The leg allows unprivileged user namespaces before running tests with this tag.
USERNS_TAG = "requires-userns"
EXTERNAL_TAG = "external"
PREPARED_VARIABLES = (*IMAGE_VARIABLES, "LEGION_ENVOY_STACK_BIN")
# The tag of a test that runs on the test Docker (bazel/sh/defs.bzl): its leg starts that Docker
# (setup-bazel's test-docker input) and runs the Docker's canary first. Only a test-arm64 or
# test-x86_64 leg does: a test-browser leg runs in a container image with no dockerd, and that job
# has no canary step, so a browser test with this tag refuses the selection.
DOCKER_TAG = "requires-docker"
DOCKER_JOBS = ("test-arm64", "test-x86_64")
# A test tagged ci-step runs as a step of a leg of its class, never in a part (population leaves it
# out). Each of its tags here names the leg fact on which that step runs: the test Docker's canary,
# tagged requires-docker, is ci.yaml's step "Check the test Docker's contract", which runs on a leg
# whose entry says docker.
STEP_FACTS = {DOCKER_TAG: "docker"}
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
# How many wrappers deep a test's data is followed for bun_checkout and playwright (a filegroup's
# srcs count as its data: query_xml).
DATA_DEPTH = 4
# The pull-request gate (gate, below): the label the merge window writes while it holds a pull
# request (dispatch://INFRA-7964/spec#b-r-ci-gate), the actions of a push run, and the review
# decision GitHub gives a pull request whose required review stands.
HELD_LABEL = "merge-window:held"
PUSH_ACTIONS = ("opened", "reopened", "synchronize", "ready_for_review")
LABEL_ACTIONS = ("labeled", "unlabeled")
APPROVED = "APPROVED"
# What a pull-request run does: test its head, or one of the decisions that test nothing.
NO_TEST_DECISIONS = ("held", "stale", "unapproved", "tested-before", "testing-now")
DECISIONS = ("test", *NO_TEST_DECISIONS)


class Refusal(Exception):
    pass


def started_jobs(route, named):
    """The test jobs `route` starts, as ci.yaml's test-arm64, test-x86_64 and test-browser `if:`
    admit them: a named dispatch starts the one job it names and no other, the release route (a
    dispatch that names a previous build) starts test-x86_64 alone, and every other route starts
    all three. Every job keeps its partition entry, an empty leg where the route selected no test
    of it, so this is the one place that says which jobs run and therefore owe a reader of the
    run's evidence an artifact (.github/scripts/leg_selection.py)."""
    if route == "named":
        return sorted(job for job in JOBS if job == named)
    if route == "release":
        return [IMAGE_JOB]
    return sorted(JOBS)


def bazel():
    return os.environ.get("BAZEL", "bazel")


def quoted_set(labels):
    return "set(" + " ".join(f'"{label}"' for label in sorted(labels)) + ")"


def run_query(expression, output=("--output=xml", "--noxml:default_values")):
    """`bazel query --keep_going` over expression, through --query_file, since an impacted set can
    hold thousands of labels, answering as output says (XML without default values, unless asked
    otherwise). With --keep_going, Bazel reports every missing label and broken package of the query,
    not only the first, and exits 3 where errors left the result partial
    (QueryEnvironmentBasedCommand, Bazel 8.9.0); every caller refuses that partial result."""
    with tempfile.NamedTemporaryFile("w", suffix=".query", delete=False) as handle:
        handle.write(expression + "\n")
        path = handle.name
    try:
        return subprocess.run([bazel(), "query", "--keep_going", *output, f"--query_file={path}"],
                              capture_output=True, text=True)
    finally:
        os.unlink(path)


# A line of Bazel's stderr that names what broke the query: a label the graph does not hold, and the
# rule whose attribute names it ("no such target '//x:gone': ... and referenced by '//x:test'").
QUERY_FAULT = re.compile(r"no such (target|package)|referenced by '")
MISSING_TARGET = re.compile(r"no such target '([^']+)'")
MISSING_PACKAGE = re.compile(r"no such package '([^']+)'")
# Bazel's closing lines of a failed query, which name nothing the lines before them do not, whole.
# Under --keep_going Bazel also reports each fault it handled as `ERROR: Evaluation of query
# "<subexpression>" failed: <fault>` (AbstractBlazeQueryEnvironment.java:430-443, Bazel 8.9.0), a
# line that names the missing label, which this does not match, so it is kept.
QUERY_SUMMARY = re.compile(r'ERROR: Evaluation of query (".*" )?failed'
                           r'(: errors were encountered while computing transitive closure| due to BUILD file errors)?')


class QueryFailed(Refusal):
    """A failed bazel query's refusal, with the labels and packages Bazel named missing."""

    def __init__(self, message, targets, packages):
        super().__init__(message)
        self.targets, self.packages = targets, packages


def error_lines(stderr):
    """Bazel's ERROR lines, each joined with the lines after it that start with whitespace (Bazel
    breaks a missing package's message before its "and referenced by '<rule>'", and a Starlark
    traceback indents its frames), and with the `Error in <fn>: ` or `Error: ` line that closes a
    Starlark traceback at column 0 (EvalException.formatCallStack), without Bazel's closing summary,
    each once in order."""
    joined = []
    for line in stderr.splitlines():
        closes_trace = (line.startswith(("Error in ", "Error: ")) and joined
                        and "Traceback (most recent call last):" in joined[-1])
        if (line[:1].isspace() or closes_trace) and joined:
            joined[-1] = f"{joined[-1]} {line.strip()}"
        else:
            joined.append(line.strip())
    kept = []
    for line in joined:
        if line.startswith("ERROR:") and not QUERY_SUMMARY.fullmatch(line) and line not in kept:
            kept.append(line)
    return kept


def query_failure(result, expression, what="bazel query"):
    """The refusal of a failed query: Bazel's whole stderr to the log, and Bazel's ERROR lines, which
    --keep_going makes name every missing label and broken package of the query, in the message."""
    sys.stderr.write(result.stderr)
    lines = error_lines(result.stderr)
    shown = lines or [line.strip() for line in result.stderr.splitlines() if line.startswith("ERROR:")]
    partial = "; Bazel's result is partial, so it is refused" if result.returncode == 3 else ""
    unnamed = "" if any(QUERY_FAULT.search(line) for line in lines) else "; Bazel's stderr names no missing label"
    text = " ".join(lines)
    return QueryFailed(f"{what} exited {result.returncode} on {one_line(expression)}: "
                       f"{'; '.join(shown) or 'Bazel printed no ERROR line'}{partial}{unnamed}",
                       set(MISSING_TARGET.findall(text)), set(MISSING_PACKAGE.findall(text)))


def query_xml(expression):
    """The rules `bazel query` answers for expression, by label: kind, tags, data and env_inherit.
    A filegroup's data holds its srcs too: they reach a test's runfiles as its data does, and
    //packages/dispatch:e2e_harness_data holds PLAYWRIGHT_DATA in its srcs alone. Another rule's
    srcs are its own sources (a test's script, a binary's code), which data_reach does not follow.
    A failed query, a partial result among them, refuses (QueryFailed, query_failure)."""
    result = run_query(expression)
    if result.returncode != 0:
        raise query_failure(result, expression)
    rules = {}
    for element in ET.fromstring(result.stdout):
        if element.tag != "rule":
            continue
        lists = {item.get("name"): item for item in element.findall("list")}
        tags = [value.get("value") for value in lists["tags"].findall("string")] if "tags" in lists else []
        data = [value.get("value") for value in lists["data"].findall("label")] if "data" in lists else []
        if element.get("class") == "filegroup" and "srcs" in lists:
            data += [value.get("value") for value in lists["srcs"].findall("label")]
        env_inherit = ([value.get("value") for value in lists["env_inherit"].findall("string")]
                       if "env_inherit" in lists else [])
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data,
                                      "env_inherit": env_inherit}
    return rules


def one_line(text, limit=200):
    text = " ".join(text.split())
    return text if len(text) <= limit else text[:limit] + "…"


def population(universe):
    """The tests of universe (a list of labels, or None for //...), without generated inners,
    without a test tagged ci-step, which a leg runs as a step of its own rather than in its
    selection (step_tests reads those), and without the rig's test executables (a rig_binaries
    collector's binaries), which the skill-scenario rig runs with its own selection, so no leg
    runs them whole."""
    if universe is not None and not universe:
        return {}
    pattern = "//..." if universe is None else quoted_set(universe)
    held = "".join(f'except attr(tags, "\\b{tag}\\b", $t) ' for tag in HELD_TAGS)
    return query_xml(f'let t = tests({pattern}) in $t {held}'
                     'except attr(tags, "\\bci-step\\b", $t) '
                     f'except labels(binaries, kind("^{RIG_RULE} rule$", //...))')


def left_out(tags, route, job="", event=None):
    """Why the route leaves out a test with these tags, or None where it selects it."""
    for tag in (AUDIT_TAG, SHARED_IMAGE_TAG):
        if tag in tags:
            return tag
    if route == "pull_request":
        for tag in ("slow", "merge-group-placement"):
            if tag in tags:
                return tag
    if (route == "group" or (route == "full" and event == "workflow_dispatch")) and "merge-group-excluded" in tags:
        return "merge-group-excluded"
    if route == "release" and "release-comparison" not in tags:
        return "no release-comparison tag"
    if route == "named" and class_job(class_of(tags)) != job:
        return f"the {class_of(tags)} class, not {job}'s"
    return None


def step_tests(universe):
    """The tests of universe tagged ci-step, which population leaves out: each runs as a step of a
    leg of its class (the test Docker's canary, .github/workflows/ci.yaml), on the leg fact its
    tags name (STEP_FACTS), so the selection gives that fact to a leg wherever universe holds it."""
    if universe is not None and not universe:
        return {}
    pattern = "//..." if universe is None else quoted_set(universe)
    return query_xml(f'attr(tags, "\\bci-step\\b", tests({pattern}))')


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
        result = run_query(expression, output=("--output=label",))
        if result.returncode != 0:
            raise query_failure(result, expression, what="cannot read CI tool dependencies: bazel query")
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


def class_job(klass):
    return next(job for job, (name, _) in JOBS.items() if name == klass)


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


def data_reach(labels, rules):
    """For each label, every data label it reaches through the data of this repository's rules,
    up to DATA_DEPTH wrappers deep, and every variable that label or a rule it reaches declares in
    env_inherit: a wrapper takes its inner's environment (a timed_service_test its service's,
    bazel/sh/defs.bzl), so the variables a test reads are not all on its own rule. It loads only
    labels of this repository, so no external repository is fetched to answer it. Where a load
    fails, the refusal names each rule whose data lists a label Bazel named missing, or a label in
    a package Bazel named missing: Bazel names no rule there, since the query names the data labels
    themselves."""
    known = dict(rules)
    frontier = {data for label in labels for data in known[label]["data"]}
    for _ in range(DATA_DEPTH):
        load = {label for label in (main_repository_label(item) for item in frontier) if label} - set(known)
        if not load:
            break
        try:
            loaded = query_xml(quoted_set(load))
        except QueryFailed as failure:
            named = failure.targets
            listers = sorted({(rule, inner) for rule, entry in known.items() for item in entry["data"]
                              if (inner := main_repository_label(item))
                              and (inner in named or inner[2:].split(":", 1)[0] in failure.packages)})
            if not listers:
                raise
            where = {rule: "data or srcs" if known[rule]["kind"] == "filegroup" else "data" for rule, _ in listers}
            raise QueryFailed(str(failure) + "".join(f"; {rule} lists {label} in its {where[rule]}" for rule, label in listers),
                              failure.targets, failure.packages) from None
        known.update(loaded)
        for label in load - set(loaded):
            known[label] = {"kind": "file", "tags": [], "data": []}
        frontier = {data for label in loaded for data in loaded[label]["data"]}
    reach, inherited = {}, {}
    for label in labels:
        seen, stack = set(), list(known[label]["data"])
        variables = set(known[label].get("env_inherit", []))
        while stack:
            item = stack.pop()
            if item in seen:
                continue
            seen.add(item)
            inner = main_repository_label(item)
            if inner in known:
                stack.extend(known[inner]["data"])
                variables.update(known[inner].get("env_inherit", []))
        reach[label] = seen
        inherited[label] = variables
    return reach, inherited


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
    if args.route == "named" and args.job not in JOBS:
        raise Refusal(f"the named route names job {args.job!r}, which is no job a dispatch can name")
    daily_pair = os.environ.get("CI_DAILY_PAIR", "")
    if daily_pair not in ("", "true", "false"):
        raise Refusal(f"CI_DAILY_PAIR is {daily_pair!r}; want true, false or empty")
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
    else:
        # group (a merge group, the train or the merge bot's dispatch) requests every required
        # test, as full does, and Bazel's test cache answers the ones the change did not touch: root R6.
        universe = None
    tests = population(universe)
    steps = step_tests(universe)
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
    stepped = {job: [] for job in JOBS}
    readers = []
    expected = []
    rules = {**tests, **steps}
    for label in sorted(rules):
        tags = rules[label]["tags"]
        klass = class_of(tags)
        job = class_job(klass)
        prepared = sorted(tag for tag in tags if tag.startswith(LEG_PREPARE_PREFIX))
        if prepared and job not in LEG_PREPARE_JOBS:
            raise Refusal(f"{label} carries {', '.join(prepared)} and runs in the {klass} class, but only a "
                          f"{' or '.join(LEG_PREPARE_JOBS)} leg makes a leg-prepare preparation "
                          f"(dispatch-e2e-prepare.sh), so its leg would run it unprepared: tag it x86_64 or "
                          f"browser, or take the tag off")
        if DOCKER_TAG in tags and job not in DOCKER_JOBS:
            raise Refusal(f"{label} carries {DOCKER_TAG} and runs in the {klass} class, but only a "
                          f"{' or '.join(DOCKER_JOBS)} leg starts the test Docker and checks its contract (a "
                          f"test-browser leg runs in a container image with no dockerd, and its job has no canary "
                          f"step), so its leg would run it with no Docker: take the browser tag off, or the "
                          f"{DOCKER_TAG} tag")
        if left_out(tags, args.route, args.job, os.environ.get("GITHUB_EVENT_NAME")):
            continue
        if args.route == "release" and klass != "x86_64":
            raise Refusal(f"{label} is tagged release-comparison and runs in the {klass} class, but the release "
                          f"route starts test-x86_64 alone: tag it x86_64 or take the tag off")
        if label in steps:
            # A ci-step test the route keeps runs as a step of a leg of its class, never in a part:
            # the legs below give one of them the fact its tags name.
            stepped[job].append(label)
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
    reach, inherited = data_reach(selected, tests)
    pair = daily_pair == "true"

    out = Path(args.out)
    (out / "parts").mkdir(parents=True, exist_ok=True)
    legs, timeouts = {}, {}
    for job, (_, most) in JOBS.items():
        limit, setup = limit_minutes(table, job, pair)
        times = estimates(chosen[job], table, job)
        image = sorted(label for label in readers if label in times)
        others = {label: seconds for label, seconds in times.items() if label not in image}
        parts, predicted = pack(others, leg_count(others, most - 1 if image else most))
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
            withheld = {}
            for label in part:
                read = [variable for variable in PREPARED_VARIABLES if variable in tests[label]["env_inherit"]]
                if read and EXTERNAL_TAG not in tests[label]["tags"]:
                    withheld[label] = (f"reads {' and '.join(read)}, which the leg's prepare step builds with the "
                                       f"cache, so its run from nothing would run that cached build too")
            legs[job][str(number)] = {
                "labels": part,
                "predicted_test_seconds": predicted[number - 1],
                "bun_checkout": any(BUN_CHECKOUT_INSTALL in item for item in reached),
                "playwright": PLAYWRIGHT_DATA in reached,
                "dispatch_host": any(DISPATCH_HOST_TAG in tests[label]["tags"] for label in part),
                "docs_chromium": any(DOCS_CHROMIUM_TAG in tests[label]["tags"] for label in part),
                "machine_watch": any(USERNS_TAG in tests[label]["tags"] for label in part),
                "dispatch_build_cache": any("DISPATCH_BUILD_CACHE" in tests[label]["env_inherit"] for label in part),
                "daily": [label for label in part if EXTERNAL_TAG not in tests[label]["tags"] and label not in withheld],
                "daily_withheld": withheld,
                "docker": any(DOCKER_TAG in tests[label]["tags"] for label in part),
                "env_inherit": sorted(set().union(*(inherited[label] for label in part))),
            }
            deadlines = [deadline_of(label, tests[label]["tags"]) or 0 for label in part]
            minutes = max([leg_minutes(limit, setup, predicted[number - 1])]
                          + [math.ceil(seconds / 60) + setup for seconds in deadlines if seconds])
            if minutes > MAX_MINUTES:
                print(f"::warning::{job} leg {number} would need {minutes} minutes, above the {MAX_MINUTES} a hosted "
                      f"runner gives a job; it gets {MAX_MINUTES}", file=sys.stderr)
                minutes = MAX_MINUTES
            timeouts[f"{job}-{number}"] = minutes
        # Each ci-step test the route keeps runs as a step of one leg of its class, on the fact its
        # tags name: where no leg's part gives that fact already, the leg with the least estimated
        # test work takes it (a class with a test has no empty leg; one with none has its one empty
        # leg, which then sets up for the step alone, ci-leg.sh restores). Such a test is in no
        # part, so a change to it alone would otherwise run it nowhere.
        named = {}
        for label in stepped[job]:
            for tag in steps[label]["tags"]:
                if tag in STEP_FACTS:
                    named.setdefault(STEP_FACTS[tag], []).append(label)
        for fact, labels in sorted(named.items()):
            if any(entry[fact] for entry in legs[job].values()):
                continue
            number = min(legs[job], key=lambda n: (legs[job][n]["predicted_test_seconds"], int(n)))
            legs[job][number][fact] = True
            print(f"select: {job} leg {number} takes {fact} for {', '.join(labels)}, which runs as a step of its leg",
                  file=sys.stderr)

    selection = {
        "run_id": os.environ.get("GITHUB_RUN_ID", ""),
        "run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT", ""),
        "head_sha": os.environ.get("GITHUB_SHA", ""),
        "route": args.route,
        "started": started_jobs(args.route, args.job),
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


def read_json(path, what):
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError) as error:
        raise Refusal(f"{what} ({path}) could not be read as JSON: {one_line(str(error))}")


def gate_event(event):
    """The run a pull_request event starts, from its payload: `push` for a push run (PUSH_ACTIONS)
    or `held-label` for a run of HELD_LABEL's labeled or unlabeled event, and the head the event
    carries. ci.yaml starts `targets` on no other pull_request event, so any other is refused."""
    pull = event.get("pull_request") if isinstance(event, dict) else None
    if not isinstance(pull, dict):
        raise Refusal("the event payload holds no pull_request, and the gate decides a pull_request run alone")
    action = event.get("action")
    label = (event.get("label") or {}).get("name")
    if action in PUSH_ACTIONS:
        kind = "push"
    elif action in LABEL_ACTIONS and label == HELD_LABEL:
        kind = "held-label"
    else:
        raise Refusal(f"a pull_request event of action {action!r}{f' for label {label!r}' if label else ''} has no gate: "
                      f"ci.yaml starts targets on {', '.join(PUSH_ACTIONS)} and on {HELD_LABEL}'s "
                      f"{' and '.join(LABEL_ACTIONS)} alone")
    head = (pull.get("head") or {}).get("sha")
    if not isinstance(head, str) or not re.fullmatch(r"[0-9a-f]{40}", head):
        raise Refusal(f"the event's pull request head is {head!r}, not a commit id")
    return kind, head


def read_state(path):
    """pr-state.sh's read of the pull request, either {"unread": true, "why": ...} or its current
    head, labels and review decision. A file of any other shape is a fault of the reader, so it is
    refused rather than read as either."""
    state = read_json(path, "the pull request's state")
    if isinstance(state, dict) and state.get("unread") is True and isinstance(state.get("why"), str):
        return state
    if not (isinstance(state, dict) and isinstance(state.get("head"), str) and re.fullmatch(r"[0-9a-f]{40}", state["head"])
            and isinstance(state.get("labels"), list) and all(isinstance(label, str) for label in state["labels"])
            and (state.get("review_decision") is None or isinstance(state.get("review_decision"), str))
            and isinstance(state.get("draft"), bool) and isinstance(state.get("state"), str)):
        raise Refusal(f"the pull request's state ({path}) is neither unread nor a head, its labels, its review decision, "
                      f"its draft flag and its state: {one_line(json.dumps(state))}")
    return state


def read_head_runs(path):
    """pr-state.sh --head-runs' read of the head's other runs: the runs of ci.yaml whose ci-ok
    passed at the head (`passed`), and each other pull_request run of ci.yaml at the head with its
    status and its gate decision, null where its ci-targets of its current attempt holds none
    (`runs`). Unread, it holds nothing; a run that reads it and finds no file is refused."""
    runs = read_json(path, "the head's other runs")
    if isinstance(runs, dict) and runs.get("unread") is True:
        print(f"gate: the head's other runs could not be read ({runs.get('why')}), so none is counted", file=sys.stderr)
        return {"passed": [], "runs": []}
    if not (isinstance(runs, dict) and isinstance(runs.get("passed"), list) and all(is_run_id(run) for run in runs["passed"])
            and isinstance(runs.get("runs"), list)
            and all(isinstance(run, dict) and is_run_id(run.get("id")) and isinstance(run.get("status"), str)
                    and (run.get("decision") is None or run.get("decision") in DECISIONS) for run in runs["runs"])):
        raise Refusal(f"the head's other runs ({path}) are neither unread nor passed runs and runs with their status "
                      f"and decision: {one_line(json.dumps(runs))}")
    return runs


def is_run_id(value):
    return isinstance(value, int) and not isinstance(value, bool) and value > 0


def decide(kind, event_head, state, head_runs):
    """The gate's decision, (decision, head, run, why): the first row of "What a run does" in
    dispatch://INFRA-7964/spec ("The CI gate") that matches, with the approval gate of INFRA-6469
    (dispatch://INFRA-6469/ask/22e20d53-124b-4d57-930a-a5d3e84e8ab8) as the row before the last:
    a pull request's test jobs run only while GitHub reads its required review as approved, which
    the repository keeps through later pushes. head is the pull request's current head (the
    event's where the state is unread), run the run that tested-before and testing-now name."""
    if state.get("unread"):
        return ("test", event_head, None, f"the pull request's state could not be read ({state['why']}), so this run "
                "tests its head as it would with no gate")
    head = state["head"]
    if head != event_head:
        return ("stale", head, None, f"this run's head {event_head} is no longer the pull request's head: a newer head "
                f"exists, {head}, whose own run tests it")
    if HELD_LABEL in state["labels"]:
        return ("held", head, None, f"the merge window holds this pull request (label {HELD_LABEL}), so this run ran "
                f"no test; the merge-window check run on {head} names the holder")
    if kind == "held-label":
        if head_runs["passed"]:
            run = head_runs["passed"][0]
            return ("tested-before", head, run, f"run {run} already tested {head} and its ci-ok passed, so the hold's "
                    f"end needs no second test of it")
        testing = [run["id"] for run in head_runs["runs"] if run["status"] != "completed" and run["decision"] == "test"]
        if testing:
            return ("testing-now", head, testing[0], f"run {testing[0]} tests {head} now, and its ci-ok is the head's verdict")
    if state["review_decision"] != APPROVED:
        return ("unapproved", head, None, f"not tested: {head} needs an approving review. A pull request's CI runs its "
                f"test jobs once an approving review stands on it (GitHub's review decision reads "
                f"{state['review_decision'] or 'none'} now); the approval re-runs this run, which then tests the head")
    return ("test", head, None, f"{head} is the pull request's head, an approving review stands, and no hold does")


def no_test_selection(out, route):
    """Rewrites the selection under out as the one selection of every decision but test: no test
    job starts (each one's `if:` reads the gate's `tests` output), so `started` names none and no
    reader of the run's evidence is owed a leg's artifact; each job keeps one leg, the entry select
    wrote for its first leg emptied (no label, every flag false, no inherited variable), as the
    manifest's shape; and browser-expected.json lists no target, so ci-ok's browser rows owe none.
    Returns the `legs` and `timeouts` outputs."""
    manifest = out / "selection.json"
    selection = read_json(manifest, "the selection")
    table = read_table()
    legs, timeouts = {}, {}
    for job in JOBS:
        first = ((selection.get("legs") or {}).get(job) or {}).get("1")
        if not isinstance(first, dict):
            raise Refusal(f"the selection ({manifest}) holds no first leg of {job} to empty")
        legs[job] = {"1": {key: ([] if isinstance(value, list) else False if isinstance(value, bool)
                                 else 0 if is_seconds(value) else value) for key, value in first.items()}}
        for part in (out / "parts").glob(f"{job}-*.txt"):
            part.unlink()
        (out / "parts" / f"{job}-1.txt").write_text("")
        limit, setup = limit_minutes(table, job, False)  # a pull request's run is never the daily pair
        timeouts[f"{job}-1"] = leg_minutes(limit, setup, 0)
    selection.update({"route": route, "started": [], "complete": True, "legs": legs})
    manifest.write_text(json.dumps(selection, indent=2, sort_keys=True) + "\n")
    (out / "browser-expected.json").write_text(json.dumps({"targets": []}, indent=2) + "\n")
    return {job: [1] for job in JOBS}, timeouts


def gate(args):
    if args.route != "pull_request":
        raise Refusal(f"the gate decides a run of the pull_request route alone, not of {args.route!r}")
    kind, event_head = gate_event(read_json(args.event, "the event payload"))
    state = read_state(args.state)
    # A push run reads no other run of its head: it tests as with no gate where it may test.
    head_runs = read_head_runs(args.head_runs) if kind == "held-label" else {"passed": [], "runs": []}
    decision, head, run, why = decide(kind, event_head, state, head_runs)
    out = Path(args.out)
    outputs = {"decision": decision, "tests": "" if decision == "test" else "none", "head": head,
               "run": "" if run is None else str(run), "why": why}
    if decision != "test":
        legs, timeouts = no_test_selection(out, args.route)
        outputs["legs"] = json.dumps(legs, sort_keys=True, separators=(",", ":"))
        outputs["timeouts"] = json.dumps(timeouts, sort_keys=True, separators=(",", ":"))
    record = {"decision": decision, "kind": kind, "head": head, "event_head": event_head, "run": run, "why": why,
              "read": not state.get("unread"), "run_id": os.environ.get("GITHUB_RUN_ID", ""),
              "run_attempt": os.environ.get("GITHUB_RUN_ATTEMPT", "")}
    (out / "gate.json").write_text(json.dumps(record, indent=2, sort_keys=True) + "\n")
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        with open(output, "a") as handle:
            handle.writelines(f"{name}={value}\n" for name, value in outputs.items())
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as handle:
            handle.write(f"**{decision}**: {why}\n")
    print(f"gate: {decision}: {why}", file=sys.stderr)


def approved(args):
    """What an approval's run (ci-approved.yaml) does for the pull request's current head, printed
    as one JSON object: `rerun` the head's newest run whose gate tested nothing, `wait` for a run of
    the head whose decision is not known yet, `fail` where the state could not be read, or `none`
    with why."""
    state = read_state(args.state)
    unread = read_json(args.head_runs, "the head's other runs")
    head_runs = read_head_runs(args.head_runs)

    def answer(action, why, run=None):
        print(json.dumps({"action": action, "run": run, "why": why}, sort_keys=True))

    if state.get("unread"):
        return answer("fail", f"the pull request's state could not be read ({state['why']})")
    if isinstance(unread, dict) and unread.get("unread") is True:
        return answer("fail", f"the head's runs could not be read ({unread.get('why')})")
    head = state["head"]
    if state["state"] != "OPEN" or state["draft"]:
        return answer("none", f"the pull request is {'a draft' if state['draft'] else state['state'].lower()}: its "
                      "next ready run decides")
    if HELD_LABEL in state["labels"]:
        return answer("none", f"the merge window holds the pull request ({HELD_LABEL}): the label's removal starts its test")
    if state["review_decision"] != APPROVED:
        return answer("none", f"no approving review stands (GitHub's review decision reads "
                      f"{state['review_decision'] or 'none'})")
    if head_runs["passed"]:
        return answer("none", f"run {head_runs['passed'][0]} already tested {head} and its ci-ok passed")
    runs = sorted(head_runs["runs"], key=lambda run: run["id"], reverse=True)
    tested = [run for run in runs if run["decision"] == "test"]
    if tested:
        verb = "tests" if tested[0]["status"] != "completed" else "tested"
        return answer("none", f"run {tested[0]['id']} {verb} {head}; its result is the head's")
    pending = [run for run in runs if run["status"] != "completed" and run["decision"] is None]
    if pending:
        return answer("wait", f"run {pending[0]['id']} of {head} has not decided yet", pending[0]["id"])
    gated = [run for run in runs if run["decision"] in NO_TEST_DECISIONS]
    if not gated:
        return answer("none", f"no run of {head} decided anything to re-run: GitHub starts no pull_request run for a head "
                      "that conflicts with its base, and a draft's run decides nothing; a push starts the head's run")
    if gated[0]["status"] != "completed":
        return answer("wait", f"run {gated[0]['id']} of {head} decided {gated[0]['decision']} and has not ended", gated[0]["id"])
    return answer("rerun", f"run {gated[0]['id']} decided {gated[0]['decision']} at {head}, before the approval",
                  gated[0]["id"])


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
    gater = commands.add_parser("gate")
    gater.add_argument("--route", required=True)
    gater.add_argument("--event", required=True, help="the event payload, GITHUB_EVENT_PATH")
    gater.add_argument("--state", required=True, help="pr-state.sh's pr-state.json")
    gater.add_argument("--head-runs", required=True, help="pr-state.sh --head-runs' head-runs.json, read on a label run")
    gater.add_argument("--out", required=True, help="the selection's directory, which select wrote")
    gater.set_defaults(run=gate)
    approver = commands.add_parser("approved")
    approver.add_argument("--state", required=True, help="pr-state.sh's pr-state.json")
    approver.add_argument("--head-runs", required=True, help="pr-state.sh --head-runs' head-runs.json")
    approver.set_defaults(run=approved)
    args = parser.parse_args(argv)
    try:
        args.run(args)
    except Refusal as refusal:
        print(f"::error::{refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
