#!/usr/bin/env bash
# Every test file git tracks runs in a Bazel test target, or EXCLUDED below names it with the
# reason (I2 of dispatch://INFRA-6699's plan, run by ci.yaml's first job as its decision D15
# says). A test file that no target holds would stop running with no failure, which the
# issue's R2 forbids, so such a file fails this check with its path.
#
# A test file is one of:
# - a Go test file: a *_test.go file outside the directories the go command ignores (a testdata
#   directory, or one whose name starts with a dot or an underscore). It counts when it is in
#   the srcs of a go_test target, which is where Gazelle writes each test file of a Go package.
# - a Bun test file (*.test.ts, *.test.tsx), a shell harness (*.test.sh) or a Python test
#   (*_test.py, test_*.py). It counts when it is in the srcs of a test target, or in the data
#   of an sh_test: the Bun macros of bazel/bun/defs.bzl hold their runner in srcs and the test
#   files in data, and harness_test (bazel/sh/defs.bzl) holds the harness in srcs.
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
.github/ci-gates/*_test.py the gate files of the path filters, which the plan deletes with them (D16): each holds a path list for a job, not a test
docs/research/temporal-evaluation-2026-11/prototype/* a research prototype module whose tests no job runs (plan D7)
docs/research/internet-of-cognition/evidence/*_test.go a research evidence file in no Go module, which no job runs
scripts/nats-census/* a Go module with no test, which no job runs (plan D7)
packages/envoy/internal/dispatch/specgraph/testdata/citations/repo/* the module that the specgraph tests read as testdata, whose files no job runs as tests (plan D7)
packages/envoy-client/test/fixtures/*_test.go Go sources that the envoy-client ci-report tests read as their fixtures, in no Go module
.github/scripts/check-ci-filters.test.sh deleted with the path filters (plan D16): the harness of check-ci-filters.sh, which goes with them
.github/scripts/check-ts-filters.test.sh deleted with the path filters (plan D16): the harness of check-ts-filters.sh, which goes with them
.github/scripts/go-legs.test.sh deleted with the path filters (plan D16): the harness of go_legs.py, whose .github/go-legs.yaml goes with them
.github/scripts/check-fragment-contracts.test.sh no job runs it today: a harness of check-fragment-contracts.sh that a developer runs by hand
.github/scripts/daemon-api-contract-merge-order.test.sh no job runs it today: a merge-order proof that archives the HEAD of the checkout and runs go test -update by hand
docs/research/internet-of-cognition/check.test.sh no job runs it today: the self-test of a research deliverable
packages/envoy/scripts/dev-airlock-lease.test.sh no job runs it today: a live lease-renewal proof of minutes that starts the real stack
scripts/daemon-contract-convert.test.sh no job runs it today: a one-off proof of a branch conversion from a worktree of origin/main
packages/envoy/internal/dispatch/legion/legionbench/*_farm_test.go no job runs it today: the tests of the benchmark farm behind //go:build farm, which r7.sh and r8.sh build with go test -c -tags farm by hand
.github/scripts/ci-bazel-jobs.test.sh a step of the lint job runs it: the inventory harness of the plan (I1, I2), which asks Bazel about the tree it runs in, so it runs beside Bazel, never inside a Bazel test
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
  echo "::error file=$path::$path is in the srcs of no go_test target: run bazel run //:gazelle, or name it in EXCLUDED of bazel/test-inventory.sh with the reason"
done < "$scratch/go-missing"
while IFS= read -r path; do
  echo "::error file=$path::$path is in no Bazel test target: add it to the test target of its package, or name it in EXCLUDED of bazel/test-inventory.sh with the reason"
done < "$scratch/other-missing"

if [ "$missing" -gt 0 ]; then
  count() { grep -cE "$1" "$scratch/go-missing" "$scratch/other-missing" | awk -F: '{ n += $2 } END { print n }'; }
  echo "::error::$missing of $checked test files are in no Bazel test target" \
    "(Go $(wc -l < "$scratch/go-missing"), Bun $(count '\.test\.tsx?$'), shell $(count '\.test\.sh$')," \
    "Python $(count '\.py$')); $excluded_count more are excluded with a reason"
  exit 1
fi
echo "every test file git tracks is in a Bazel test target ($checked files; $excluded_count excluded with a reason)"
