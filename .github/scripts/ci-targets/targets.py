#!/usr/bin/env python3
"""What each test leg of .github/workflows/ci.yaml runs, read from the Bazel graph alone.

The `targets` job runs this program after .github/scripts/ci-route.sh has named the run's route
and .github/scripts/edited-migrations-base.sh its base. Its one command:

select --route <route> [--job <job>] --execution <file> [--impacted <file> --base <sha>] [--times <file>]
       --out <dir>
  1. The population: `tests(<universe>)` without the tests tagged ci-inner, the inner tests of the
     wrappers, which only their wrapper runs, without the tests tagged ci-step, which a leg runs
     as a step of its own and never in its part (the test Docker's canary, ci.yaml's "Check the
     test Docker's contract"; the ci-step tests of the same universe are read apart, for step 5),
     without the test executables a rig_binaries collector (packages/daemon/rig_binaries.bzl)
     holds, which the skill-scenario rig runs with its own -test.run selection, and without the
     tests tagged graph-audit, the graph
     audits that .github/scripts/graph-checks.sh runs itself exactly once per admitted route:
     last in build leg 1 on pull_request, last in test-arm64 leg 1 on group, full and named test-arm64 dispatches, or in
     targets on release and other named dispatches. This placement changes no test population.
     The repository-cache fill still fetches the audits. The universe is the impacted targets
     .github/scripts/ci-targets/impacted.sh wrote on the pull_request route (all of them, //...,
     where it wrote that pattern), and //... on every other route: group (a merge group, the
     train or the merge bot's push) requests every required test, and Bazel's test cache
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
     holds the file; a change to a comment or a blank line alone widens nothing. So does a change
     to the program .bazelrc's --run_under runs every test under, or to the BUILD file that builds
     it (RUN_UNDER_FILES): Bazel adds that label to a test only in its configured graph, and the
     query graph bazel-diff hashes holds no test's edge to it.
  2. The classes, from the tags: `browser`; `x86_64` without browser; arm64, the rest. Each class
     is one test job: test-browser, test-x86_64 and test-arm64. A test that reads the listener
     image (ENVOY_SMOKE_IMAGE or ENVOY_SMOKE_HELD_PORT_IMAGE in its env_inherit) must be of the
     x86_64 class, as the image is linux/amd64: one of another class refuses the selection. So
     does a test of the arm64 class that carries a leg-prepare:<preparation> tag, since only a
     test-x86_64 or test-browser leg makes those preparations (dispatch-e2e-prepare.sh), and a
     test of the browser class tagged requires-docker, ci-step or not, since only a test-arm64 or
     test-x86_64 leg starts the test Docker and checks its contract: a test-browser leg runs in a
     container image with no dockerd, and its job has no canary step.
     Each class runs on one architecture, arm64 on arm64 and x86_64 and browser on x86_64, on
     GitHub's runners and on an operator's executors alike (bazel/remote/README.md). A test's
     property set is the test.-prefixed keys of its exec_properties without the prefix, with its
     class's architecture as `arch`. bazel/remote/property-sets.json, a sorted JSON array of
     such objects, lists each (architecture, set) pair, and an operator serves each pair it lists
     with one executor pool. A test the route selects, a ci-step one included, and a test a pull
     request leaves out for the group to run, whose pair the list does not hold, refuses the
     selection. On the group route, which reads all of //..., every test of //... is held to the
     list, and a listed pair that no test of //... asks for refuses it too.
     A test whose exec_properties hold a key without the test. prefix, which every action of the
     target would take, its builds included, or test.arch or test.OSFamily, which its platform
     sets, refuses the selection on every route.
     So does a test that Bazel runs on the machine that runs it, never on an executor, whatever
     --noremote_local_fallback says: one tagged local, no-remote, no-remote-exec or exclusive
     (exclusive-if-local is the tag of a test that runs alone), or whose rule sets local = True.
     Every test the route reads is held to this, a test the route then leaves out included, and
     the refusal names each.
  3. What the route leaves out or keeps: every route leaves out tests tagged ci-shared-image, the
     image targets the image leg's preparation builds (step 4); pull_request leaves out each
     reached test whose effective timeout is long or eternal, and each tagged external: its
     timeout attribute, else its size's (small short, medium moderate, large long, enormous
     eternal; no size is medium), Bazel's own rule for --test_timeout_filters. ci-leg.sh runs a
     pull request's legs with --test_timeout_filters=short,moderate and
     --test_tag_filters=-external, so a part that held such a test would leave it unrun; the merge
     group or the train runs it once. It also leaves out each reached reader of the listener image
     (step 2), so a pull request has no image leg: the image job keeps its merge-group and daily
     placement. One `select:` line names each such test and why, and pr-left-out.json records
     them; group, and full when a
     workflow_dispatch starts it (a manual dispatch of main or main-bypass-check.yaml's), leave out
     the tests tagged merge-group-excluded; full keeps every other test; release keeps only the tests tagged
     release-comparison, which must all be x86_64, since the route starts test-x86_64 alone; named
     keeps only the named job's class, and leaves out the tests tagged named-opt-in unless the
     dispatch sets ci.yaml's named-opt-in input (CI_NAMED_OPT_IN=true), naming each one it leaves
     out in a notice. A ci-step test is kept or left out by the same rules, by its own tags and
     attributes.
  4. The legs of each class and its partition across them, which decide only where a test runs,
     never whether. The table's uncached_seconds estimates each test: .github/ci/test-times.json,
     with each row of --times, the live test times (live-times.sh fetch), that a later run measured
     or that the checked-in table lacks; a test without a row uses
     the nearest-rank 90th percentile of the job's selected measurements (or of all rows, or 60
     seconds if there are none), and a notice names it. For packing, an unreached test costs a
     cache check, an external test its full estimate, and a reached test its estimate times the
     share of the 4-CPU machine it holds: the larger of the CPUs it reserves (one, or a cpu: or
     resources:cpu: tag's) out of four and the memory it reserves (its size's, or a
     resources:memory: tag's) out of the leg's memory budget, at most the whole machine, which an
     exclusive-if-local test holds. A change to a CI runtime-option writer or identity producer
     prices every selected test as reached, since it can re-key tests beyond bazel-diff's answer.
     With unknown reach, measured execution probabilities weight these estimates; fresh and
     daily-pair runs count the full uncached work. Each class takes enough legs for its
     expected work and spreads serial work, within JOBS' caps. It also spreads uncached work to
     fit the existing family and hosted-runner time limits where possible. A test larger than
     that budget goes first on a leg alone; otherwise LPT places exclusive-if-local work first, then
     other serial work (external, or holding the whole machine), then the rest, and keeps two
     reached tests whose resources:memory reservations together exceed the leg's memory budget
     (.bazelrc's build:ci --local_resources=memory) on different legs, adding a leg where that is
     needed and the job's cap allows. The listener image's readers
     all go to one more leg, test-x86_64's last, whose preparation builds the image once for them
     (ci-leg.sh prepare), and the class's other tests go to the legs before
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
     in no part, so a selection that holds no requires-docker test still runs it where the route
     keeps it (it is tagged external, so a pull request leaves it out: there it runs only on a leg a
     selected requires-docker test gives docker). And
     env_inherit, every variable its public tests, or a rule their data reaches (a wrapper's inner,
     a timed service test's service), declare in env_inherit, sorted, from which ci-leg.sh restores
     decides which tools the leg installs. The leg's preparation (.github/scripts/ci-leg.sh,
     dispatch-e2e-prepare.sh) reads these facts, never the labels, so a target gets a preparation
     by declaring it.
  6. Each leg's time limit, in minutes: its family's ordinary limit from the table where it names
     one, else its setup plus LEG_WORK_FACTOR times its estimated test work plus LEG_BUILD_MINUTES;
     where the leg holds a test whose own deadline (its tag deadline:<seconds>) plus the setup,
     LEG_BUILD_MINUTES and LEG_TAIL_MINUTES is longer, that. The setup is the table's setup_minutes
     for the family, which test-times measures as all of a leg's time outside its test step (the
     steps before it and the steps after it), else DEFAULT_SETUP_MINUTES. The test step's own limit
     is that limit less its setup and LEG_TAIL_MINUTES, at least 2 minutes (a shorter one refuses
     the selection), and the leg's entry carries it as step_minutes: ci-leg.sh interrupts Bazel 60 s
     before it, in a job container too, where the runner's signal at the limit reaches no process
     of the step, and the step ends `failure`, so the evidence, upload and verdict steps after it
     still run. On a run that owes the daily pair, whose run from nothing follows the evidence step,
     that step gets a limit of its own: the table's pair limit less the ordinary limit, and at least
     its run's own estimate (LEG_WORK_FACTOR times the work, plus LEG_BUILD_MINUTES), within
     MAX_MINUTES and at least 2 (a shorter one refuses the selection); the leg's limit is the
     ordinary limit plus the daily step's. GitHub cancels a leg that runs past its own limit, which
     then runs no step under `!cancelled()`, and ci-ok fails a cancelled leg.
  It writes, under --out: parts/<job>-<leg>.txt for each leg of each test job, 1 to the job's
  count (one label a line, empty for a class's one empty leg); selection.json, the manifest every
  leg validates before it runs (.github/scripts/ci-leg.sh validate), whose `started` names the
  test jobs the route starts (started_jobs): every job keeps its partition entry, so it is the one
  record of which legs run and owe a reader of the run's evidence an artifact
  (.github/scripts/leg_selection.py); browser-expected.json,
  each selected browser test's identity from its tags (e2e-lane and e2e-shard, or e2e-project),
  which ci-ok's browser row accounting reads (a browser test with neither identity, or both,
  refuses the selection); pr-left-out.json, each reached test the pull_request route leaves out
  for its timeout, the external tag or the listener image (step 3), by label, with its reason,
  "timeout long", "timeout eternal", "external" or "listener image" (`{}` on every other route);
  and build-parts/<n>.txt, one for each leg of ci.yaml's `build` job, 1 to its count, what that leg
  builds on a pull request (bazel build --target_pattern_file), one label a line, sorted. The list
  is explicit labels, a widened change's too: `kind(rule, <universe>)`, where the universe is the
  impacted targets or all of //... (impacted.sh wrote it, or a widening rule of step 1 holds),
  less the rules tagged manual and every test the selection puts in a part, as its leg builds it
  and fails on a build failure, or leaves out (pr-left-out.json), as the merge group builds and
  runs it, and a pull request builds no expensive test's inputs either.
  It takes one leg for each BUILD_LEG_TARGETS labels, at least one, at most BUILD_MAX_LEGS and at
  most one for each package; each package's labels go to one leg, where their dependencies
  overlap, the packages dealt largest first onto the leg with the fewest labels (the lower on a
  tie). An empty change, and every other route, gives the one empty build-parts/1.txt. It appends
  to $GITHUB_OUTPUT the five outputs ci.yaml reads: `legs=<JSON>`, each test job's leg numbers,
  from which the job builds its matrix; `timeouts=<JSON>`, each leg's time limit by
  `<job>-<leg>`, which its timeout-minutes reads; `ordinary-timeouts=<JSON>`, each leg's test step
  limit by `<job>-<leg>`, which that step's timeout-minutes reads; `daily-timeouts=<JSON>`, each
  leg's daily step limit by `<job>-<leg>` on a run that owes the daily pair (empty on any other
  run, whose daily step does not run), which that step's timeout-minutes reads; and
  `build-legs=<JSON>`, the build job's leg numbers, from which it builds its matrix ([1] on every
  route but pull_request). No job's or step's `if:` reads any of them.

Run from the repository's root. BAZEL names the Bazel command (default: bazel). select reads
GITHUB_RUN_ID, GITHUB_RUN_ATTEMPT, GITHUB_SHA and GITHUB_EVENT_NAME from the environment, as
Actions sets them, plus CI_DAILY_PAIR, CI_LEG_FRESH and CI_NAMED_OPT_IN. A refusal prints an
::error:: line and exits 1.
"""

import argparse
import json
import math
import os
import re
import shlex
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
# A pull request's `build` job (ci.yaml) builds its list (build_targets) over legs of its own: one
# for each BUILD_LEG_TARGETS labels, at least one, at most BUILD_MAX_LEGS, and at most one for each
# package, since a package's labels stay on one leg, where their dependencies overlap. One runner's
# build of a widened change's //... had done 18,859 of its 31,496 actions after 14 minutes (run
# 50584632908), far past a pull-request job's ten minutes.
BUILD_LEG_TARGETS = 1000
BUILD_MAX_LEGS = 6
# Median remote-cache hit's timingBreakdown in 2,968 results from group runs 50522714514 and
# 50504433478 and full run 50520323471: 0.65, 0.74 and 0.65 seconds respectively.
CACHE_SECONDS = 0.7
# The hosted test runners have four CPUs, and a leg's Bazel hands its local actions all four (no rc
# line sets --local_resources=cpu). A running test holds a share of its leg's machine
# (machine_share): the larger of the CPUs it reserves out of these four and the memory it reserves
# out of the leg's memory budget (BAZELRC below), at most the whole machine, so a leg's packed work
# is never less than the CPU-seconds or the memory its tests reserve over that time allow. An
# exclusive-if-local test holds the whole machine, since Bazel runs it alone; an external test also
# counts whole, which spreads the work no cache answers (#10986). Group run 50688967040's packing
# counted each test that was neither exclusive nor external at a quarter of its run, whatever it
# reserved: //packages/pi-legion:bun_test (cpu:4, 726.8 s uncached) had a run cost of 181.7 s.
# INFRA-6469 measured one-PR and window execution rates for slow tests and exclusive browser shards;
# the event is a proxy for each.
TEST_PARALLELISM = 4
RUN_CHANCE = {"merge_group": (0.19, 1 / 3), "window": (0.54, 0.87)}
EXCLUSIVE_TAG = "exclusive-if-local"
# The tags through which a test reserves CPUs from Bazel's local resources, in place of its one CPU
# (Bazel 8.9.0's TestTargetProperties: a test may carry one of them).
CPU_TAG_PREFIXES = ("cpu:", "resources:cpu:")
# The MB Bazel 8.9.0 reserves for a test of each size whose tags reserve no memory
# (TestTargetProperties' SMALL_RESOURCES to ENORMOUS_RESOURCES); a test that sets no size is medium.
SIZE_MEMORY_MB = {"small": 20, "medium": 100, "large": 300, "enormous": 800}
# The memory a test leg's Bazel hands its local actions at once: `--local_resources=memory=<MB>` (or
# the deprecated `--local_ram_resources=<MB>`) as `bazel test --config=ci` reads it from .bazelrc
# and the files it imports. Two tests whose resources:memory reservations together exceed it cannot
# run at once on a leg, so on one leg they run one after the other: in the merged tree of
# INFRA-6469, go_vet_linux (7,100 MB, 572 s) and dispatch_checkout_builds_test (5,800 MB, 307 s)
# shared a leg, and it was the longest. The packing keeps such tests on different legs.
BAZELRC = Path(".bazelrc")
# The rc lines `bazel test --config=ci` applies, in Bazel's order: the lines of no config, then the
# expansion of --config=ci; within each, common (or always), then build, then test lines, each in
# the order the files hold them. The last value set wins.
RC_ORDER = [(config, commands) for config in ("", "ci") for commands in (("always", "common"), ("build",), ("test",))]
MEMORY_TAG = "resources:memory:"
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
# A test whose server no CI configuration starts (a corpus copy, a seeded measurement database, a
# server built without an extension): it runs only by hand, so no route selects it, and no CI run
# reports its skip as a pass. Such a target is tagged manual too, so //... does not build it.
CI_EXCLUDED_TAG = "ci-excluded"
# A test whose run costs a named dispatch more than its class's other tests: the group and full
# routes keep it, and a named dispatch runs it only when it asks (ci.yaml's named-opt-in input).
NAMED_OPT_IN_TAG = "named-opt-in"
# The test that holds such a test runs it, so no route selects it.
HELD_TAGS = ("ci-inner", "ci-service-inner")
# The skill-scenario rig runs these executables with its own selection.
RIG_RULE = "rig_binaries"
TIMES = Path(".github/ci/test-times.json")
# The leg allows unprivileged user namespaces before running tests with this tag.
USERNS_TAG = "requires-userns"
EXTERNAL_TAG = "external"
# Bazel's own rule for --test_timeout_filters: a test's timeout is its timeout attribute, else its
# size's, and a test that sets no size is medium. A pull request's legs run only the reached tests
# whose timeout is one of PULL_REQUEST_TIMEOUTS, and no test tagged external (ci-leg.sh).
TIMEOUT_OF_SIZE = {"small": "short", "medium": "moderate", "large": "long", "enormous": "eternal"}
PULL_REQUEST_TIMEOUTS = ("short", "moderate")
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
# A family's setup, before the table measures it: checkout, restores, installs and setup-bazel. The
# table's setup_minutes is wider: all of a leg's time outside its test step, so it holds the steps
# after the test step too, and a measured family's test step limit leaves that time twice.
DEFAULT_SETUP_MINUTES = 15
# A leg's limit where the table names none: its setup, twice its estimated test work (its tests'
# uncached seconds summed as if they ran one at a time), and 15 minutes for builds and evidence.
LEG_WORK_FACTOR = 2
LEG_BUILD_MINUTES = 15
# What a leg runs after its step "Run this leg's ordinary bazel test", which that step's own limit
# (the `ordinary-timeouts` output: the leg's limit less its setup and this, and less the daily
# step's own limit on a run that owes the daily pair) leaves time for: the evidence, upload and
# verdict steps, leg 1's graph checks, the post steps and the containers' stop.
# ci-leg.sh interrupts the Bazel client 60 s before that limit (its own deadline, from the leg's
# step_minutes, which a step in a job container needs, since the runner's signal at the limit
# reaches no process there), so the server cancels the run and the step ends `failure`. Those steps
# then run and keep its evidence, where a job cut at its own limit is `cancelled` and runs none of
# them. Measured over 860 legs of 50 runs
# (2026-12-16): at most 3.25 minutes, on a leg 1 whose graph checks took 181 s, and 0.75 for the
# other legs; setup-bazel's remote-cache drain, which may wait 60 s, took a second or less in the
# slowest legs, so its bound adds about a minute: 5.
LEG_TAIL_MINUTES = 5
# How many wrappers deep a test's data is followed for bun_checkout and playwright (a filegroup's
# srcs count as its data: query_xml).
DATA_DEPTH = 4
# The (architecture, set) pairs an operator's executor pools serve (bazel/remote/README.md).
PROPERTY_SETS = Path("bazel/remote/property-sets.json")
# The prefix of a test's exec_properties that the test action alone takes, which names a set.
TEST_PROPERTY = "test."
# The architecture each class runs on.
CLASS_ARCH = {"arm64": "arm64", "x86_64": "x86_64", "browser": "x86_64"}
# The properties each execution platform of bazel/remote/BUILD.bazel sets, which no test sets.
PLATFORM_PROPERTIES = ("OSFamily", "arch")
# The tags with which Bazel runs a test on the machine that runs Bazel and never sends it to an
# executor, which --noremote_local_fallback does not change: exclusive adds no-remote-exec, and
# exclusive-if-local is the tag of a test that runs alone. A rule's local = True is the local tag.
CLIENT_TAGS = ("exclusive", "local", "no-remote", "no-remote-exec")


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
    """The rules `bazel query` answers for expression, by label: kind, tags, data, env_inherit,
    exec_properties, local, and size and timeout, each None (local False) where the rule sets none
    (--noxml:default_values prints no attribute its BUILD file leaves at its default, so an absent
    one is the default). A filegroup's data holds its srcs too: they reach a test's runfiles as its
    data does, and //packages/dispatch:e2e_harness_data holds PLAYWRIGHT_DATA in its srcs alone.
    Another rule's srcs are its own sources (a test's script, a binary's code), which data_reach
    does not follow. A failed query, a partial result among them, refuses (QueryFailed,
    query_failure)."""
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
        strings = {item.get("name"): item.get("value") for item in element.findall("string")}
        # A string_dict prints as <dict name=...><pair><string value=key/><string value=value/></pair>.
        exec_properties = {}
        for item in element.findall("dict"):
            if item.get("name") == "exec_properties":
                for pair in item.findall("pair"):
                    key, value = (string.get("value") for string in pair.findall("string"))
                    exec_properties[key] = value
        local = any(item.get("name") == "local" and item.get("value") == "true" for item in element.findall("boolean"))
        rules[element.get("name")] = {"kind": element.get("class"), "tags": tags, "data": data,
                                      "env_inherit": env_inherit, "exec_properties": exec_properties,
                                      "local": local, "size": strings.get("size"),
                                      "timeout": strings.get("timeout")}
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


def left_out(tags, route, job="", event=None, opt_in=False):
    """Why the route leaves out a test with these tags, or None where it selects it."""
    for tag in (AUDIT_TAG, SHARED_IMAGE_TAG, CI_EXCLUDED_TAG):
        if tag in tags:
            return tag
    if (route == "group" or (route == "full" and event == "workflow_dispatch")) and "merge-group-excluded" in tags:
        return "merge-group-excluded"
    if route == "release" and "release-comparison" not in tags:
        return "no release-comparison tag"
    if route == "named" and class_job(class_of(tags)) != job:
        return f"the {class_of(tags)} class, not {job}'s"
    if route == "named" and NAMED_OPT_IN_TAG in tags and not opt_in:
        return NAMED_OPT_IN_TAG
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


def pull_request_left_out(rule):
    """Why a pull request's legs may not run this reached test, or None where they may: its
    timeout (TIMEOUT_OF_SIZE) is long or eternal, it is tagged external, or it reads the listener
    image. The first two leave R4's fast set (dispatch://INFRA-6469/spec#r-pr-runs): "A fast test
    is a test target whose timeout class is `short` or `moderate` ... with no `external` tag", and
    "No pull-request run of a CI workflow starts a slow test (timeout class `long` or `eternal`, or
    an `external` tag)". ci-leg.sh holds the legs to that set (--test_timeout_filters=short,moderate
    --test_tag_filters=-external), so a part that held such a test would leave it unrun. A reader of
    the image is a test whose own env_inherit names one of IMAGE_VARIABLES, the listener image or
    the held-port image built on it; another test of its package is no reader. A reader falls under
    R8's image exception (dispatch://INFRA-6469/spec#r-small): "a suite whose tests need an image
    built at the head ... runs in a merge group that the build graph shows it reaches, and in the
    daily run on `main`". The merge group or the train runs each such test once."""
    timeout = rule["timeout"] or TIMEOUT_OF_SIZE[rule["size"] or "medium"]
    if timeout not in PULL_REQUEST_TIMEOUTS:
        return f"timeout {timeout}"
    if EXTERNAL_TAG in rule["tags"]:
        return EXTERNAL_TAG
    if any(variable in rule["env_inherit"] for variable in IMAGE_VARIABLES):
        return "listener image"
    return None


def build_targets(universe, tests):
    """What a pull request's `build` job builds: the rules of universe (a list of labels of this
    repository, or None for //...) that are not tagged manual, as a wildcard builds no manual target
    either (an impacted source or generated file is no rule), less tests: each test selected into a
    part, whose leg builds it and fails on a build failure, and each reached test the route leaves
    out (pr-left-out.json), which the merge group builds and runs, since a pull request builds no
    expensive test's inputs either (the Lean cores' builds took the last 16 of a widened build's
    30 minutes, run 50594792839). The list is explicit labels on a widened change too, so
    build_legs can split it. A failed query, a partial result among them, refuses (query_failure)."""
    if universe is not None and not universe:
        return []
    pattern = "//..." if universe is None else quoted_set(universe)
    expression = f'let r = kind(rule, {pattern}) in $r except attr(tags, "\\bmanual\\b", $r)'
    result = run_query(expression, output=("--output=label",))
    if result.returncode != 0:
        raise query_failure(result, expression, what="cannot read the rules the change reaches: bazel query")
    rules = {label for label in map(main_repository_label, result.stdout.split()) if label is not None}
    return sorted(rules - set(tests))


def build_legs(labels):
    """The build job's legs for labels: one for each BUILD_LEG_TARGETS of them, at least one, at most
    BUILD_MAX_LEGS and at most one for each package. Each package's labels go to one leg, where their
    dependencies overlap: the packages dealt largest first (by name on a tie) onto the leg with the
    fewest labels, the lower leg on a tie. Each leg's labels sorted; one empty leg for no label."""
    packages = {}
    for label in labels:
        packages.setdefault(label.split(":", 1)[0], []).append(label)
    count = max(1, min(BUILD_MAX_LEGS, len(packages), math.ceil(len(labels) / BUILD_LEG_TARGETS)))
    legs = [[] for _ in range(count)]
    for package in sorted(packages, key=lambda name: (-len(packages[name]), name)):
        min(legs, key=len).extend(packages[package])
    return [sorted(leg) for leg in legs]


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


# The program .bazelrc's --run_under runs every test under (//bazel/sh:test_path), and the BUILD
# file that builds it: every test runs it, and no test's edge to it is in the query graph.
RUN_UNDER_FILES = frozenset({"bazel/sh/test-path.sh", "bazel/sh/BUILD.bazel"})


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


def runtime_key_options_changed(base, paths):
    """Whether changed CI execution inputs can alter a leg's runtime Bazel options."""
    # The producers of the runtime identities. The lines of the browser script that decide their
    # values (its bazel build and bazel cquery) hold no marker the scan below reads, so any edit of a
    # producer counts, as for the Go sources.
    identity_sources = ("tools/bazelci/cmd/runtime-inputs/", "tools/bazelci/runtimeinputs/",
                        "tools/bazelci/inputidentity/", ".github/scripts/dispatch-browser-runtime-inputs.sh")
    if any(path.startswith(identity_sources) and not path.endswith("_test.go") for path in paths):
        return True
    if not paths:
        return False
    result = subprocess.run(["git", "diff", "--no-ext-diff", "--no-color", "--no-renames", "--unified=0",
                             base, "HEAD", "--", *paths], capture_output=True, text=True)
    if result.returncode != 0:
        raise Refusal(f"git diff {base} HEAD for CI runtime options failed, so whether test cache keys change is "
                      f"unknown: {one_line(result.stderr)}")
    marker = re.compile(r"test:ci\s+--|--(?:test_env|action_env)(?:=|\s)|runtime\.bazelrc|"
                        r"runtime-inputs|BROWSER_IMAGE|BROWSER_CONTAINER_OPTIONS|"
                        r"\$\{?rc(?:_lines)?\b|\blines\+=")
    in_hunk = False
    for line in result.stdout.splitlines():
        if line.startswith("diff --git "):
            in_hunk = False
        elif line.startswith("@@"):
            in_hunk = True
        elif in_hunk and line[:1] in ("+", "-"):
            text = line[1:].lstrip()
            if text and not text.startswith(("#", "//", "/*")) and marker.search(text):
                return True
    return False


def class_of(tags):
    if "browser" in tags:
        return "browser"
    return "x86_64" if "x86_64" in tags else "arm64"


def set_text(pair):
    """A pair: a JSON object, keys sorted."""
    return json.dumps(dict(pair), sort_keys=True)


def property_set(label, rule, klass):
    """The (architecture, set) pair a test asks for, as sorted (key, value) items: the test.-prefixed
    keys of its exec_properties without the prefix, and its class's architecture as arch. A key
    without the prefix, or one its platform sets, refuses."""
    properties = {}
    for key, value in rule.get("exec_properties", {}).items():
        if not key.startswith(TEST_PROPERTY):
            raise Refusal(f"{label} sets the execution property {key!r} without the {TEST_PROPERTY} prefix, which "
                          f"every action of the target would take, its builds included: write "
                          f"{TEST_PROPERTY}{key}")
        name = key[len(TEST_PROPERTY):]
        if name in PLATFORM_PROPERTIES:
            raise Refusal(f"{label} sets {key!r}, a property its platform sets (bazel/remote/BUILD.bazel): take it "
                          f"off; its class gives its architecture")
        properties[name] = value
    return tuple(sorted({**properties, "arch": CLASS_ARCH[klass]}.items()))


def read_property_sets(path=PROPERTY_SETS):
    """The pairs the list holds, each as property_set gives a test's. The list is a JSON array of
    objects of strings, each with the arch of a class and no test.-prefixed key, sorted by their
    sorted items, each pair once."""
    try:
        listed = json.loads(path.read_text())
    except (OSError, json.JSONDecodeError) as error:
        raise Refusal(f"cannot read the property sets from {path}: {error}") from error
    if not isinstance(listed, list) or not all(
            isinstance(entry, dict) and all(isinstance(value, str) for value in entry.values()) for entry in listed):
        raise Refusal(f"{path}: want a JSON array of objects whose values are strings")
    arches = sorted(set(CLASS_ARCH.values()))
    for entry in listed:
        if entry.get("arch") not in arches or any(key.startswith(TEST_PROPERTY) for key in entry):
            raise Refusal(f"{path}: {json.dumps(entry, sort_keys=True)} is no set of an architecture: each names its "
                          f"arch ({' or '.join(arches)}) and its properties without the {TEST_PROPERTY} prefix")
    pairs = [tuple(sorted(entry.items())) for entry in listed]
    if pairs != sorted(set(pairs)):
        raise Refusal(f"{path}: want each pair once, sorted by its sorted keys and values, as "
                      f"{json.dumps([dict(pair) for pair in sorted(set(pairs))])}")
    return set(pairs)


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


def newest_run(row):
    """The newest CI run (by id, which GitHub hands out in order) a table row was measured in, or 0."""
    runs = (row or {}).get("uncached_runs")
    if not isinstance(runs, list):
        return 0
    return max((int(run) for run in runs if str(run).isascii() and str(run).isdigit()), default=0)


def with_live_rows(table, path):
    """The checked-in table, with each row of the live table at path (live-times.sh fetch: the
    checked-in rows with every group run since folded in) that a later run measured, or that the
    checked-in table lacks. Limits and the rest stay the checked-in table's. A live table that
    cannot be read leaves the checked-in one and a warning: the times only move tests between
    legs. Returns the table and the number of live rows it took."""
    try:
        rows = json.loads(Path(path).read_text())["targets"]
        if not isinstance(rows, dict):
            raise TypeError("its `targets` is no object")
    except (OSError, ValueError, KeyError, TypeError) as error:
        print(f"::warning::the live test times at {path} cannot be read ({one_line(str(error))}); the legs are "
              f"packed by {TIMES} alone", file=sys.stderr)
        return table, 0
    merged = dict((table or {}).get("targets") or {})
    taken = 0
    for label, row in rows.items():
        if (isinstance(row, dict) and is_seconds(row.get("uncached_seconds"))
                and math.isfinite(row["uncached_seconds"]) and row["uncached_seconds"] >= 0
                and newest_run(row) > newest_run(merged.get(label))):
            merged[label] = row
            taken += 1
    return {**(table or {}), "targets": merged}, taken


def rc_lines(path, workspace):
    """The lines of an rc file, each import's (or try-import's) lines standing where its line does,
    as Bazel reads them. A missing import is refused, as Bazel refuses it; a missing try-import is
    skipped."""
    lines = []
    for line in path.read_text().splitlines():
        try:
            words = shlex.split(line, comments=True)
        except ValueError:
            words = None
        if words and words[0] in ("import", "try-import") and len(words) > 1:
            imported = Path(words[1].replace("%workspace%", str(workspace)))
            if imported.exists():
                lines.extend(rc_lines(imported, workspace))
            elif words[0] == "import":
                raise Refusal(f"{path}: {line!r} imports {imported}, which does not exist")
            continue
        lines.append(line)
    return lines


def memory_settings(line):
    """The memory values the options of one rc line set, in order: each `--local_resources=memory=V`
    or `--local_resources memory=V`, and each `--local_ram_resources=V` or `--local_ram_resources V`,
    anywhere on the line. A line that names local_resources and memory, or local_ram_resources, in no
    form this reads, is refused: Bazel may read a budget from it that this would miss."""
    try:
        words = shlex.split(line, comments=True)
    except ValueError:
        words = None
    values = []
    for index, word in enumerate(words or []):
        following = words[index + 1] if index + 1 < len(words) else ""
        if word.startswith("--local_resources="):
            given = word[len("--local_resources="):]
        elif word == "--local_resources":
            given = following
        elif word.startswith("--local_ram_resources="):
            given = "memory=" + word[len("--local_ram_resources="):]
        elif word == "--local_ram_resources":
            given = "memory=" + following
        else:
            continue
        if given.startswith("memory="):
            values.append(given[len("memory="):])
    text = line if words is None else " ".join(words)
    names_memory = ("local_resources" in text and "memory" in text) or "local_ram_resources" in text
    if names_memory and not values:
        raise Refusal(f"the rc line {line!r} names the local memory resource in no form this reads, so the "
                      f"memory budget of a test leg is unknown: write it as --local_resources=memory=<MB>")
    for value in values:
        if not value.isdigit():
            raise Refusal(f"the rc line {line!r} sets the local memory resource to {value!r}, no whole number of "
                          f"MB, so which reached tests can share a test leg is unknown: write the MB")
    return [int(value) for value in values]


def leg_memory_budget(path=BAZELRC, workspace=None):
    """The MB of memory a leg's Bazel hands its local actions at once under `bazel test --config=ci`:
    the last memory value of .bazelrc and the files it imports, in RC_ORDER, or None where they set
    none (Bazel's default then depends on the machine, so no pair is known to clash). Every line is
    checked, so a malformed one is refused whichever config it names."""
    if not path.exists():
        return None
    lines = rc_lines(path, workspace or path.resolve().parent)
    settings = [(line, memory_settings(line)) for line in lines]
    budget = None
    for config, commands in RC_ORDER:
        for line, values in settings:
            try:
                words = shlex.split(line, comments=True)
            except ValueError:
                continue
            if values and words and words[0].partition(":")[::2] in [(command, config) for command in commands]:
                budget = values[-1]
    return budget


def reserved(label, tags, prefixes, unit):
    """The amount label reserves through a tag of one of prefixes, or None where none does."""
    for tag in tags:
        prefix = next((prefix for prefix in prefixes if tag.startswith(prefix)), None)
        if prefix is not None:
            try:
                return float(tag[len(prefix):])
            except ValueError:
                raise Refusal(f"{label} carries {tag}, whose value is no number of {unit}") from None
    return None


def memory_reservations(labels, tests):
    """The MB each label reserves through a resources:memory tag; labels with none are left out."""
    reservations = {label: reserved(label, tests[label]["tags"], (MEMORY_TAG,), "MB") for label in labels}
    return {label: mb for label, mb in reservations.items() if mb is not None}


def machine_share(label, rule, memory_limit):
    """The share of a leg's machine a test holds while it runs: the larger of the CPUs it reserves
    out of TEST_PARALLELISM and the MB it reserves out of memory_limit, the leg's budget, at most 1,
    the whole machine. An exclusive test holds the whole machine. A test reserves one CPU and its
    size's memory (SIZE_MEMORY_MB) unless a tag reserves another amount (CPU_TAG_PREFIXES,
    MEMORY_TAG). Where .bazelrc names no budget, Bazel's own depends on the machine, and memory
    counts nothing."""
    tags = rule["tags"]
    if EXCLUSIVE_TAG in tags:
        return 1
    cpus = reserved(label, tags, CPU_TAG_PREFIXES, "CPUs")
    share = (1 if cpus is None else cpus) / TEST_PARALLELISM
    if memory_limit:
        memory = reserved(label, tags, (MEMORY_TAG,), "MB")
        share = max(share, (SIZE_MEMORY_MB[rule.get("size") or "medium"] if memory is None else memory) / memory_limit)
    return min(1, share)


def memory_clash(label, part, memory, limit):
    """Whether label's memory reservation and that of a test already in part exceed limit together,
    so Bazel would run the two one after the other on a leg."""
    return (limit is not None and label in memory
            and any(item in memory and memory[item] + memory[label] > limit for item in part))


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
              f"no row in {TIMES} and {'is' if len(missing) == 1 else 'are'} estimated uncached at {estimate:g} s, "
              f"{source}: {', '.join(missing)}", file=sys.stderr)
    return times


def expected_costs(times, tests, reached, fresh, memory_limit):
    """Expected work for packing; `reached=None` means the change's reach is unknown. A test's run
    costs its estimate times the share of the machine it holds (machine_share), or its whole
    estimate where it is tagged external. Returns each test's cost; the serial work, each test that
    may run and holds the whole machine (exclusive, external, or reserving all of a resource), by
    its cost; and the tests that may run, every one but a sure cache hit."""
    event = os.environ.get("GITHUB_EVENT_NAME")
    other, browser = RUN_CHANCE["merge_group" if event == "merge_group" else "window"]
    costs, serial, running = {}, {}, set()
    for label, seconds in times.items():
        tags = tests[label]["tags"]
        share = 1 if EXTERNAL_TAG in tags else machine_share(label, tests[label], memory_limit)
        run_cost = seconds * share
        if fresh or EXTERNAL_TAG in tags or (reached is not None and label in reached):
            cost = run_cost
        elif reached is not None:
            cost = CACHE_SECONDS
        else:
            probability = browser if "browser" in tags and EXCLUSIVE_TAG in tags else other
            cost = probability * run_cost + (1 - probability) * CACHE_SECONDS
        costs[label] = cost
        if fresh or EXTERNAL_TAG in tags or reached is None or label in reached:
            running.add(label)
            if share >= 1:
                serial[label] = cost
    return costs, serial, running


def leg_count(times, most, serial=None, exclusive=None, cold=None, cold_limit=None, memory=None, memory_limit=None):
    """At most `most` legs; give expensive serial work room before packing it, and a leg more where
    the packing would leave two tests whose memory reservations clash on one leg."""
    if not times:
        return 0
    share = max(LEG_SECONDS, max(times.values()))
    count = max(1, min(most, len(times), math.ceil(sum(times.values()) / share)))
    if serial:
        # A third of the ten-minute share is expensive enough to reserve a leg for when possible.
        count = min(most, len(times), max(count, sum(cost >= LEG_SECONDS / 3 for cost in serial.values())))
        while count < min(most, len(times)):
            _, loads = pack(serial, count, serial, exclusive)
            if max(loads) <= max(LEG_SECONDS / 3, max(serial.values())) + 1e-9:
                break
            count += 1
    if cold:
        while count < min(most, len(times)):
            parts, _ = pack(times, count, serial, exclusive, cold, cold_limit)
            if all(len(part) <= 1 or math.fsum(cold[label] for label in part) <= cold_limit for part in parts):
                break
            count += 1
    if memory and memory_limit is not None:
        while count < min(most, len(times)):
            parts, _ = pack(times, count, serial, exclusive, cold, cold_limit, memory, memory_limit)
            if not any(memory_clash(label, part[:index], memory, memory_limit)
                       for part in parts for index, label in enumerate(part)):
                break
            count += 1
    return count


def pack(times, legs, serial=None, exclusive=None, cold=None, cold_limit=None, memory=None, memory_limit=None):
    """LPT packing: exclusive, then other serial, then parallel work. A test whose memory reservation
    clashes with one already on a leg (memory_clash) goes to a leg without such a test where one
    exists."""
    parts, loads, cold_loads = [[] for _ in range(legs)], [0] * legs, [0] * legs
    serial, exclusive, memory = serial or {}, exclusive or set(), memory or {}
    for label in sorted(times, key=lambda label: (not (cold is not None and cold[label] > cold_limit),
                                                   label not in exclusive, label not in serial, -times[label], label)):
        candidates = [leg for leg in range(legs) if cold is None or not parts[leg]
                      or math.fsum([cold[label], *(cold[item] for item in parts[leg])]) <= cold_limit]
        leg = min(candidates, key=lambda leg: (memory_clash(label, parts[leg], memory, memory_limit), loads[leg],
                                               bool(parts[leg]), leg)) if candidates else min(
            range(legs), key=lambda leg: (memory_clash(label, parts[leg], memory, memory_limit), cold_loads[leg],
                                          loads[leg], leg))
        parts[leg].append(label)
        loads[leg] += times[label]
        if cold is not None:
            cold_loads[leg] += cold[label]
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


def cold_budget_seconds(limit, setup, pair):
    """Uncached work whose calculated limit fits the family and GitHub caps."""
    seconds = max(0, (min(limit or MAX_MINUTES, MAX_MINUTES) - setup - LEG_BUILD_MINUTES) * 60 // LEG_WORK_FACTOR)
    if pair:
        if limit is None:
            daily_seconds = max(0, ((MAX_MINUTES - setup - 2 * LEG_BUILD_MINUTES) // 2) * 60 // LEG_WORK_FACTOR)
        else:
            daily_seconds = max(0, (MAX_MINUTES - limit - LEG_BUILD_MINUTES) * 60 // LEG_WORK_FACTOR)
        seconds = min(seconds, daily_seconds)
    return seconds


def select(args):
    if args.route not in ROUTES:
        raise Refusal(f"route {args.route!r} is none of {', '.join(ROUTES)}")
    if args.route == "named" and args.job not in JOBS:
        raise Refusal(f"the named route names job {args.job!r}, which is no job a dispatch can name")
    daily_pair = os.environ.get("CI_DAILY_PAIR", "")
    fresh = os.environ.get("CI_LEG_FRESH", "")
    named_opt_in = os.environ.get("CI_NAMED_OPT_IN", "")
    for name, value in (("CI_DAILY_PAIR", daily_pair), ("CI_LEG_FRESH", fresh), ("CI_NAMED_OPT_IN", named_opt_in)):
        if value not in ("", "true", "false"):
            raise Refusal(f"{name} is {value!r}; want true, false or empty")
    listed = read_property_sets()
    changed, impacted = set(), None
    options_changed = runtime_keys_changed = False
    if args.route == "pull_request":
        if not args.impacted or not args.base:
            raise Refusal(f"the {args.route} route selects the impacted tests: pass --impacted and --base")
        universe = impacted = read_impacted(args.impacted)
        changed = changed_files(args.base)
        widening = sorted(changed & execution_inputs(args.execution))
        runtime_keys_changed = runtime_key_options_changed(args.base, widening)
        if widening and universe is not None:
            print(f"select: the change touches what a run of ci.yaml executes ({', '.join(widening[:10])}"
                  f"{f' and {len(widening) - 10} more' if len(widening) > 10 else ''}), so every test is selected",
                  file=sys.stderr)
            universe = None
        options_changed = ".bazelrc" in changed and bazelrc_options_changed(args.base)
        if universe is not None and options_changed:
            print("select: the change adds, removes or edits an option line of .bazelrc, which can change what "
                  "any test runs, so every test is selected", file=sys.stderr)
            universe = None
        run_under = sorted(changed & RUN_UNDER_FILES)
        if universe is not None and run_under:
            print(f"select: the change touches the program every test runs under ({', '.join(run_under)}), "
                  "so every test is selected", file=sys.stderr)
            universe = None
    else:
        # group (a merge group, the train or the merge bot's push) requests every required
        # test, as full does, and Bazel's test cache answers the ones the change did not touch: root R6.
        universe = None
    tests = population(universe)
    steps = step_tests(universe)
    if args.route == "pull_request":
        # A changed Bazel option, runtime key writer or //... can change every test's cache key.
        # A widened selection over an empty answer for a nonempty change also has unknown reach.
        reached_tests = set(tests) if impacted is None or options_changed or runtime_keys_changed or (not impacted and changed) else (
            set(tests) if universe is not None else set(population(impacted)))
    elif args.impacted:
        impacted = read_impacted(args.impacted)
        reached_tests = set(tests) if impacted is None else set(population(impacted))
    else:
        reached_tests = None
    if args.route == "pull_request" and not tests and changed:
        # Every tracked file is data of a //:tree check (//.github/scripts:check_private_names among
        # them), so a change always reaches a test: an empty answer means bazel-diff saw less than
        # the change, and a green verdict over it would test nothing.
        names = sorted(changed)
        raise Refusal(f"UNKNOWN: the change touches {len(names)} file(s) ({', '.join(names[:10])}"
                      f"{f' and {len(names) - 10} more' if len(names) > 10 else ''}) and the impacted targets in "
                      f"{args.impacted} hold no test, so which tests it reaches is unknown, not none")
    checked_in = read_table()
    table, live = with_live_rows(checked_in, args.times) if args.times else (checked_in, 0)

    chosen = {job: [] for job in JOBS}
    stepped = {job: [] for job in JOBS}
    readers = []
    expected = []
    asked_for = []
    opt_in = named_opt_in == "true"
    pr_left_out = {}
    rules = {**tests, **steps}
    # Each (architecture, set) pair by the tests that ask for it: of every test read, and of the
    # tests the route keeps, with those a pull request leaves to the group, which the group runs.
    asked_all, asked = {}, {}
    # Each test Bazel would run on the machine that runs it, by what keeps it there: of every test
    # read, so a pull request that reaches such a test refuses before the group reads it.
    client = {}
    for label in sorted(rules):
        tags = rules[label]["tags"]
        klass = class_of(tags)
        job = class_job(klass)
        asks = property_set(label, rules[label], klass)
        asked_all.setdefault(asks, []).append(label)
        on_client = [f"the {tag} tag" for tag in CLIENT_TAGS if tag in tags] + (["local = True"] if rules[label]["local"] else [])
        if on_client:
            client[label] = on_client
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
        why = left_out(tags, args.route, args.job, os.environ.get("GITHUB_EVENT_NAME"), opt_in)
        if why == NAMED_OPT_IN_TAG:
            asked_for.append(label)
        if why:
            continue
        asked.setdefault(asks, []).append(label)
        if args.route == "pull_request":
            reason = pull_request_left_out(rules[label])
            if reason:
                pr_left_out[label] = reason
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

    if asked_for:
        print(f"::notice::{args.job}: {len(asked_for)} test{'' if len(asked_for) == 1 else 's'} tagged "
              f"{NAMED_OPT_IN_TAG} {'runs' if len(asked_for) == 1 else 'run'} on a named dispatch only when it sets "
              f"named-opt-in: {', '.join(asked_for)}", file=sys.stderr)
    if client:
        raise Refusal("; ".join(f"{label} sets {' and '.join(reasons)}" for label, reasons in sorted(client.items())[:10])
                      + (f" and {len(client) - 10} more" if len(client) > 10 else "")
                      + ", with which Bazel runs a test on the machine that runs Bazel and never on an executor, so "
                        "a runner would run it on its own host: tag a test that must run alone exclusive-if-local "
                        "with cpu:16 (bazel/remote/README.md), and take the other tags off")
    if pr_left_out:
        print(f"select: the pull_request route leaves out {len(pr_left_out)} reached test(s) that its legs do not "
              f"run (a long or eternal timeout, the external tag, or the listener image), which the merge group or "
              f"the train runs: "
              f"{', '.join(f'{label} ({reason})' for label, reason in sorted(pr_left_out.items()))}", file=sys.stderr)

    # The group route reads all of //..., so there the list is held to every test of //... and
    # every test to the list: an operator serves each pair it lists, and no other.
    held = asked_all if args.route == "group" else asked
    unlisted = sorted((label, asks) for asks, labels in held.items() if asks not in listed for label in labels)
    if unlisted:
        raise Refusal("; ".join(f"{label} asks for {set_text(asks)}, which {PROPERTY_SETS} does not list"
                                for label, asks in unlisted[:10])
                      + (f" and {len(unlisted) - 10} more" if len(unlisted) > 10 else "")
                      + ", so no executor pool of an operator serves it: list the pair, or take the property off "
                        "the test")
    unused = sorted(listed - set(asked_all)) if args.route == "group" else []
    if unused:
        raise Refusal("; ".join(f"{PROPERTY_SETS} lists {set_text(asks)}, which no test of //... asks for"
                                for asks in unused)
                      + ", so an operator would keep a pool that no test uses: take it off the list")

    selected = [label for labels in chosen.values() for label in labels]
    # What the pull request's `build` job builds, over its legs; no other route's run has that job,
    # so its one leg is empty there.
    build = build_legs(build_targets(universe, [*selected, *pr_left_out]) if args.route == "pull_request" else [])
    reach, inherited = data_reach(selected, tests)
    pair = daily_pair == "true"

    out = Path(args.out)
    memory_limit = leg_memory_budget()
    (out / "parts").mkdir(parents=True, exist_ok=True)
    legs, timeouts, ordinary, daily_steps = {}, {}, {}, {}
    for job, (_, most) in JOBS.items():
        limit, setup = limit_minutes(table, job, False)
        pair_limit = limit_minutes(table, job, True)[0] if pair else None
        times = estimates(chosen[job], table, job)
        costs, serial, running = expected_costs(times, tests, reached_tests, pair or fresh == "true", memory_limit)
        image = sorted(label for label in readers if label in times)
        others = {label: cost for label, cost in costs.items() if label not in image}
        other_serial = {label: cost for label, cost in serial.items() if label not in image}
        exclusive = {label for label in other_serial if EXCLUSIVE_TAG in tests[label]["tags"]}
        cold = {label: times[label] for label in others}
        budget = cold_budget_seconds(limit, setup, pair)
        capacity = budget
        # A test that runs alone (exclusive) or is a sure cache hit holds no memory beside another
        # test.
        memory = memory_reservations([label for label in others if label in running and label not in exclusive],
                                     tests)
        count = leg_count(others, most - 1 if image else most, other_serial, exclusive, cold, capacity, memory,
                          memory_limit)
        parts, expected_loads = pack(others, count, other_serial, exclusive, cold, capacity, memory, memory_limit)
        if image:
            # The readers fill one more leg, the job's last, the image leg, alone.
            parts.append(image)
            expected_loads.append(sum(costs[label] for label in image))
        if not parts:
            # A class with no test still takes one leg: GitHub fails a job whose matrix has no row.
            parts, expected_loads = [[]], [0]
        # Limits must still cover a cold cache and the daily run, not just likely work.
        predicted = [math.fsum(times[label] for label in part) for part in parts]
        for number, seconds in enumerate(predicted, start=1):
            if seconds > budget:
                print(f"::warning::{job} leg {number} holds {seconds:g} s of uncached work, above the "
                      f"{budget:g} s conservative budget for its existing time limit", file=sys.stderr)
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
                "expected_test_seconds": expected_loads[number - 1],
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
            # A test's `deadline:` is its own run alone: its leg also builds (LEG_BUILD_MINUTES) and
            # keeps its evidence (LEG_TAIL_MINUTES), so the test step's own limit is at least the
            # deadline and the builds.
            deadlines = [deadline_of(label, tests[label]["tags"]) or 0 for label in part]
            minutes = max([leg_minutes(limit, setup, predicted[number - 1])]
                          + [math.ceil(seconds / 60) + setup + LEG_BUILD_MINUTES + LEG_TAIL_MINUTES
                             for seconds in deadlines if seconds])
            if minutes > MAX_MINUTES:
                print(f"::warning::{job} leg {number} would need {minutes} minutes, above the {MAX_MINUTES} a hosted "
                      f"runner gives a job; it gets {MAX_MINUTES}", file=sys.stderr)
                minutes = MAX_MINUTES
            step = minutes - setup - LEG_TAIL_MINUTES
            # ci-leg.sh's own deadline falls 60 s before the step's limit (its
            # CI_LEG_DEADLINE_MARGIN_SECONDS), so the step needs that minute and at least one more.
            if step < 2:
                raise Refusal(f"{job} leg {number}'s limit of {minutes} minutes leaves its test step {step} after its "
                              f"setup of {setup} and the {LEG_TAIL_MINUTES} minutes after the step "
                              f"(LEG_TAIL_MINUTES), where it needs 2: raise the limit {TIMES} names")
            # On a run that owes the daily pair, its run from nothing follows the evidence step
            # (ci-leg.sh daily), so it gets a limit of its own after the test step's: the pair
            # limit's minutes past the ordinary run's, and at least that run's own estimate, its work
            # twice and its builds, with no setup. The leg's limit is the two, so a cut test step and
            # a cut daily step still leave LEG_TAIL_MINUTES for the upload and the verdict.
            if pair:
                daily = max((pair_limit or 0) - minutes, leg_minutes(None, 0, predicted[number - 1]))
                if minutes + daily > MAX_MINUTES:
                    print(f"::warning::{job} leg {number} would need {minutes + daily} minutes with its daily step, "
                          f"above the {MAX_MINUTES} a hosted runner gives a job; it gets {MAX_MINUTES}", file=sys.stderr)
                    daily = MAX_MINUTES - minutes
                if daily < 2:
                    raise Refusal(f"{job} leg {number} leaves its daily step {daily} minutes after its ordinary run's "
                                  f"{minutes}, within the {MAX_MINUTES} a hosted runner gives a job, where it needs 2: "
                                  f"lower the ordinary limit {TIMES} names")
                daily_steps[f"{job}-{number}"] = daily
                minutes += daily
            timeouts[f"{job}-{number}"] = minutes
            ordinary[f"{job}-{number}"] = step
            # The same limit, for ci-leg.sh's own deadline, which a step in a job container needs:
            # there the runner's signal at the step's limit reaches no process of the step.
            legs[job][str(number)]["step_minutes"] = step
        # Each ci-step test the route keeps runs as a step of one leg of its class, on the fact its
        # tags name: where no leg's part gives that fact already, the leg with the least estimated
        # test work takes it (a class with a test has no empty leg; one with none has its one empty
        # leg, which then sets up for the step alone, ci-leg.sh restores). Such a test is in no
        # part, so a selection with no requires-docker test would otherwise run it nowhere.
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
    (out / "pr-left-out.json").write_text(json.dumps(pr_left_out, indent=2, sort_keys=True) + "\n")
    (out / "build-parts").mkdir(exist_ok=True)
    for number, part in enumerate(build, start=1):
        (out / "build-parts" / f"{number}.txt").write_text("".join(f"{label}\n" for label in part))
    output = os.environ.get("GITHUB_OUTPUT")
    if output:
        numbers = {job: [int(number) for number in legs[job]] for job in JOBS}
        with open(output, "a") as handle:
            handle.write(f"legs={json.dumps(numbers, sort_keys=True, separators=(',', ':'))}\n")
            handle.write(f"timeouts={json.dumps(timeouts, sort_keys=True, separators=(',', ':'))}\n")
            handle.write(f"ordinary-timeouts={json.dumps(ordinary, sort_keys=True, separators=(',', ':'))}\n")
            handle.write(f"daily-timeouts={json.dumps(daily_steps, sort_keys=True, separators=(',', ':'))}\n")
            handle.write(f"build-legs={json.dumps(list(range(1, len(build) + 1)), separators=(',', ':'))}\n")
    for job in JOBS:
        sizes = ", ".join(f"leg {leg}: {len(entry['labels'])}" for leg, entry in legs[job].items())
        print(f"{job}: {len(chosen[job])} tests over {len(legs[job])} leg(s) of at most {JOBS[job][1]} ({sizes})",
              file=sys.stderr)
    source = str(TIMES) if checked_in is not None else f"no {TIMES}"
    if live:
        source += f", with {live} later row(s) of the live test times ({args.times})"
    elif table is None:
        source = f"default estimates (no {TIMES})"
    print(f"partition: packed by expected work using {source}", file=sys.stderr)
    if args.route == "pull_request":
        sizes = ", ".join(f"leg {number}: {len(part)}" for number, part in enumerate(build, start=1))
        print(f"build: {sum(map(len, build))} label(s) over {len(build)} leg(s) of at most {BUILD_MAX_LEGS} ({sizes})",
              file=sys.stderr)


def is_seconds(value):
    return not isinstance(value, bool) and isinstance(value, (int, float))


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
    chooser.add_argument("--times", help="the live test times (live-times.sh fetch), whose later rows replace the "
                                         "checked-in table's")
    chooser.set_defaults(run=select)
    args = parser.parse_args(argv)
    try:
        args.run(args)
    except Refusal as refusal:
        print(f"::error::{refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
