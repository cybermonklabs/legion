#!/usr/bin/env bash
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.." || exit 1

bazel=${BAZEL:-bazel}
execution=""
case "${1:-}" in
  --execution)
    [ $# -eq 2 ] || { echo "usage: graph-checks.sh [--execution FILE]" >&2; exit 2; }
    execution=$2 ;;
  "") ;;
  *) echo "usage: graph-checks.sh [--execution FILE]" >&2; exit 2 ;;
esac
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
rules=$scratch/rules.jsonl
if [ -z "$execution" ]; then
  execution=$scratch/ci-executed.json
  if ! "$bazel" run //tools/bazelci/cmd/ci-executed -- --workspace "$PWD" > "$execution"; then
    echo "::error::bazel run //tools/bazelci/cmd/ci-executed failed, so the graph-input audit has no list of what CI executes" >&2
    exit 1
  fi
fi

failed=0
check() {
  local name=$1 seconds=$2 start=$SECONDS status=0
  shift 2
  timeout --kill-after=10s "$seconds" "$@" || status=$?
  local took=$((SECONDS - start))
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "::error::$name ran past its $seconds s ceiling and was stopped after $took s, so it is incomplete, not passed"
    failed=1
  elif [ "$status" -ne 0 ]; then
    echo "::error::$name failed (exit $status) after $took s"
    failed=1
  else
    echo "graph-checks: $name passed in $took s (ceiling $seconds s)"
  fi
}

export BAZEL=$bazel
check "the image trigger check" 600 .github/scripts/check-image-trigger-paths.sh
check "the test inventory" 360 bazel/test-inventory.sh --rules "$rules"
check "the graph-input audit" 600 bash -c 'python3 .github/scripts/graph_inputs.py --execution "$1" --rules "$2" && python3 .github/scripts/go_name_lists.py --rules "$2"' graph-input-audit "$execution" "$rules"
check "the stamped binaries" 300 python3 .github/scripts/stamped_binaries.py --rules "$rules"
check "the deadline timeouts" 360 python3 .github/scripts/deadline_timeouts.py --rules "$rules"
check "the planted file modes" 60 .github/scripts/check-planted-modes.sh
check "the failed-target graph query" 120 .github/scripts/ci-leg.test.sh --failed-targets-graph
check "the remote configuration" 120 bash -c 'out=$("$BAZEL" test --config=remote //bazel/remote:all_files 2>&1); status=$?; [ "$status" -eq 4 ] && exit 0; printf "%s\n" "$out" >&2; echo "::error::bazel test --config=remote exited $status where a run that takes every option of the remote lines and finds no test exits 4: its ERROR line above names what it refused" >&2; exit 1'
exit "$failed"
