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
#   (*_test.py, test_*.py). It counts when it is in the srcs of a test target, or in the data
#   of an sh_test: the Bun macros of bazel/bun/defs.bzl hold their runner in srcs and the test
#   files in data, and harness_test (bazel/sh/defs.bzl) holds its runner in srcs and the harness
#   in data (a harness of another package in srcs; with a deadline, bazel/sh/deadline.sh is the
#   src, and the runner and the harness are both in data).
#
# The test-file labels come from bazel query with --output=label, one label a line, so nothing of
# that check parses a structured output. A file a filegroup holds does not count: such a file is
# an input of the target, not a test it runs.
#
# It then checks the inner tests of the wrappers (bazel/go/defs.bzl, bazel/sh/defs.bzl): a test
# tagged ci-inner is the work of a public wrapper, which alone is selected and run. Internal
# service tests and runners are manual and reached by the public service wrapper, not selected.
# Each ci-inner test
# - is tagged manual, so no wildcard builds or runs it apart from its wrapper;
# - is in the data of at least one test that is not ci-inner, which runs it;
# - is not tagged daily-compare, which the daily comparison reads off the tests it selects, so it
#   goes on the wrapper;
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
#   that installs (a test whose srcs is the runner of bazel/bun/defs.bzl and that is not tagged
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
# The lock checks run in one python3 program that asks Bazel through bazel/bazel_patterns.py:
# one query for each list of files (rdeps of every file at once, intersected), and one more for
# each file only where a target misses one, to name it.
#
# Last, it holds each Go test that lists its own directory to its package's all_files. A Go test's
# data holds its package's test_files (bazel/go/defs.bzl): every file but the BUILD file and the
# top-level documents, so a test that lists the directory it runs in would see fewer files than the
# package holds and could pass having read less. It reads every Go file git tracks, under testdata
# too, as Go: comments blanked, string literals read for their values, imports read for the names
# of os, io/ioutil, path/filepath and io/fs. A listing is a call of os.ReadDir, ioutil.ReadDir,
# filepath.Walk or filepath.WalkDir of "." or "./" (or of a name the file declares as one), of
# fs.WalkDir or fs.ReadDir of it in os.DirFS of it, or a glob there (filepath.Glob, or fs.Glob in
# os.DirFS of it) whose pattern, as filepath.Match reads it, names the package's BUILD file or one
# of its top-level .md files; "*.go" names neither. A root computed at run time it cannot see. For
# each file with a listing, one query names the go_tests of its package that compile it (their
# srcs hold it, or they depend on the go_library whose srcs do) and reach no //<package>:all_files,
# directly or through a tree; each fails, naming the file, the line and the test. It fails as
# UNKNOWN where git tracks no Go file to read.
#
# Usage: bazel/test-inventory.sh
# BAZEL names the Bazel command to run (default: bazel).
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/.."

bazel=${BAZEL:-bazel}

# One entry a line: a pattern, a space, and the reason no target holds the files it matches.
# The pattern is a bash pattern over the path from the repository root, and its * matches across
# directories. Each entry says why: an entry is a test file that stops running, which only a
# reason a reviewer can read justifies.
EXCLUDED='
docs/research/temporal-evaluation-2026-11/prototype/* a research prototype module whose tests no job runs
docs/research/internet-of-cognition/evidence/*_test.go a research evidence file in no Go module, which no job runs
scripts/nats-census/* a Go module with no test, which no job runs
packages/envoy/internal/dispatch/specgraph/testdata/citations/repo/* the module that the specgraph tests read as testdata, whose files no job runs as tests
packages/envoy-client/test/fixtures/*_test.go Go sources that the envoy-client ci-report tests read as their fixtures, in no Go module
packages/pi-legion/scripts/skill-scenarios/daemon-pane_test.go //packages/pi-legion:bun_test runs these tests through daemon-pane.test.ts: go test -c -overlay compiles this file as packages/daemon/cmd/daemon-pane/main_test.go, then the Bun row runs that real test binary; no standalone Go package lives at this path
.github/scripts/check-fragment-contracts.test.sh no job runs it today: a harness of check-fragment-contracts.sh that a developer runs by hand
.github/scripts/daemon-api-contract-merge-order.test.sh no job runs it today: a merge-order proof that archives the HEAD of the checkout and runs go test -update by hand
docs/research/internet-of-cognition/check.test.sh no job runs it today: the self-test of a research deliverable
packages/envoy/scripts/dev-airlock-lease.test.sh no job runs it today: a live lease-renewal proof of minutes that starts the real stack
scripts/daemon-contract-convert.test.sh no job runs it today: a one-off proof of a branch conversion from a worktree of origin/main
packages/envoy/internal/dispatch/legion/legionbench/*_farm_test.go no job runs it today: the tests of the benchmark farm behind //go:build farm, which r7.sh and r8.sh build with go test -c -tags farm by hand
packages/envoy/internal/bus/kv_stored_keys_capture_test.go no job runs it today: the program behind //go:build capture that writes testdata/stream-info-*.json of the bus tests from a three-member NATS cluster, which a developer runs by hand with go test -tags capture
packages/daemon/docker/omp-plugins/codegraph-text.test.ts the worker image build runs it, in the codegraph-text-check stage of worker.Dockerfile, against the installed @bopstack/pi-codegraph and the CodeGraph CLI of the image, which no Bun target holds: //packages/daemon:worker_image builds that image, and the file is in its data through //packages/daemon:context_tree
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

query() {
  local out
  if ! out=$("$bazel" query --output=label "$1" 2> "$scratch/query.err"); then
    echo "::error::bazel query '$1' failed, so this check cannot say which test files a target holds:" >&2
    cat "$scratch/query.err" >&2
    exit 1
  fi
  # A label of the main repository names the file //package:path, which is package/path.
  { grep '^//' <<< "$out" || true; } | sed -e 's#^//##' -e 's#^:##' -e 's#:#/#' | LC_ALL=C sort -u
}

# package_of PATH: the Bazel package that holds PATH, the nearest directory above it with a
# BUILD.bazel or BUILD file ("" for the root).
package_of() {
  local dir
  dir=$(dirname "$1")
  while [ "$dir" != . ] && [ ! -f "$dir/BUILD.bazel" ] && [ ! -f "$dir/BUILD" ]; do
    dir=$(dirname "$dir")
  done
  [ "$dir" != . ] || dir=
  printf '%s\n' "$dir"
}

# fix_for PATH: what puts a test file that no target holds into one. A Go test file joins its
# package's go_test, which Gazelle writes and names after the directory (<dir>_test). A shell
# harness gets a harness_test of its own in the BUILD.bazel of its directory, named after the file
# with - and . as _ (bazel/sh/defs.bzl); in .github/scripts, in the family file of
# .github/scripts/families that holds its script's targets. A Bun or Python test joins the test
# targets that hold a test file of its kind in its directory, which one more query names; with
# none there, a test target of its package's BUILD.bazel: the nearest directory at or above its
# own with a BUILD.bazel, BUILD or package.json, or its own directory when only the root has one.
fix_for() {
  local path=$1 dir name kind near pkg out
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
    pkg=$(package_of "$near")
    if out=$("$bazel" query --output=label "tests(rdeps(//..., //$pkg:${near#"$pkg/"}, 1))" 2> "$scratch/query.err"); then
      echo "add it to $(grep '^//' <<< "$out" | paste -sd ' ' -), the test targets that hold $near"
      return
    fi
    cat "$scratch/query.err" >&2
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

query 'labels(srcs, kind("^go_test rule$", //...))' > "$scratch/go-held"
query 'labels(srcs, tests(//...)) + labels(data, kind("^sh_test rule$", //...))' > "$scratch/other-held"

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
  echo "::error file=$path::$path is in no Bazel test target: $(fix_for "$path"), or name it in EXCLUDED of bazel/test-inventory.sh with the reason"
done < "$scratch/other-missing"

failed=0
if [ "$missing" -gt 0 ]; then
  count() { grep -cE "$1" "$scratch/go-missing" "$scratch/other-missing" | awk -F: '{ n += $2 } END { print n }'; }
  echo "::error::$missing of $checked test files are in no Bazel test target" \
    "(Go $(wc -l < "$scratch/go-missing"), Bun $(count '\.test\.tsx?$'), shell $(count '\.test\.sh$')," \
    "Python $(count '\.py$')); $excluded_count more are excluded with a reason"
  failed=1
else
  echo "every test file git tracks is in a Bazel test target ($checked files; $excluded_count excluded with a reason)"
fi

# The attributes of a test that its wrapper carries for it (bazel/go/defs.bzl says why).
WRAPPER_ATTRS=tags,target_compatible_with,env,env_inherit,args,data,size,timeout

# Also read service owners and their manual service/runner tests: service_test names its runner in
# test, and timed_service_test names its service in service. Those edges are not data edges.
wrappers_query='let t = tests(//...) in let inners = attr(tags, "\bci-inner\b", $t) + (attr(tags, "\bmanual\b", $t) intersect labels(data, $t)) + labels(test, kind("^service_test rule$", $t)) + labels(service, kind("^timed_service_test rule$", $t)) in $inners + rdeps($t, $inners, 1)'
if ! "$bazel" query --output=streamed_jsonproto --noproto:rule_inputs_and_outputs --noproto:locations \
  "--proto:output_rule_attrs=$WRAPPER_ATTRS,test,service" "$wrappers_query" > "$scratch/wrappers.jsonl" 2> "$scratch/query.err"; then
  echo "::error::bazel query '$wrappers_query' failed, so this check cannot say how the wrappers hold their inner tests:" >&2
  cat "$scratch/query.err" >&2
  exit 1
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
    (if tagged("daily-compare") then
       "\($inner.name) is tagged ci-inner and daily-compare: the daily comparison pairs only the tests it selects, so the tag goes on the test that wraps it\(if ($wrappers | length) > 0 then " (" + ([$wrappers[].name] | join(", ")) + ")" else "" end), never on its inner"
     else empty end),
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

# The lock inputs and bazel-diff's answers for the lock files (the header says each): one problem
# a line on stdout, and a failing exit where there is any.
read -r -d '' GRAPH_INPUTS <<'PY' || true
import json
import os
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, "bazel")
from bazel_patterns import QueryFailed, query  # noqa: E402

BUN_RUNNER = "//bazel/bun:runner.sh"
BUN_TARGETS = f'attr(srcs, "{re.escape(BUN_RUNNER)}", tests(//...))'
INSTALLING = f'{BUN_TARGETS} except attr(tags, "bun-no-install", tests(//...))'
F1 = Path("bazel/testdata/f1")
problems = []
tracked = set(subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines())


def ask(text):
    """The labels bazel query prints for text, or None where it fails, which is a problem."""
    try:
        return query(text)
    except QueryFailed as error:
        problems.append(f"bazel query {text[:200]} fails: {error.reason}")
        return None


def label_of(path):
    """The label of a tracked file: its name under the nearest directory with a BUILD file."""
    parts = path.split("/")
    for cut in range(len(parts) - 1, -1, -1):
        package = "/".join(parts[:cut])
        if cut == 0 or any(Path(package, name).is_file() for name in ("BUILD.bazel", "BUILD")):
            return f"//{package}:{'/'.join(parts[cut:])}"


def held_by(paths, universe, what):
    """Each path is an input of every target of universe: one query asks it of every path at
    once; only where some target misses one does a query a path say which."""
    matched = []
    for path in paths:
        if path in tracked:
            matched.append(path)
        else:
            problems.append(f"{path}: git tracks no such file, so {what} cannot hold it")
    if not matched:
        return
    # Quoted: a file's name may hold a character the query language does not read bare (%).
    every = " intersect ".join(f'rdeps($u, "{label_of(path)}")' for path in matched)
    if ask(f"let u = {universe} in $u except ({every})") in ([], None):
        return
    for path in matched:
        label = label_of(path)
        for target in ask(f'({universe}) except rdeps({universe}, "{label}")') or []:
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


bun = ask(BUN_TARGETS)
if bun == []:
    problems.append(f"no test target runs {BUN_RUNNER}, so no Bun test target exists")
elif bun is not None:
    held_by(workspace_inputs(), INSTALLING, "every Bun test target that installs")
for name in ("go-sum.txt", "module-bazel-lock.txt"):
    f1(name)
for problem in problems:
    print(problem)
sys.exit(1 if problems else 0)
PY
if graph_problems=$(BAZEL="$bazel" PYTHONDONTWRITEBYTECODE=1 python3 -c "$GRAPH_INPUTS" 2>&1); then
  echo "every Bun test target that installs holds the lock inputs, and bazel-diff's answers for the lock files name the tests they expect"
else
  while IFS= read -r problem; do
    echo "::error::$problem"
  done <<< "$graph_problems"
  failed=1
fi

# The Go tests that list their own directory (the header says why): one problem a line on stdout
# and a failing exit where there is any, else the line that counts what it read.
read -r -d '' OWN_DIRECTORY <<'PY' || true
import ast
import re
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, "bazel")
from bazel_patterns import QueryFailed, query  # noqa: E402

# The packages whose calls list a directory, by import path, and the name each has unless renamed.
PACKAGES = {"os": "os", "io/ioutil": "ioutil", "path/filepath": "filepath", "io/fs": "fs"}
# A comment, an interpreted or raw string literal, or a rune literal of Go source.
TOKEN = re.compile(r'//[^\n]*|/\*.*?\*/|"(?:\\.|[^"\\\n])*"|`[^`]*`|\'(?:\\.|[^\'\\\n])*\'', re.S)
# The files of a package that a Go test's data leaves out (bazel/go/defs.bzl, TEST_EXCLUDED).
LEFT_OUT = re.compile(r"BUILD|BUILD\.bazel|[^/]*\.md")


def code_of(source):
    """The Go source with each comment and rune blanked, and each string literal written "." or
    "./" where that is its value, else "\\x01<n>\\x01", the index of its value in the list returned
    with it (None for an interpreted string Python cannot read): so no text in a comment or a
    string reads as a call. Its lines are the source's."""
    values = []

    def plain(match):
        token = match.group(0)
        if token[0] in "/'":
            return re.sub(r"[^\n]", " ", token)
        if token[0] == "`":
            value = token[1:-1]
        else:
            try:
                value = ast.literal_eval(token)
            except (SyntaxError, ValueError):
                value = None
        if value in (".", "./"):
            return f'"{value}"'
        values.append(value)
        return f'"\x01{len(values) - 1}\x01"' + "\n" * token.count("\n")

    return TOKEN.sub(plain, source), values


def go_pattern(pattern):
    """filepath.Match's pattern of one directory's names as a Python regular expression, or None
    for a pattern Match refuses."""
    out, i = [], 0
    while i < len(pattern):
        c = pattern[i]
        if c == "\\" and i + 1 < len(pattern):
            out.append(re.escape(pattern[i + 1]))
            i += 2
            continue
        if c == "[":
            end = pattern.find("]", i + 2)
            if end < 0:
                return None
            body = pattern[i + 1:end]
            out.append("[" + ("^" + body[1:] if body.startswith("^") else body) + "]")
            i = end + 1
            continue
        out.append("[^/]*" if c == "*" else "[^/]" if c == "?" else re.escape(c))
        i += 1
    try:
        return re.compile("".join(out) + r"\Z")
    except re.error:
        return None


def listings_of(source, left_out):
    """The line of each call in the Go source that lists the directory its test runs in: a listing
    of ".", or a glob there whose pattern names one of left_out, the files of the package its data
    leaves out (a pattern it cannot read counts as one that does)."""
    code, values = code_of(source)
    names = {path: {name} for path, name in PACKAGES.items()}
    imports = re.findall(r"\bimport\s*\(([^)]*)\)", code) + re.findall(r'\bimport\s+((?:\w+\s+)?"\x01\d+\x01")', code)
    for block in imports:
        for alias, index in re.findall(r'(?:^|[\s(;])(?:(\w+|\.)\s+)?"\x01(\d+)\x01"', block):
            path = values[int(index)]
            if path in names and alias not in ("", "_", "."):
                names[path].add(alias)
    os_, ioutil, filepath, fs = ("(?:" + "|".join(sorted(names[p])) + ")" for p in PACKAGES)
    # The directory a test runs in, as a call names it: "." or "./", or a name the file declares as
    # one (name := ".", const or var name = "."); a reassignment of a name is a default, not a root.
    bound = re.findall(r'\b(\w+)\s*:=\s*"\.(?:/)?"', code)
    bound += re.findall(r'\b(?:const|var)\s+(\w+)(?:\s+string)?\s*=\s*"\.(?:/)?"', code)
    here = r'(?:"\.(?:/)?"' + "".join(rf"|\b{name}\b" for name in sorted(set(bound))) + ")"
    calls = [
        rf"\b(?:{os_}|{ioutil})\.ReadDir\(\s*{here}\s*[,)]",
        rf"\b{filepath}\.(?:Walk|WalkDir)\(\s*{here}\s*,",
        rf"\b{fs}\.(?:WalkDir|ReadDir)\(\s*{os_}\.DirFS\(\s*{here}\s*\)\s*,\s*{here}\s*[,)]",
    ]
    found = [m.start() for call in calls for m in re.finditer(call, code)]
    glob = rf'\b(?:{filepath}\.Glob\(|{fs}\.Glob\(\s*{os_}\.DirFS\(\s*{here}\s*\)\s*,)\s*"\x01(\d+)\x01"\s*\)'
    for m in re.finditer(glob, code):
        pattern = values[int(m.group(1))]
        if pattern is not None and pattern.startswith("./"):
            pattern = pattern[2:]
        if pattern is not None and "/" in pattern:
            continue
        matcher = go_pattern(pattern) if pattern is not None else None
        if matcher is None or any(matcher.match(name) for name in left_out):
            found.append(m.start())
    return sorted({code.count("\n", 0, start) + 1 for start in found})


def package_of(path):
    """The Bazel package of a tracked file: the nearest directory with a BUILD file."""
    parts = path.split("/")[:-1]
    while parts and not any(Path("/".join(parts), name).is_file() for name in ("BUILD.bazel", "BUILD")):
        parts.pop()
    return "/".join(parts)

# Every Go file git tracks, those under testdata among them: a Bazel package there runs its tests.
tracked = subprocess.run(["git", "ls-files"], capture_output=True, text=True, check=True).stdout.splitlines()
files = [p for p in tracked if p.endswith(".go")]
left_out = {}
for p in tracked:
    directory, _, name = p.rpartition("/")
    if LEFT_OUT.fullmatch(name):
        left_out.setdefault(directory, []).append(name)
problems = []
if not files:
    problems.append("UNKNOWN: git tracks no Go file, so no Go test's listing of its own directory was checked")
listings = {}
for path in files:
    source = Path(path).read_text(errors="replace")
    # Only a file that names one of the calls holds a listing; the rest are not lexed.
    if "ReadDir(" not in source and "Walk" not in source and "Glob(" not in source:
        continue
    lines = listings_of(source, left_out.get(package_of(path), []))
    if lines:
        listings[path] = lines
for path, lines in sorted(listings.items()):
    package = package_of(path)
    label = f"//{package}:{path[len(package) + 1:] if package else path}"
    # The go_tests of the package that compile the file: its srcs hold it, or they depend on the
    # go_library whose srcs do (embed or deps), less those that reach the package's all_files.
    held = rf"[\[ ]{re.escape(label)}[,\]]"
    text = (f'let t = kind("^go_test rule$", //{package}:*) in '
            f'let c = attr(srcs, "{held}", $t) + rdeps($t, attr(srcs, "{held}", kind("^go_library rule$", //{package}:*)), 1) in '
            f'($t intersect $c) except rdeps($t, "//{package}:all_files")')
    try:
        holders = query(text)
    except QueryFailed as error:
        problems.append(f"bazel query {text[:200]} fails: {error.reason}")
        continue
    for test in holders:
        for number in lines:
            problems.append(
                f"{path}:{number}: it lists the directory its Go test runs in, and {test} holds no "
                f"//{package}:all_files. A Go test's data leaves out its package's BUILD file and "
                "top-level documents (bazel/go/defs.bzl, test_files), so the listing reads less than "
                'the package holds: put ":all_files" in its data, or glob a pattern that names '
                'neither, such as "*.go"')
if problems:
    print("\n".join(problems))
    sys.exit(1)
count = sum(len(lines) for lines in listings.values())
print(f"each of the {count} listings of a Go test's own directory, in {len(files)} Go files read, is in "
      "tests that hold their package's all_files")
PY
if listed=$(BAZEL="$bazel" PYTHONDONTWRITEBYTECODE=1 python3 -c "$OWN_DIRECTORY" 2>&1); then
  echo "$listed"
else
  while IFS= read -r problem; do
    echo "::error::$problem"
  done <<< "$listed"
  failed=1
fi
exit "$failed"
