#!/usr/bin/env bash
# Every test file git tracks runs in a Bazel test target, or EXCLUDED below names it with the
# reason (the lint job's step "Check image triggers cover every image input, then every test file
# is in a Bazel test target", .github/workflows/ci-job-lint.yaml, runs this). A test file that no
# target holds would stop running with no failure, so such a file fails this check with its path
# and the target it joins.
#
# A test file is one of:
# - a Go test file: a *_test.go file outside the directories the go command ignores (a testdata
#   directory, or one whose name starts with a dot or an underscore). It counts when it is in
#   the srcs of a go_test target, which is where Gazelle writes each test file of a Go package.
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
# tagged ci-inner is the work of a wrapper, its public test, which alone is selected and run. So
# each ci-inner test
# - is tagged manual, so no wildcard builds or runs it apart from its wrapper;
# - is in the data of at least one test that is not ci-inner, which runs it;
# - is not tagged daily-compare, which the daily comparison reads off the tests it selects, so it
#   goes on the wrapper;
# - sets none of WRAPPER_ATTRS that a test holding it in its data does not: Bazel applies each
#   only to the test it runs, or keys the run by it, and that test is the wrapper. A tag but
#   ci-inner and manual, a list's or a dict's entry, and a size or timeout set at all, on the inner
#   alone, each fail naming the inner, the attribute and the wrapper.
# Those read the attributes of the ci-inner tests and of the tests that hold them, from one
# bazel query with --output=streamed_jsonproto, through jq.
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
.github/scripts/ci-bazel-jobs.test.sh a step of the lint job runs it: the inventory harness, which asks Bazel about the tree it runs in, so it runs beside Bazel, never inside a Bazel test
'

excluded() {
  local path=$1 pattern reason
  while read -r pattern reason; do
    [ -n "$pattern" ] || continue
    # shellcheck disable=SC2053 # the right-hand side is a pattern on purpose
    [[ $path == $pattern ]] && return 0
  done <<< "$EXCLUDED"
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
  grep '^//' <<< "$out" | sed -e 's#^//##' -e 's#^:##' -e 's#:#/#' | LC_ALL=C sort -u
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
# with - and . as _ (bazel/sh/defs.bzl). A Bun or Python test joins the test targets that hold a
# test file of its kind in its directory, which one more query names; with none there, a test
# target of its package's BUILD.bazel: the nearest directory at or above its own with a
# BUILD.bazel, BUILD or package.json, or its own directory when only the root has one.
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
      echo "add a harness_test named $name for it to ${dir:+$dir/}BUILD.bazel (//$dir:$name)"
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

: > "$scratch/go"
: > "$scratch/other"
excluded_count=0
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    echo "$path" >> "$scratch/go"
  fi
done <<< "$go_tests"
while IFS= read -r path; do
  [ -n "$path" ] || continue
  if excluded "$path"; then
    excluded_count=$((excluded_count + 1))
  else
    echo "$path" >> "$scratch/other"
  fi
done <<< "$other_tests"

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

# The ci-inner tests, and each test that holds one directly.
wrappers_query='let inners = attr(tags, "\bci-inner\b", tests(//...)) in $inners + rdeps(tests(//...), $inners, 1)'
if ! "$bazel" query --output=streamed_jsonproto --noproto:rule_inputs_and_outputs --noproto:locations \
  "--proto:output_rule_attrs=$WRAPPER_ATTRS" "$wrappers_query" > "$scratch/wrappers.jsonl" 2> "$scratch/query.err"; then
  echo "::error::bazel query '$wrappers_query' failed, so this check cannot say how the wrappers hold their inner tests:" >&2
  cat "$scratch/query.err" >&2
  exit 1
fi

# Each rule as its name and, for each attribute, whether its BUILD file or macro set it and its
# values as strings (a dict's as key=value); then one line for each problem of a ci-inner test.
# shellcheck disable=SC2016 # a jq program, whose $ are jq's
wrapper_problems='
def tagged($tag): (.attrs.tags.values // []) | any(.[]; . == $tag);
[inputs | select(.type == "RULE") | .rule | {
  name,
  attrs: ([.attribute[]? | {key: .name, value: {
    set: (.explicitlySpecified // false),
    values: (if .stringListValue then .stringListValue
             elif .stringDictValue then [.stringDictValue[] | "\(.key)=\(.value)"]
             elif .stringValue then [.stringValue]
             else [] end)
  }}] | from_entries)
}] as $rules
| [$rules[] | select(tagged("ci-inner") | not)] as $outer
| $rules[] | select(tagged("ci-inner")) | . as $inner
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
   | ($wrapper.attrs[$attr] // {set: false, values: []}) as $w
   | (if $attr == "size" or $attr == "timeout" then (if $w.set then [] else $i.values end)
      else [$i.values[]
            | select($attr != "tags" or (. != "ci-inner" and . != "manual"))
            | select(. as $v | $w.values | any(.[]; . == $v) | not)]
      end) as $missing
   | select($missing | length > 0)
   | "\($inner.name) sets \($attr) \($missing | join(" ")) and its wrapper \($wrapper.name) does not: Bazel selects and runs the wrapper, never the inner, so the wrapper carries all of the test; put it on \($wrapper.name)")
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
exit "$failed"
