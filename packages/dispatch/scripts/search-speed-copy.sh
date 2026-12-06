#!/usr/bin/env bash
# packages/dispatch/scripts/search-speed-copy.sh
#
# Times one build's search on a restored corpus copy with search-speed.ts: the named script the
# copy run of INFRA-6681 runs for each build it serves on 127.0.0.1 (run_script in
# scripts/search-measure/copy_run_job.py), which sets DISPATCH_TOKEN_FILE to the bearer the build
# takes. It takes the URL the build serves at, the 40-hex commit of that build and one value for
# each of the four filters, so a build's `scripts` entry is
#
#   {"path": "packages/dispatch/scripts/search-speed-copy.sh",
#    "args": ["{url}", "<commit>", "<project>", "<status>", "<author>", "<updated_since>"]}
#
# The filter values are arguments and not environment because run_script gives a named script
# an environment of its own and only the plan's `args`, and a build's `rows` reach only the
# server it boots: an argument is the one way a plan can choose a value, and the run's record
# keeps it beside the numbers it gave. The private query file is not a value a plan chooses. It is
# given at run time in DISPATCH_SEARCH_QUERIES, which search-speed.ts reads.
#
# It first reads the commit the build reports at /healthz, and when that is not COMMIT it stops
# with exit 1 before it sends a search. Then it runs search-speed.ts fifteen times with
# DISPATCH_EXPECTED_COMMIT set to COMMIT: --mode keyword with no count, --mode keyword
# --count none and --mode whole, each with no filter and then with --filter for each of project,
# status, author and updated_since. Each run's lines go to standard output after a line that
# names the run. Once all fifteen have run, it exits 1 if any of them failed, which
# search-speed.ts decides: a send that failed or was degraded, or a tier whose 95th percentile
# missed its target. It exits 2 for arguments or settings it cannot use. It needs bun, curl and jq.
set -euo pipefail

usage="usage: search-speed-copy.sh BASE_URL COMMIT PROJECT STATUS AUTHOR UPDATED_SINCE"
if [ "$#" -ne 6 ]; then
  echo "search-speed-copy.sh: takes 6 arguments, not $#; $usage" >&2
  exit 2
fi
base="${1%/}"
commit="$2"
if ! [[ "$commit" =~ ^[0-9a-f]{40}$ ]]; then
  echo "search-speed-copy.sh: COMMIT must be the build's 40-hex commit, not $commit; $usage" >&2
  exit 2
fi
for value in "$3" "$4" "$5" "$6"; do
  if [ -z "$value" ]; then
    echo "search-speed-copy.sh: every filter value must be non-empty; $usage" >&2
    exit 2
  fi
done
if [ -z "${DISPATCH_SEARCH_QUERIES:-}" ] || [ ! -r "$DISPATCH_SEARCH_QUERIES" ]; then
  echo "search-speed-copy.sh: DISPATCH_SEARCH_QUERIES must name the private query file" >&2
  exit 2
fi
if [ -z "${DISPATCH_TOKEN_FILE:-}" ]; then
  echo "search-speed-copy.sh: DISPATCH_TOKEN_FILE must name the bearer the build takes" >&2
  exit 2
fi
for tool in bun curl jq; do
  if ! command -v "$tool" >/dev/null; then
    echo "search-speed-copy.sh: $tool is not on PATH" >&2
    exit 2
  fi
done

if ! health="$(curl --disable -fsS --max-time 5 "$base/healthz")"; then
  echo "search-speed-copy.sh: GET $base/healthz failed, so nothing was measured" >&2
  exit 1
fi
if ! reported="$(jq -r '.commit' <<<"$health")"; then
  echo "search-speed-copy.sh: $base/healthz answered no JSON object, so nothing was measured" >&2
  exit 1
fi
if [ "$reported" != "$commit" ]; then
  echo "search-speed-copy.sh: $base reports commit $reported, not $commit, so nothing was measured" >&2
  exit 1
fi

export DISPATCH_EXPECTED_COMMIT="$commit"
client="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/search-speed.ts"
# The empty filter is the run with none; every value given is non-empty (checked above).
filters=("" "project=$3" "status=$4" "author=$5" "updated_since=$6")
run=0
failed=()
for mode in keyword keyword-count-none whole; do
  case "$mode" in
    keyword) mode_args=(--mode keyword) ;;
    keyword-count-none) mode_args=(--mode keyword --count none) ;;
    whole) mode_args=(--mode whole) ;;
  esac
  for filter in "${filters[@]}"; do
    args=(--base "$base" "${mode_args[@]}")
    if [ -n "$filter" ]; then args+=(--filter "$filter"); fi
    run=$((run + 1))
    echo "search-speed-copy.sh: run $run of 15: ${args[*]}"
    if ! bun "$client" "${args[@]}"; then failed+=("$run"); fi
  done
done

if [ "${#failed[@]}" -ne 0 ]; then
  echo "search-speed-copy.sh: ${#failed[@]} of 15 runs failed: run ${failed[*]}"
  exit 1
fi
echo "search-speed-copy.sh: all 15 runs exited 0"
