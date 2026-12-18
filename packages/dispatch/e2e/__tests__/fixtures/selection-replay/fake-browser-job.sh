#!/usr/bin/env bash
# A stand-in for e2e/tools/browser-job.sh, which selection-replay.test.ts puts beside a copy of
# selection-replay.ts in a repository of its own. It writes the files a run of the real one writes
# (bep.json, bazel-exit, reports/, select-exit, select-cause, selected.txt, universe files, build/),
# deciding what was selected and what executed from the paths the patch edits:
#   e2e/witness/run.ts   every target selected, the witness group executed (and FAKE_WITNESS_EXTRA)
#   e2e/test.ts          every target selected and executed
#   e2e/inbox-threads    every target selected, its group executed
#   packages/envoy/      two real-stack groups selected and executed
#   docs/broken*         the selection fails, as targets.py's UNKNOWN refusal does
#   anything else        nothing selected
# --no-cache executes every selected target. The fill (no --select) executes every target and
# copies FAKE_POPULATION to build/ for --build.
set -euo pipefail
out='' patch='' selecting=0 no_cache=0 build=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --out) out=$2; shift 2 ;;
    --patch) patch=$2; shift 2 ;;
    --build) build=$2; shift 2 ;;
    --select) selecting=1; shift ;;
    --no-cache) no_cache=1; shift ;;
    --commit | --targets | --cache | --lane | --via) shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$out/reports"
p=//packages/dispatch
all="$p:e2e_pull_request_shard_11 $p:e2e_pull_request_shard_12 $p:e2e_pull_request_shard_101"
report='{"suites":[{"file":"x.e2e.ts","specs":[{"file":"x.e2e.ts","tests":[{"results":[{"status":"passed","duration":11000}]}]}]}]}'
result() {
  if [ "$2" = 1 ]; then
    printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"PASSED","executionInfo":{"strategy":"local"}}}\n' "$1"
    printf '%s' "$report" > "$out/reports/${1##*:}.json"
  else
    printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"PASSED","executionInfo":{"strategy":"disk cache hit","cachedRemotely":true}}}\n' "$1"
  fi
}
if [ "$selecting" = 0 ]; then
  for label in $all "$p:e2e_full_shard_11"; do result "$label" 1; done > "$out/bep.json"
  echo 0 > "$out/bazel-exit"
  if [ -n "$build" ]; then
    mkdir -p "$out/build"
    cp "$FAKE_POPULATION" "$out/build/e2e_population.json"
  fi
  exit 0
fi
printf '%s\n' $all | sort > "$out/universe-base.txt"
cp "$out/universe-base.txt" "$out/universe.txt"
touches() { grep -q -e "^+++ b/$1" -e "^--- a/$1" "$patch"; }
selected='' executed=''
if touches packages/dispatch/e2e/witness/run.ts; then
  selected=$all executed="$p:e2e_pull_request_shard_12 ${FAKE_WITNESS_EXTRA:-}"
elif touches packages/dispatch/e2e/test.ts; then
  selected=$all executed=$all
elif touches packages/dispatch/e2e/inbox-threads; then
  selected=$all executed=$p:e2e_pull_request_shard_11
elif touches packages/envoy/; then
  selected="$p:e2e_pull_request_shard_11 $p:e2e_pull_request_shard_12" executed=$selected
elif touches docs/broken; then
  echo 1 > "$out/select-exit"
  echo "::error::UNKNOWN: the change touches 1 file(s)" > "$out/select-cause"
  exit 0
fi
[ "$no_cache" = 0 ] || executed=$selected
echo 0 > "$out/select-exit"
printf '%s\n' $selected | sed '/^$/d' | sort > "$out/selected.txt"
for label in $selected; do
  case " $executed " in *" $label "*) result "$label" 1 ;; *) result "$label" 0 ;; esac
done > "$out/bep.json"
[ -z "$selected" ] || echo 0 > "$out/bazel-exit"
