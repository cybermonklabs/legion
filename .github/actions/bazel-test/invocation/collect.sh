#!/usr/bin/env bash
# Collect one invocation that run.sh ran, passed or failed, into the two directories of its own
# artifact pair, with bazel-cache bundle (tools/bazelci/cmd/bazel-cache/bundle.go):
# $RUNNER_TEMP/bazel-invocations/<NNNN>/results/ci-<NNNN> and .../cache/ci-<NNNN>, where NNNN is
# the invocation's ordinal among the job's collected invocations. Before the job's first one it
# also collects the collector's own build, which setup-bazel ran first into
# $RUNNER_TEMP/bazel-invocations/helper, as helpers-0000 in the same pair, and marks that build
# collected once its bundle succeeds. The pair's token, <LEGION_BAZEL_RUNNER>-<NNNN>, is the
# manifest's job, and the two artifacts the action uploads, bazel-results-<token>-<attempt> and
# bazel-cache-<token>-<attempt>, are the names .github/workflows/cache-upload.yaml pairs.
#
# .github/actions/bazel-test/daily runs this on the helper's directory itself at the job's end, so
# a job none of whose steps collected an invocation still collects the collector's build: there it
# makes a pair of its own that holds helpers-0000 alone, and where an earlier step has collected
# it, the script collects nothing and makes no pair.
#
# usage: collect.sh <dir> <command>
#   <dir> holds the invocation's bep.json and execution-log.binpb.zst, as run.sh left them, or is
#   the helper's directory;
#   <command> is the Bazel command it ran (build, test or run).
#
# Env: LEGION_BAZEL_DISK_CACHE is the disk cache setup-bazel configured (empty in audit mode).
# Of it, bundle copies only the entries of the spawns the compact log shows executed and the blobs
# they name: the disk cache setup-bazel restored also holds entries of
# earlier runs. A directory with no bep.json holds no invocation (the step that runs it was
# skipped, or stopped before Bazel started), and nothing is collected; anything else that cannot
# be collected fails.
set -euo pipefail
if [ "$#" -ne 2 ]; then
  echo "::error::usage: collect.sh <dir> <command>" >&2
  exit 2
fi
dir=$1 command=$2
if [ ! -f "$dir/bep.json" ]; then
  echo "bazel-test: $dir holds no bep.json, so Bazel ran no invocation there to collect"
  exit 0
fi
root="$RUNNER_TEMP/bazel-invocations"
helper="$root/helper"
helper_alone=
if [ "$dir" -ef "$helper" ]; then
  if [ -e "$helper/collected" ]; then
    echo "bazel-test: an earlier collect step of the job collected the collector's build in $dir"
    exit 0
  fi
  helper_alone=true
fi
if [ -z "${LEGION_BAZEL_RUNNER:-}" ]; then
  echo "::error::bazel-test: LEGION_BAZEL_RUNNER is empty: set Bazel up with .github/actions/setup-bazel's job and check-run-id before collecting an invocation" >&2
  exit 1
fi
collector="$RUNNER_TEMP/bazel-ci-bin/bazel-cache"
if [ ! -x "$collector" ]; then
  echo "::error::bazel-test: no collector was built ($collector), so the invocation in $dir is not collected" >&2
  exit 1
fi
case "$RUNNER_ARCH" in
  X64) architecture=x64 ;;
  ARM64) architecture=arm64 ;;
  *)
    echo "::error::bazel-test: the runner's architecture $RUNNER_ARCH is neither X64 nor ARM64" >&2
    exit 1
    ;;
esac
mkdir -p "$root"
# A pair a failed collection left behind keeps its number, so a later one takes the next.
pairs=$(find "$root" -mindepth 1 -maxdepth 1 -type d -name '[0-9][0-9][0-9][0-9]' | wc -l)
pair=$(printf '%04d' "$pairs")
token="$LEGION_BAZEL_RUNNER-$pair"

# bundle <dir> <invocation> <command>: one invocation of the pair.
bundle() {
  "$collector" bundle \
    --bep "$1/bep.json" --exec-log "$1/execution-log.binpb.zst" \
    --disk-cache "${LEGION_BAZEL_DISK_CACHE?setup-bazel must name the disk cache}" \
    --results "$root/$pair/results/$2" --cache "$root/$pair/cache/$2" \
    --job "$token" --invocation "$2" --architecture "$architecture" --command "$3"
}

helper_pending=
if [ -f "$helper/bep.json" ] && [ ! -e "$helper/collected" ]; then
  bundle "$helper" helpers-0000 build
  helper_pending=true
fi
[ -n "$helper_alone" ] || bundle "$dir" "ci-$pair" "$command"
[ -z "$helper_pending" ] || : > "$helper/collected"
{
  echo "token=$token"
  echo "results=$root/$pair/results"
  echo "cache=$root/$pair/cache"
} >> "$GITHUB_OUTPUT"
