#!/usr/bin/env bash
# graph-checks.sh [--execution FILE]: the one command that checks the Bazel graph and what CI reads
# beside it. On a pull request whose gate decided check, the last step of build leg 1 in
# .github/workflows/ci.yaml runs it, after that leg's build and beside the other legs. The last
# step of test-arm64 leg 1 runs it on group and full routes, plus dispatches naming test-arm64,
# after that leg's tests. On release and other named routes, which admit no arm64 leg, targets runs
# the same command instead. Every admitted route runs it exactly once; refused routes never run it.
# Any other caller (a local pre-push route) runs this same command, with no list of its own.
# It runs four checks, each under its own ceiling and to its end however the others end:
#   the image trigger check  .github/scripts/check-image-trigger-paths.sh, 600 s;
#   the test inventory       bazel/test-inventory.sh, 360 s: every test file in a target, each
#                            wrapper's inner, and the lock inputs of the Bun tests;
#   the graph-input audit    .github/scripts/graph_inputs.py, then the Go name lists
#                            (.github/scripts/go_name_lists.py), 600 s for both; in GitHub
#                            Actions the Go name lists run only on setup-bazel's host go;
#   the planted file modes   .github/scripts/check-planted-modes.sh, 60 s: every file the plant
#                            keeps is stored 100644, read from git's index, which no Bazel test
#                            can read where a remote executor runs it.
# A ceiling is the check's bound, not a measured time: a check that runs past it is stopped and
# fails as incomplete, and the command prints each check's seconds, so a reading of them can tell
# when a bound needs a faster check rather than more time.
#
# The inventory, graph_inputs.py and go_name_lists.py read one answer of `bazel query //...`
# (bazel/bazel_patterns.py's RuleGraph): this command hands each of them the same new file in its
# --rules option, the first of them to read the graph asks Bazel and writes its answer there, and
# the others read it, so one run enumerates the graph once. A check whose query fails writes
# nothing, and the next asks Bazel itself. Run by itself, a check asks Bazel.
#
# --execution FILE is the JSON that `bazel run //tools/bazelci/cmd/ci-executed` printed for this
# checkout, which the targets job wrote before its selection and keeps in the ci-targets artifact
# the legs download; without it the command runs that tool itself. BAZEL names the Bazel command (default: bazel). It exits 1 when any check failed or ran
# past its ceiling, 2 on a usage error.
set -uo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."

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
# check <name> <seconds> <command>...: runs the command under its ceiling and says how it ended.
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

# host_go_ready: in GitHub Actions, whether the go first on PATH is the job's host go, Bazel's Go
# SDK, which only a finished host Go step of setup-bazel makes it, and says why not. A job's host go
# is that SDK and no other go runs: go_build_tags.py drops GOTOOLCHAIN before it runs the go on
# PATH, so after a host Go step that failed, or that a failed step before it skipped, the runner
# image's go would download go.work's toolchain and run that.
host_go_ready() {
  [ "${GITHUB_ACTIONS:-}" = true ] || return 0
  local go
  go=$(type -P go) || go=""
  if [ "${GOTOOLCHAIN:-}" = local ] && [ -n "${GOROOT:-}" ] && [ -n "$go" ] && [ "$go" -ef "$GOROOT/bin/go" ]; then
    return 0
  fi
  echo "::error::graph-checks: the Go name lists run the job's host go, which only a finished host Go step of setup-bazel makes Bazel's Go SDK; that step failed or did not run (its error, or the step that failed before it, is above), so the Go name lists run no other go"
  return 1
}
export -f host_go_ready

export BAZEL=$bazel
check "the image trigger check" 600 .github/scripts/check-image-trigger-paths.sh
check "the test inventory" 360 bazel/test-inventory.sh --rules "$rules"
check "the graph-input audit" 600 bash -c 'python3 .github/scripts/graph_inputs.py --execution "$1" --rules "$2" && host_go_ready && python3 .github/scripts/go_name_lists.py --rules "$2"' graph-input-audit "$execution" "$rules"
check "the planted file modes" 60 .github/scripts/check-planted-modes.sh
exit "$failed"
