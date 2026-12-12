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
#   in data (a harness of another package in srcs).
#
# The labels come from bazel query with --output=label, one label a line, so nothing here parses
# a structured output. A file a filegroup holds does not count: such a file is an input of the
# target, not a test it runs.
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
packages/envoy/alerts/check/*_test.go //packages/envoy/alerts:test_rules runs the four named expression checks in their isolated PromQL parser module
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
packages/envoy/internal/intake/held/*_proof_test.go no job runs it today: the tests behind //go:build intake_memory_proof, which reach the tagged proof bridge and fill a 2,500 MiB held bucket or measure refresh throughput on a three-server cluster, run by hand in a Job of the builds namespace with go test -tags intake_memory_proof
packages/envoy/internal/intake/processor/memory_proof_test.go no job runs it today: the processor memory proof behind //go:build intake_memory_proof, which fills two 2,500 MiB held buckets, run by hand in a Job of the builds namespace with go test -tags intake_memory_proof
packages/envoy/internal/intake/processor/memory_proof_mapping_test.go no job runs it today: the mapping helpers of the processor memory proof behind //go:build intake_memory_proof, which hold no test of their own
packages/envoy/internal/intake/harness/*_test.go no job runs it today: the native intake proofs behind //go:build intake_harness && unix, which start the real receiver, processor, Dispatch and a three-server NATS cluster, run by the native harness runner in a Job of the builds namespace with go test -tags intake_harness
packages/daemon/internal/daemon/intake_native_reader_test.go no job runs it today: the daemon side of the native readers proof behind //go:build intake_harness && unix, which the native readers proof stage compiles and runs in a Job of the builds namespace with go test -tags intake_harness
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

if [ "$missing" -gt 0 ]; then
  count() { grep -cE "$1" "$scratch/go-missing" "$scratch/other-missing" | awk -F: '{ n += $2 } END { print n }'; }
  echo "::error::$missing of $checked test files are in no Bazel test target" \
    "(Go $(wc -l < "$scratch/go-missing"), Bun $(count '\.test\.tsx?$'), shell $(count '\.test\.sh$')," \
    "Python $(count '\.py$')); $excluded_count more are excluded with a reason"
  exit 1
fi
echo "every test file git tracks is in a Bazel test target ($checked files; $excluded_count excluded with a reason)"
