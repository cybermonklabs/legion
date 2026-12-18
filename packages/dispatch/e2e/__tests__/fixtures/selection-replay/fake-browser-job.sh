#!/usr/bin/env bash
# A stand-in for e2e/tools/browser-job.sh, which selection-replay.test.ts puts beside a copy of
# selection-replay.ts in a repository of its own. It writes the files a run of the real one writes
# (bep.json, bazel-exit, reports/, job.log, select-exit, select-cause, selected.txt, universe
# files, build/), deciding what was selected and what executed from the paths the patch edits:
#   e2e/witness/run.ts   every target selected, the witness group executed (and FAKE_WITNESS_EXTRA)
#   e2e/test.ts          every target selected and executed
#   e2e/inbox-threads    every target selected, its group executed
#   packages/envoy/      two real-stack groups selected and executed
#   docs/broken*         the selection fails, as targets.py's UNKNOWN refusal does
#   anything else        nothing selected
# --no-cache, or a run without --reuse-test-results (the real one then runs every target), executes
# every selected target. The fill (no --select) executes every target, copies
# FAKE_POPULATION to build/ for --build, tags each target FAKE_EXTERNAL names `external` in its
# BEP's targetConfigured events, as Bazel tags the alone and bus step targets, and fails each
# target FAKE_FILL_FAILED names; a selecting run executes each of those two kinds whenever it
# selects it, as Bazel does. A target FAKE_REPORT_FAILED names in a run of a packages/envoy/
# change (FAKE_FILL_REPORT_FAILED, in the fill) has no report, and job.log holds job/pod.sh's
# BJ-REPORT-FAILED line for it. A target FAKE_UNRUNNABLE names is left out of every run and named
# in unrunnable.txt, as job/pod.sh leaves out a test that needs the host's Docker. Each run writes
# the BROWSER_JOB_DEADLINE it was given to `deadline`. With FAKE_HANG a selecting run writes its
# parent's process id (the replay's) to `hanging` and waits, and a SIGTERM makes it write
# `terminated` and exit 2, as the real one's trap deletes its Job and exits.
set -euo pipefail
out='' patch='' selecting=0 no_cache=0 reuse=0 build=''
while [ "$#" -gt 0 ]; do
  case $1 in
    --out) out=$2; shift 2 ;;
    --patch) patch=$2; shift 2 ;;
    --build) build=$2; shift 2 ;;
    --select) selecting=1; shift ;;
    --no-cache) no_cache=1; shift ;;
    --reuse-test-results) reuse=1; shift ;;
    --commit | --targets | --cache | --lane | --via) shift 2 ;;
    *) shift ;;
  esac
done
mkdir -p "$out/reports"
printf '%s\n' "${BROWSER_JOB_DEADLINE:-}" > "$out/deadline"
: > "$out/job.log"
p=//packages/dispatch
all="$p:e2e_pull_request_shard_11 $p:e2e_pull_request_shard_12 $p:e2e_pull_request_shard_101"
report='{"config":{},"suites":[{"file":"x.e2e.ts","specs":[{"file":"x.e2e.ts","tests":[{"results":[{"status":"passed","duration":11000}]}]}]}],"stats":{"duration":11000}}'
named() { case " $2 " in *" $1 "*) return 0 ;; *) return 1 ;; esac; }
# result <label> <executed 0|1> <labels whose report merge fails>
result() {
  local status=PASSED
  ! named "$1" "${FAKE_FILL_FAILED:-}" || [ "$selecting" = 1 ] || status=FAILED
  if [ "$2" = 1 ]; then
    printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"%s","executionInfo":{"strategy":"local"}}}\n' "$1" "$status"
    if named "$1" "$3"; then
      echo "BJ-REPORT-FAILED ${1##*:}: merge-reports exited 1" >> "$out/job.log"
    else
      printf '%s' "$report" > "$out/reports/${1##*:}.json"
    fi
  else
    printf '{"id":{"testResult":{"label":"%s"}},"testResult":{"status":"PASSED","executionInfo":{"strategy":"disk cache hit","cachedRemotely":true}}}\n' "$1"
  fi
}
if [ "$selecting" = 0 ]; then
  {
    for label in ${FAKE_EXTERNAL:-}; do
      printf '{"id":{"targetConfigured":{"label":"%s"}},"configured":{"targetKind":"sh_test rule","tag":["browser","external"]}}\n' "$label"
    done
    for label in $all "$p:e2e_full_shard_11"; do
      named "$label" "${FAKE_UNRUNNABLE:-}" || result "$label" 1 "${FAKE_FILL_REPORT_FAILED:-}"
    done
    for label in ${FAKE_FILL_FAILED:-}; do
      printf '{"id":{"testSummary":{"label":"%s"}},"testSummary":{"overallStatus":"FAILED"}}\n' "$label"
    done
  } > "$out/bep.json"
  printf '%s\n' ${FAKE_UNRUNNABLE:-} | sed '/^$/d' > "$out/unrunnable.txt"
  echo 0 > "$out/bazel-exit"
  if [ -n "$build" ]; then
    mkdir -p "$out/build"
    cp "$FAKE_POPULATION" "$out/build/e2e_population.json"
  fi
  exit 0
fi
if [ -n "${FAKE_HANG:-}" ]; then
  trap 'echo TERM > "$out/terminated"; exit 2' TERM
  echo "$PPID" > "$out/hanging.part" && mv "$out/hanging.part" "$out/hanging"
  sleep 120 &
  wait $!
fi
printf '%s\n' $all | sort > "$out/universe-base.txt"
cp "$out/universe-base.txt" "$out/universe.txt"
touches() { grep -q -e "^+++ b/$1" -e "^--- a/$1" "$patch"; }
selected='' executed='' merge_fails=''
if touches packages/dispatch/e2e/witness/run.ts; then
  selected=$all executed="$p:e2e_pull_request_shard_12 ${FAKE_WITNESS_EXTRA:-}"
elif touches packages/dispatch/e2e/test.ts; then
  selected=$all executed=$all
elif touches packages/dispatch/e2e/inbox-threads; then
  selected=$all executed=$p:e2e_pull_request_shard_11
elif touches packages/envoy/; then
  selected="$p:e2e_pull_request_shard_11 $p:e2e_pull_request_shard_12" executed=$selected
  merge_fails=${FAKE_REPORT_FAILED:-}
elif touches docs/broken; then
  echo 1 > "$out/select-exit"
  echo "::error::UNKNOWN: the change touches 1 file(s)" > "$out/select-cause"
  exit 0
fi
[ "$no_cache" = 0 ] && [ "$reuse" = 1 ] || executed=$selected
executed="$executed ${FAKE_EXTERNAL:-} ${FAKE_FILL_FAILED:-}"
echo 0 > "$out/select-exit"
printf '%s\n' $selected | sed '/^$/d' | sort > "$out/selected.txt"
: > "$out/unrunnable.txt"
for label in $selected; do
  if named "$label" "${FAKE_UNRUNNABLE:-}"; then
    echo "$label" >> "$out/unrunnable.txt"
  elif named "$label" "$executed"; then
    result "$label" 1 "$merge_fails"
  else
    result "$label" 0 ''
  fi
done > "$out/bep.json"
[ -z "$selected" ] || echo 0 > "$out/bazel-exit"
