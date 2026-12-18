#!/usr/bin/env bash
# Every test file git tracks runs in a Bazel test target, or EXCLUDED below names it with the
# reason. A test file that no target holds would stop running with no failure,
# so such a file fails this check with its path and the target it joins.
#
# A test file is one of:
# - a Go test file: a *_test.go file outside the directories the go command ignores (a testdata
#   directory, or one whose name starts with a dot or an underscore). It counts when it is in
#   the srcs of a go_test target, which is where Gazelle writes each test file of a Go package.
#   A wrapped Go test's files are in the srcs of its inner go_test (bazel/go/defs.bzl), whose
#   public test is an sh_test; the inner is tagged manual, which keeps a target out of a build's
#   or a test's wildcard but not out of a query's, so the query of every go_test reads it.
# - a Bun test file (*.test.ts, *.test.tsx), a shell harness (*.test.sh) or a Python test
#   (*_test.py, test_*.py). It counts when a test target runs it, which the target says in one of
#   these ways:
#   - the file is in the srcs of the test: its program (deadline_test with no deadline);
#   - a word of the test's args names a file in its data, by the file's path from the root or as
#     $(rootpath), $(rlocationpath), $(location) or $(execpath) of its label: harness_test and
#     tool_harness_test pass their runner the harness's path (bazel/sh/defs.bzl,
#     bazel/tools/defs.bzl), deadline_test with a deadline passes deadline.sh the $(rootpath) of
#     the program it runs and then that program's args, and a service_test passes the runner of its
#     inner test its own args;
#   - a Python test is the module <directory>/<module>.py of its data that the args of
#     //bazel/sh:python-unittest.sh name, its directory and then its modules;
#   - a Bun test file is in the data of a Bun test run, below the directory the run starts in: a
#     test whose args give //bazel/bun:runner.sh the pinned Bun, its manifest, that directory and
#     the option --junit, which bazel/bun/defs.bzl's bun_test passes and its bun_script_test does
#     not; bun test runs each test file below its directory that its copy holds.
#   Any other file a test holds in its data does not count, since the test reads it but runs no
#   test in it: the lanes of packages/dispatch hold every file of the package, a shell harness among
#   them, which bun test never runs. Nor does a file a filegroup holds.
#
# One bazel query reads every rule of the main repository, a manual test too, with the attributes
# all the checks below read (READ_GRAPH says which), and the checks read its answer: no check asks
# Bazel about a single test, and none asks for the tests' dependencies, whose external repositories
# Bazel would fetch and load first.
#
# It then checks the inner tests of the wrappers (bazel/go/defs.bzl, bazel/sh/defs.bzl): a test
# tagged ci-inner is the work of a public wrapper, which alone is selected and run. Internal
# service tests and runners are manual and reached by the public service wrapper, not selected.
# Each ci-inner test
# - is tagged manual, so no wildcard builds or runs it apart from its wrapper;
# - is in the data of at least one test that is not ci-inner, which runs it;
# - sets none of WRAPPER_ATTRS that a test holding it in its data does not: Bazel applies each
#   only to the test it runs, or keys the run by it, and that test is the wrapper. A tag but
#   ci-inner and manual, a list's or a dict's entry, and a size or timeout set at all, on the inner
#   alone, each fail naming the inner, the attribute and the wrapper.
# A test tagged manual that a test holds in its data is a wrapper's inner too, and must be tagged
# ci-inner: the legs select every test not tagged ci-inner and run it by its label
# (--target_pattern_file), which manual does not stop, so an inner tagged manual alone would run
# apart from its wrapper as well as in it. It fails naming the inner and the tests that hold it.
# The query also reads service and test links to distinguish those intermediates from manual tests
# leaked through data, and reads the service's environment for a timed service wrapper. The test a
# service_test names in `test`, and the service a timed_service_test names in `service`, must be
# tagged ci-service-inner, as bazel/go/defs.bzl and bazel/sh/defs.bzl tag them: the legs select
# every test but ci-inner and ci-service-inner ones, so one without it would run alone, without the
# environment and servers its wrapper gives it. Each such test fails naming it and its wrapper.
#
# Then it checks what the graph must hold for bazel-diff, which picks each run's tests, to reach a
# Bun or Go test when a lock file it reads but names in no rule of its own changes:
# - lock inputs: bun.lock, the root package.json, each workspace's package.json, each file:
#   tarball a manifest installs and each file under patches/ are inputs of every Bun test target
#   that installs (a test bazel/bun/defs.bzl's macros make, which carries the tag bun-runner
#   whatever runs first, the runner, deadline.sh or with-tools.sh, and that is not tagged
#   bun-no-install, the tag of install = False, which runs with no node_modules and reads none of
#   them);
# - bazel-diff's own answers for the lock files: bazel/testdata/f1/go-sum.txt (an empty line after
#   packages/daemon/go.sum's last) and module-bazel-lock.txt (the same after MODULE.bazel.lock's)
#   are bazel-diff's answers for those scratch changes, as bazel/affected.sh printed them from the
#   commit each names. Each starts with "# changed: <path>", the file the change edits, which git
#   must still track, and each "# expect: <label>" line is a test the answer must name: the tests
#   that read that file at the commit it was captured at. Every other line is a label the tool
#   printed. The expectation is the capture's, not the head's: a test added later is in no answer
#   captured before it, and the fixture is evidence of the tool's answer, which a change to these
#   files captures again.
# The pins, bazel-diff's answer for go.work's go line, REPO.bazel's ignored directories and the
# tree aggregates are the graph-input audit's (.github/scripts/graph_inputs.py); the one command
# .github/scripts/graph-checks.sh runs both, this one under its 360 s ceiling.
# The lock checks read the same answer: each rule's direct inputs and outputs, which READ_GRAPH
# walks back from each lock file. Only the main repository's rules are in the answer, so a path
# through another repository's target does not count: a test that holds a lock file only that way
# fails, and no test that misses one passes.
#
# Usage: bazel/test-inventory.sh [--rules FILE]
# BAZEL names the Bazel command to run (default: bazel). --rules FILE names the file graph-checks.sh
# shares among its checks: the answer of the one query where an earlier check wrote it, else where
# this check writes its own (bazel_patterns.RuleGraph.load). Without it the check asks Bazel.
set -euo pipefail

rules=""
case "$#:${1:-}" in
  0:) ;;
  2:--rules) case $2 in /*) rules=$2 ;; *) rules=$PWD/$2 ;; esac ;;
  *) echo "usage: bazel/test-inventory.sh [--rules FILE]" >&2; exit 2 ;;
esac

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bazel=${BAZEL:-bazel}

# One entry a line: a pattern, a space, and the reason no target runs the files it matches, as the
# header says a target names a file it runs. The pattern is a bash pattern over the path from the
# repository root, and its * matches across directories. Each entry says why: an entry is a test
# file that runs nowhere, or that another test file runs where the graph cannot show it, which only
# a reason a reviewer can read justifies.
EXCLUDED='
docs/research/temporal-evaluation-2026-11/prototype/* a research prototype module whose tests no job runs
docs/research/internet-of-cognition/evidence/*_test.go a research evidence file in no Go module, which no job runs
scripts/nats-census/* a Go module with no test, which no job runs
packages/envoy/internal/dispatch/specgraph/testdata/citations/repo/* the module that the specgraph tests read as testdata, whose files no job runs as tests
bazel/testdata/coverage-list-native/* the fixture tree that coverage-list.test.sh copies into its scratch checkout for its native case, whose files no job runs as tests
packages/envoy-client/test/fixtures/*_test.go Go sources that the envoy-client ci-report tests read as their fixtures, in no Go module
packages/pi-legion/scripts/skill-scenarios/daemon-pane_test.go //packages/pi-legion:bun_test runs these tests through daemon-pane.test.ts: go test -c -overlay compiles this file as packages/daemon/cmd/daemon-pane/main_test.go, then the Bun row runs that real test binary; no standalone Go package lives at this path
.github/scripts/dispatch-browser-reading-leg-exits.test.sh //.github/scripts:dispatch_browser_reading_rows_test runs it: the harness of that target, dispatch-browser-reading-rows.test.sh, ends by running it with bash from the data of the target
.github/scripts/dispatch-browser-shard-suite.test.sh //.github/scripts:dispatch_browser_shard_record_test runs it: the harness of that target, dispatch-browser-shard-record.test.sh, ends by running it with bash from the data of the target
packages/daemon/docker/omp-plugins/codegraph-text.test.ts //packages/daemon:codegraph_text_test runs it: the command of that target, docker/omp-plugins/codegraph-text-test.sh, runs bun test on it from the data of the target
.github/scripts/check-fragment-contracts.test.sh no job runs it today: a harness of check-fragment-contracts.sh that a developer runs by hand
.github/scripts/daemon-api-contract-merge-order.test.sh no job runs it today: a merge-order proof that archives the HEAD of the checkout and runs go test -update by hand
docs/research/internet-of-cognition/check.test.sh no job runs it today: the self-test of a research deliverable
packages/envoy/scripts/dev-airlock-lease.test.sh no job runs it today: a live lease-renewal proof of minutes that starts the real stack
scripts/daemon-contract-convert.test.sh no job runs it today: a one-off proof of a branch conversion from a worktree of origin/main
packages/envoy/internal/dispatch/legion/legionbench/*_farm_test.go no job runs it today: the tests of the benchmark farm behind //go:build farm, which r7.sh and r8.sh build with go test -c -tags farm by hand
packages/envoy/internal/bus/kv_stored_keys_capture_test.go no job runs it today: the program behind //go:build capture that writes testdata/stream-info-*.json of the bus tests from a three-member NATS cluster, which a developer runs by hand with go test -tags capture
packages/contracts/glob_graph_test.py no job runs it today: a check of the contracts BUILD globs that loads the real BUILD.bazel in a Bazel workspace of its own, which a developer runs by hand with python3 on a machine with Bazel
'

# The patterns of EXCLUDED, read once: reading the here-string again for each of the ten thousand
# test files took 9.6 s on a runner, where the loops below now take 0.7 s.
excluded_patterns=()
while read -r pattern _; do
  [ -n "$pattern" ] || continue
  excluded_patterns+=("$pattern")
done <<< "$EXCLUDED"

excluded() {
  local pattern
  for pattern in "${excluded_patterns[@]}"; do
    # shellcheck disable=SC2053 # the right-hand side is a pattern on purpose
    [[ $1 == $pattern ]] && return 0
  done
  return 1
}

# fix_for PATH: what puts a test file that no target runs into one. A Go test file joins its
# package's go_test, which Gazelle writes and names after the directory (<dir>_test). A shell
# harness gets a harness_test of its own in the BUILD.bazel of its directory, named after the file
# with - and . as _ (bazel/sh/defs.bzl); in .github/scripts, in the family file of
# .github/scripts/families that holds its script's targets. A Bun or Python test joins the test
# targets that hold a test file of its kind in its directory, which the query's answer names; with
# none there, a test target of its package's BUILD.bazel: the nearest directory at or above its
# own with a BUILD.bazel, BUILD or package.json, or its own directory when only the root has one.
fix_for() {
  local path=$1 dir name kind near pkg
  dir=$(dirname "$path")
  case $path in
    *_test.go)
      echo "run bazel run //:gazelle from the repository root, which writes it into //$dir:$(basename "$dir")_test"
      return ;;
    *.test.sh)
      [ "$dir" != . ] || dir=
      name=$(basename "$path" .sh)
      name=${name//[-.]/_}
      if [ "$dir" = .github/scripts ]; then
        echo "add a harness_test named $name for it to the family file of .github/scripts/families that holds its script's targets (//$dir:$name)"
      else
        echo "add a harness_test named $name for it to ${dir:+$dir/}BUILD.bazel (//$dir:$name)"
      fi
      return ;;
    *.test.ts | *.test.tsx) kind='[.]test[.]tsx?$' ;;
    *) kind='(^|/)(test_[^/]*|[^/]*_test)[.]py$' ;;
  esac
  near=$(awk -v d="$dir" -v k="$kind" '{ p = $0; if (!sub(/\/[^\/]*$/, "", p)) p = "."; if (p == d && $0 ~ k) { print; exit } }' "$scratch/other-held")
  if [ -n "$near" ]; then
    echo "add it to $(awk -F '\t' -v p="$near" '$1 == p { print $2 }' "$scratch/readers" | LC_ALL=C sort -u | paste -sd ' ' -), the test targets that hold $near"
    return
  fi
  pkg=$dir
  while [ "$pkg" != . ] && [ ! -f "$pkg/BUILD.bazel" ] && [ ! -f "$pkg/BUILD" ] && [ ! -f "$pkg/package.json" ]; do
    pkg=$(dirname "$pkg")
  done
  [ "$pkg" != . ] || pkg=$dir
  [ "$pkg" != . ] || pkg=
  echo "add it to a test target in ${pkg:+$pkg/}BUILD.bazel"
}

scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT

tracked=$(git ls-files)
go_tests=$(grep -E '(^|/)[^/]*_test\.go$' <<< "$tracked" | grep -Ev '(^|/)(testdata|[._][^/]*)/' || true)
other_tests=$(grep -E '(\.test\.(ts|tsx|sh)|_test\.py)$|(^|/)test_[^/]*\.py$' <<< "$tracked" || true)

excluded_count=0
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    printf '%s\n' "$path"
  fi
done <<< "$go_tests" > "$scratch/go"
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    printf '%s\n' "$path"
  fi
done <<< "$other_tests" > "$scratch/other"

# The attributes of a test that its wrapper carries for it (bazel/go/defs.bzl says why).
WRAPPER_ATTRS=tags,target_compatible_with,env,env_inherit,args,data,size,timeout

# READ_GRAPH <scratch> [<rules file>]: reads the one query (the header says why one): every rule of
# the main repository (bazel_patterns.RuleGraph.load, from the rules file where graph-checks.sh's
# run already holds the answer, or from Bazel), a manual test too, since manual keeps a target out
# of a build's or a test's wildcard but not out of a query's, with the attributes
# RuleGraph.ATTRIBUTES names, WRAPPER_ATTRS among them. It writes, into <scratch>:
# - go-held: the path of each file in the srcs of a go_test;
# - holders: "<path>\t<test>" for each file a test runs, as the header says a test names it;
# - readers: "<path>\t<test>" for each inventoried file and every test that directly depends on it;
# - wrappers.jsonl: the lines of the rules the check of the wrappers reads, each as Bazel printed
#   it: the inners, each test tagged ci-inner, each test tagged manual that a test holds in its
#   data, and each test or service a service wrapper names; and each direct dependent of an inner
#   in the tests' transitive closure, as rdeps(tests(//...), inners, 1) reads it;
# - graph-problems: the problems of the lock checks (the header says each), one a line.
# A value is every value its attribute can take: the query flattens a select(), so a list holds the
# values of every branch, as a query's labels() reads them, and is matched as a query's attr()
# matches it (bazel_patterns.RuleGraph says what a scalar holds).
read -r -d '' READ_GRAPH <<'PY' || true
import json
import os
import re
import shlex
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, "bazel")
from bazel_patterns import QueryFailed, RuleGraph, path_of  # noqa: E402

scratch = Path(sys.argv[1])
BUN_RUNNER = "//bazel/bun:runner.sh"
# Every test target bazel/bun/defs.bzl's macros make carries this tag, whatever runs first: the
# runner, deadline.sh before it, or with-tools.sh.
BUN_TAG = "bun-runner"
# The pinned Bun, the first of the runner's args (bazel/bun/defs.bzl), and the test files bun test
# runs.
BUN = "@bun//:bun"
BUN_TEST_FILE = re.compile(r"\.test\.tsx?$")
PYTHON_UNITTEST = "//bazel/sh:python-unittest.sh"
# A label in a test's args, which Bazel expands to its file's path before it splits the args.
EXPANSION = re.compile(r"\$\((?:rootpath|rlocationpath|location|execpath)s? ([^)\s]+)\)")
F1 = Path("bazel/testdata/f1")

try:
    graph = RuleGraph.load(sys.argv[2] if len(sys.argv) > 2 else None)
except QueryFailed as error:
    print(f"::error::bazel query {RuleGraph.QUERY} failed, so this check cannot say which test files a target runs, "
          "how the wrappers hold their inner tests or what the Bun tests read:", file=sys.stderr)
    print(error.stderr or error.reason, file=sys.stderr)
    sys.exit(1)
tests = graph.tests()


def label_in(package, text):
    """The label text names, written in package's BUILD file: //<package>:<name>, or another
    repository's label as written."""
    if text.startswith(("@//", "@@//")):
        text = text.lstrip("@")
    if text.startswith("@"):
        return text
    if text.startswith("//"):
        target, colon, name = text[2:].partition(":")
        return f"//{target}:{name if colon else target.rsplit('/', 1)[-1]}"
    return f"//{package}:{text.removeprefix(':')}"


def words(name):
    """The words of a test's args as its program receives them: each arg split as a Bourne shell
    splits it, as Bazel does, with each $(rootpath <label>) and its kin as $(<the label in full>)."""
    package = name[2:].partition(":")[0]
    split = []
    for arg in graph.values(name, "args"):
        arg = EXPANSION.sub(lambda match: f"$({label_in(package, match.group(1))})", arg)
        try:
            split.extend(shlex.split(arg))
        except ValueError:
            split.extend(arg.split())
    return split


holders, held_labels = set(), {}


def hold(label, name):
    path = path_of(label)
    if path is not None:
        holders.add((path, name))
        held_labels[label] = path


for name in tests:
    for label in graph.values(name, "srcs"):
        hold(label, name)
go_held = {path for path, name in holders if graph.rules[name].kind == "go_test"}
for name in tests:
    data = {path_of(label): label for label in graph.values(name, "data") if path_of(label) is not None}
    argv = words(name)
    # Each program the test runs, with the words it receives: its src with them all, and each
    # program a word names (the one deadline.sh runs) with the words after it.
    calls = [(label, argv) for label in graph.values(name, "srcs")]
    for at, word in enumerate(argv):
        if word.startswith("$(") and word.endswith(")"):
            hold(word[2:-1], name)
            calls.append((word[2:-1], argv[at + 1:]))
        elif word in data:
            hold(data[word], name)
    for program, given in calls:
        if program == PYTHON_UNITTEST and given:
            for module in given[1:]:
                path = os.path.normpath(f"{given[0]}/{module.replace('.', '/')}.py")
                if path in data:
                    hold(data[path], name)
        elif program == BUN and len(given) > 1 and "--junit" in given[2:(given + ["--"]).index("--", 2)]:
            below = "" if given[1] in ("", ".") else given[1].rstrip("/") + "/"
            for path, label in data.items():
                if BUN_TEST_FILE.search(path) and path.startswith(below):
                    hold(label, name)
(scratch / "go-held").write_text("".join(f"{path}\n" for path in sorted(go_held)))
(scratch / "holders").write_text("".join(f"{path}\t{name}\n" for path, name in sorted(holders)))
test_names = set(tests)
readers = {(path, name) for label, path in held_labels.items()
           for name in graph.dependents.get(label, ()) if name in test_names}
(scratch / "readers").write_text("".join(f"{path}\t{name}\n" for path, name in sorted(readers)))

in_data = {label for name in tests for label in graph.values(name, "data")}
inners = {name for name in tests
          if graph.listed(name, "tags", r"\bci-inner\b") or (graph.listed(name, "tags", r"\bmanual\b") and name in in_data)}
for name in tests:
    if graph.rules[name].kind == "service_test":
        inners.update(graph.values(name, "test"))
    elif graph.rules[name].kind == "timed_service_test":
        inners.update(graph.values(name, "service"))
test_closure = graph.deps(tests)
wrapper_rules = inners | {name for inner in inners for name in graph.dependents.get(inner, ()) if name in test_closure}
with open(scratch / "wrappers.jsonl", "w") as wrappers:
    for name in graph.rules:
        if name in wrapper_rules:
            wrappers.write(graph.rules[name].line + "\n")

problems = []
tracked = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, 0, -1):
        package = "/".join(parts[:cut])
        if any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"
    return f"//:{path}"


def held_by(paths, universe, what):
    """Each path is an input of every target of universe."""
    for path in paths:
        if path not in tracked:
            problems.append(f"{path}: git tracks no such file, so {what} cannot hold it")
            continue
        label = label_of(path)
        for target in sorted(set(universe) - graph.reaching(label)):
            problems.append(f"{target}: {label} is no input of it, and {what} must hold it")


def workspace_inputs():
    root = json.loads(Path("package.json").read_text())
    inputs = ["bun.lock", "package.json"]
    for workspace in root.get("workspaces") or []:
        manifest = f"{workspace}/package.json"
        inputs.append(manifest)
        data = json.loads(Path(manifest).read_text()) if Path(manifest).is_file() else {}
        for field in ("dependencies", "devDependencies", "optionalDependencies"):
            for spec in (data.get(field) or {}).values():
                if isinstance(spec, str) and spec.startswith("file:"):
                    inputs.append(os.path.normpath(f"{workspace}/{spec[len('file:'):]}"))
    return inputs + sorted(path for path in tracked if path.startswith("patches/"))


def f1(name):
    """bazel-diff's answer in F1/<name> names each test its expect lines list."""
    path = F1 / name
    if not path.is_file():
        problems.append(f"{path}: no such fixture (bazel-diff's answer for a scratch change)")
        return
    lines = path.read_text().splitlines()
    changed = next((line.split(":", 1)[1].strip() for line in lines if line.startswith("# changed:")), None)
    if not changed:
        problems.append(f"{path}: no '# changed: <path>' line says which file its change edits")
        return
    if changed not in tracked:
        problems.append(f"{path}: its change edits {changed}, which git tracks no more: capture it again over a file that is")
    expected = {line.split(":", 1)[1].strip() for line in lines if line.startswith("# expect:")}
    answered = {line.strip() for line in lines if line.strip() and not line.startswith("#")}
    if not expected:
        problems.append(f"{path}: no '# expect: <label>' line names a test the change to {changed} must reach, which tests nothing")
    for target in sorted(expected - answered):
        problems.append(f"{path}: bazel-diff's answer for the change to {changed} does not name {target}")


# A Bun test target carries the tag bazel/bun/defs.bzl's macros give it, whatever runs first (the
# runner, deadline.sh before it, or with-tools.sh); it installs unless tagged bun-no-install.
bun = [name for name in tests if graph.listed(name, "tags", rf"\b{BUN_TAG}\b")]
if not bun:
    problems.append(f"no test target carries the tag {BUN_TAG}, which bazel/bun/defs.bzl gives each that runs "
                    f"{BUN_RUNNER}, so no Bun test target exists")
else:
    for name in bun:
        if graph.rules[name].kind in ("service_test", "timed_service_test"):
            problems.append(f"{name}: a {graph.rules[name].kind} carries the tag {BUN_TAG}, which belongs on "
                            f"the inner test that runs {BUN_RUNNER}, not on the service test that starts its servers")
    installing = [name for name in bun if not graph.listed(name, "tags", "bun-no-install")]
    held_by(workspace_inputs(), installing, "every Bun test target that installs")
for name in ("go-sum.txt", "module-bazel-lock.txt"):
    f1(name)
(scratch / "graph-problems").write_text("".join(f"{problem}\n" for problem in problems))
PY

BAZEL=$bazel PYTHONDONTWRITEBYTECODE=1 python3 -c "$READ_GRAPH" "$scratch" ${rules:+"$rules"} || exit 1
cut -f 1 "$scratch/holders" | LC_ALL=C sort -u > "$scratch/other-held"

LC_ALL=C sort -u -o "$scratch/go" "$scratch/go"
LC_ALL=C sort -u -o "$scratch/other" "$scratch/other"
LC_ALL=C comm -23 "$scratch/go" "$scratch/go-held" > "$scratch/go-missing"
LC_ALL=C comm -23 "$scratch/other" "$scratch/other-held" > "$scratch/other-missing"

checked=$(cat "$scratch/go" "$scratch/other" | wc -l)
missing=$(cat "$scratch/go-missing" "$scratch/other-missing" | wc -l)

while IFS= read -r path; do
  echo "::error file=$path::$path is in the srcs of no go_test target: $(fix_for "$path"), or name it in EXCLUDED of bazel/test-inventory.sh with the reason"
done < "$scratch/go-missing"
while IFS= read -r path; do
  echo "::error file=$path::$path is run by no Bazel test target: $(fix_for "$path"), or name it in EXCLUDED of bazel/test-inventory.sh with the reason"
done < "$scratch/other-missing"

failed=0
if [ "$missing" -gt 0 ]; then
  count() { grep -cE "$1" "$scratch/go-missing" "$scratch/other-missing" | awk -F: '{ n += $2 } END { print n }'; }
  echo "::error::$missing of $checked test files are run by no Bazel test target" \
    "(Go $(wc -l < "$scratch/go-missing"), Bun $(count '\.test\.tsx?$'), shell $(count '\.test\.sh$')," \
    "Python $(count '\.py$')); $excluded_count more are excluded with a reason"
  failed=1
else
  echo "every test file git tracks is run by a Bazel test target ($checked files; $excluded_count excluded with a reason)"
fi

# Each rule as its name, class and attributes; then one line for each problem of a ci-inner test,
# and one for each manual test held in data outside its service wrapper.
# shellcheck disable=SC2016 # a jq program, whose $ are jq's
wrapper_problems='
def tagged($tag): (.attrs.tags.values // []) | any(.[]; . == $tag);
[inputs | select(.type == "RULE") | .rule | {
  name, class: .ruleClass,
  attrs: ([.attribute[]? | {key: .name, value: {
    set: (.explicitlySpecified // false),
    values: (if .stringListValue then .stringListValue
             elif .stringDictValue then [.stringDictValue[] | "\(.key)=\(.value)"]
             elif .stringValue then [.stringValue]
             else [] end)
  }}] | from_entries)
}] as $rules
| [$rules[] | select(.class == "timed_service_test") | .attrs.service.values[]?] as $service_internals
| [$rules[] | select(.class == "service_test") | .attrs.test.values[]?] as $run_internals
| [$rules[] | select(.name as $n | (($service_internals + $run_internals) | index($n)) == null)
            | select(tagged("ci-inner") | not)] as $outer
| ($rules[] | select(tagged("manual") and (tagged("ci-inner") | not)) | . as $held
   | [$rules[] | select((.attrs.data.values // []) | any(.[]; . == $held.name))
      | select((.class == "timed_service_test" and
                ((.attrs.service.values // []) | index($held.name) != null)) | not)] as $holders
   | select($holders | length > 0)
   | "\($held.name) is tagged manual but not ci-inner, and \([$holders[].name] | join(", ")) holds it in its data: the legs select every test not tagged ci-inner and run it by its label, which manual does not stop, so it runs apart from that test too; tag it ci-inner as well"),
  ($rules[] | select(.class == "service_test") | . as $wrapper | (.attrs.test.values // [])[] as $run
   | [$rules[] | select(.name == $run)][0] as $runner
   | select($runner != null and ($runner | tagged("ci-service-inner") | not))
   | "\($run) is the test of the service wrapper \($wrapper.name) but is not tagged ci-service-inner: the legs select every test not tagged ci-inner or ci-service-inner and run it by its label, so it would run without the environment and servers \($wrapper.name) gives it; tag it ci-service-inner and manual"),
  ($rules[] | select(.class == "timed_service_test") | . as $wrapper | (.attrs.service.values // [])[] as $svc
   | [$rules[] | select(.name == $svc)][0] as $service
   | select($service != null and ($service | tagged("ci-service-inner") | not))
   | "\($svc) is the service of the timed service wrapper \($wrapper.name) but is not tagged ci-service-inner: the legs select every test not tagged ci-inner or ci-service-inner and run it by its label, so it would run outside the deadline \($wrapper.name) gives it; tag it ci-service-inner and manual"),
  ($rules[] | select(tagged("ci-inner")) | . as $inner
  | [$outer[] | select((.attrs.data.values // []) | any(.[]; . == $inner.name))] as $wrappers
  | (if tagged("manual") then empty else
       "\($inner.name) is tagged ci-inner but not manual: tag it manual too, so that no wildcard builds or runs it apart from its wrapper"
     end),
    (if ($wrappers | length) > 0 then empty else
       "\($inner.name) is tagged ci-inner, and no test that is not ci-inner holds it in its data, so nothing runs it: put it in the data of the test that wraps it, or drop the tag"
     end),
    ($wrappers[] as $wrapper
     | ($attrs | split(","))[] as $attr
     | ($inner.attrs[$attr] // {set: false, values: []}) as $i
     | select($i.set)
     | (if $wrapper.class == "timed_service_test" and ($attr == "env" or $attr == "env_inherit") then
          ([$rules[] | select(.name as $n | ($wrapper.attrs.service.values // []) | index($n) != null)][0].attrs[$attr] // {set: false, values: []})
        else ($wrapper.attrs[$attr] // {set: false, values: []}) end) as $w
     | (if $attr == "size" or $attr == "timeout" then (if $w.set then [] else $i.values end)
        else [$i.values[]
              | select($attr != "tags" or (. != "ci-inner" and . != "manual"))
              | select(. as $v | $w.values | any(.[]; . == $v) | not)]
        end) as $missing
     | select($missing | length > 0)
     | "\($inner.name) sets \($attr) \($missing | join(" ")) and its wrapper \($wrapper.name) does not: Bazel selects and runs the wrapper, never the inner, so the wrapper carries all of the test; put it on \($wrapper.name)"))
'
jq -rn --arg attrs "$WRAPPER_ATTRS" "$wrapper_problems" < "$scratch/wrappers.jsonl" > "$scratch/wrapper-problems"
inners=$(jq -n '[inputs | select(.type == "RULE") | .rule | select(any(.attribute[]? | select(.name == "tags") | .stringListValue[]?; . == "ci-inner"))] | length' < "$scratch/wrappers.jsonl")
problems=$(wc -l < "$scratch/wrapper-problems")

while IFS= read -r problem; do
  echo "::error::$problem"
done < "$scratch/wrapper-problems"
if [ "$problems" -gt 0 ]; then
  echo "::error::$problems problems with the $inners inner tests of wrappers (tag ci-inner)"
  failed=1
else
  echo "each of the $inners inner tests of wrappers (tag ci-inner) is manual, run by a test that holds it in its data, and sets nothing that test does not"
fi

# The lock inputs and bazel-diff's answers for the lock files (the header says each), which
# READ_GRAPH wrote one problem a line.
if [ -s "$scratch/graph-problems" ]; then
  while IFS= read -r problem; do
    echo "::error::$problem"
  done < "$scratch/graph-problems"
  failed=1
else
  echo "every Bun test target that installs holds the lock inputs, and bazel-diff's answers for the lock files name the tests they expect"
fi
exit "$failed"
