#!/usr/bin/env bash
# leg-evidence.sh <job> <leg> <ordinary|fresh>: keeps one Bazel run of a test leg's evidence beside
# that run's build event file, before a later run of the leg can overwrite bazel-testlogs. The legs
# of ci.yaml's test jobs (.github/scripts/ci-leg.sh) write a run's BEP to
# $RUNNER_TEMP/leg/<run>/bep.json with --nobuild_event_json_file_path_conversion, so each file the
# BEP names is a file:// path even when the remote cache served the result, and with
# --nozip_undeclared_test_outputs, so each target's test.outputs is a directory. The evidence step
# after the ordinary run calls this with `ordinary`; on a run that owes the daily pair the daily step
# calls it with `fresh` for its run from nothing. Into $RUNNER_TEMP/leg/<run>/ it writes:
#   cache-hits.txt      for the fresh run alone: each way a cache served it, a line each;
#   test-results.jsonl  one line per testResult event: its BEP id, its native status and where the
#                       result came from (`executed`, `reused-local` for cachedLocally,
#                       `reused-remote` for executionInfo.cachedRemotely);
#   testlogs/<package>/<target>/
#                       the directory of each test.log the BEP names, copied whole with links
#                       dereferenced: test.log, test.xml, test.outputs/ and, for a retried test,
#                       test_attempts/. The directory is found from the test.log URI, so the path
#                       holds whatever configuration the run chose. A path with no testlogs
#                       directory in it, or one that is gone (a remote hit Bazel did not download),
#                       is named on stderr and not copied;
#   go-test-events/     the test2json events of each Go test result this run executed (not one
#                       a cache served), as the bazel-test action's step "Keep each Go test
#                       target's test2json events" wrote them: one file per result,
#                       bazel-<job>-<leg>-<package, / as ->-<target>-<run>-<shard>-<attempt>.jsonl
#                       (the job in the unit's place, as each test job is one unit), converted
#                       from the result's own test.log with the Go SDK's test2json -t -p <its
#                       import path> (the binary whose path ci-leg.sh prepare wrote to
#                       $RUNNER_TEMP/leg/test2json, //bazel/go:test2json), with no Time, and the
#                       package's Elapsed the result's BEP attempt
#                       duration; and bazel/<job>-<leg>/executed.jsonl, one {id, events} line per
#                       file, its BEP id and its name. A Go test is a label of
#                       $RUNNER_TEMP/leg/go-tests, which ci-leg.sh prepare wrote from the graph:
#                       each go_test of the part, and each wrapper whose data holds a ci-inner
#                       go_test, whose test.log is that inner's output (bazel/go/defs.bzl,
#                       .github/scripts/go_name_lists.py's rule). A package in no Go module of
#                       the checkout is left out, as the action left it out.
#   go-test-events/bazel/<job>-<leg>/bep.json and go-targets.txt
#                       the rest of the run's Go ledger, where the run has one (the ledger form
#                       below wrote it) and left a BEP: bep.json, a copy of the BEP, and
#                       go-targets.txt, the labels of leg/go-tests the BEP configured (executed or
#                       reused); with no leg/go-tests it says so and writes no go-targets.txt.
# leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>: the run's Go ledger before Bazel
# starts, which tools/bazelci/cmd/ci-test-results reads from the run's
# go-test-events/: bazel/invocations.jsonl names the one invocation, `{"name": "<job>-<leg>"}`, and
# bazel/<job>-<leg>/ holds targets.txt, a copy of the labels file (the labels the run requests),
# and an empty executed.jsonl, so a missing or cut BEP never reads as a run with nothing in it.
# This is the evidence copy the bazel-test action made beside its BEP, for one BEP and one
# directory. A BEP line that is not JSON (a run cut off while writing its last event) is skipped,
# so the events before it are still kept; the leg's verdict reads the BEP itself and calls such a
# file incomplete. A run that left no BEP has nothing to keep: the script exits 0 and the leg's
# verdict names the missing file. With no leg/go-tests it says so and converts nothing. An executed
# Go result whose test.log is not on the runner, one with no attempt duration, no executable
# test2json named by leg/test2json, or a conversion that fails exits 1, as the action's step did;
# it runs no go command. The rest of the Go ledger is kept on
# every exit after the usage is checked, and a failure to keep it exits 1. A usage it does not know
# exits 2.
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-command.sh
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh"

usage='usage: leg-evidence.sh <job> <leg> <ordinary|fresh>'
ledger_usage='usage: leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>'
temp="${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
if [ "${1:-}" = ledger ]; then
  if [ "$#" -ne 5 ] || { [ "$4" != ordinary ] && [ "$4" != fresh ]; }; then
    printf '%s' "$ledger_usage" | ci_log_command error || exit "$?"
    exit 2
  fi
  events="$temp/leg/$4/go-test-events/bazel"
  mkdir -p "$events/$2-$3"
  jq -nc --arg name "$2-$3" '{name: $name}' > "$events/invocations.jsonl"
  cp -- "$5" "$events/$2-$3/targets.txt"
  : > "$events/$2-$3/executed.jsonl"
  exit 0
fi
if [ "$#" -ne 3 ]; then
  printf '%s' "$usage" | ci_log_command error || exit "$?"
  exit 2
fi
job=$1 leg=$2 run=$3
case "$run" in
  ordinary | fresh) ;;
  *)
    printf '%s' "$usage" | ci_log_command error || exit "$?"
    exit 2
    ;;
esac
out="$temp/leg/$run"
bep="$out/bep.json"
gotests=$temp/leg/go-tests
test2json_record=$temp/leg/test2json

# The rest of the run's Go ledger (the header says what): 0 where it is kept or the run has no
# ledger or no BEP, 1, naming the reason, where it cannot be written. A run has a ledger where the
# ledger form wrote its targets.txt: the evidence form makes the same directory for an executed
# result's index (executed.jsonl), which is no ledger.
keep_ledger() {
  local ledger="$out/go-test-events/bazel/$job-$leg" configured
  if [ ! -f "$ledger/targets.txt" ] || [ ! -f "$bep" ]; then
    return 0
  fi
  if ! cp -- "$bep" "$ledger/bep.json"; then
    printf "leg-evidence.sh: %s leg %s: copying the %s run's BEP into %s failed" "$job" "$leg" "$run" "$ledger" |
      ci_log_command error || return "$?"
    return 1
  fi
  if [ ! -f "$gotests" ]; then
    echo "leg-evidence.sh: $job leg $leg: no $gotests (ci-leg.sh prepare writes it), so the $run run's Go ledger holds no go-targets.txt" >&2
    return 0
  fi
  if ! configured=$(jq -R -r --rawfile listed "$gotests" '
    ($listed | split("\n") | map(select(length > 0))) as $go |
    fromjson? | select(.id.targetConfigured) | .id.targetConfigured["label"] | ltrimstr("@@") |
    select(. as $label | any($go[]; . == $label))' "$bep"); then
    printf "leg-evidence.sh: %s leg %s: reading the %s run's BEP %s for its Go targets failed" "$job" "$leg" "$run" "$bep" |
      ci_log_command error || return "$?"
    return 1
  fi
  if ! { [ -z "$configured" ] || LC_ALL=C sort -u <<<"$configured"; } > "$ledger/go-targets.txt"; then
    printf 'leg-evidence.sh: %s leg %s: writing %s/go-targets.txt failed' "$job" "$leg" "$ledger" |
      ci_log_command error || return "$?"
    return 1
  fi
  echo "leg-evidence.sh: $job leg $leg: the $run run's Go ledger names $(wc -l < "$ledger/go-targets.txt") Go target(s) in $ledger"
}
# Every exit from here keeps the rest of the Go ledger, a failed evidence step's too, and exits 1
# where the evidence passed and the ledger could not be kept.
finish() {
  local status=$?
  trap - EXIT
  keep_ledger || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
trap finish EXIT

# A BEP with no build metrics gets a line too, so an unreadable run never reads as one from nothing.
cache_hits() {
  local metrics
  if [ ! -s "$bep" ]; then
    echo "the run from nothing left no BEP at $bep"
    return 0
  fi
  metrics=$(jq -R -c 'fromjson? | select(.id.buildMetrics != null) | .buildMetrics' "$bep")
  if [ -z "$metrics" ]; then
    echo "the run from nothing left no build metrics in $bep"
    return 0
  fi
  jq -r 'if (.actionSummary | type) != "object" then "the run from nothing left no action summary in its build metrics"
    else .actionSummary
      | ((.runnerCount // [])[] | select((.name // "") | test("cache hit")) | select(((.count // 0) | tonumber) > 0)
          | "\(.count) action(s) from a \(.name)"),
        (((.actionCacheStatistics.hits // 0) | tonumber) as $hits | select($hits > 0)
          | "\($hits) hit(s) in the action cache of its output base")
    end' <<< "$metrics"
}
if [ "$run" = fresh ]; then
  mkdir -p "$out"
  cache_hits > "$out/cache-hits.txt"
fi

if [ ! -f "$bep" ]; then
  echo "leg-evidence.sh: $job leg $leg: the $run run left no $bep, so there is no evidence to keep"
  exit 0
fi

jq -R -c 'fromjson? | select(.id.testResult) |
  {id: .id.testResult, status: .testResult.status,
   execution: (if .testResult.cachedLocally then "reused-local"
               elif .testResult.executionInfo.cachedRemotely then "reused-remote"
               else "executed" end)}' "$bep" > "$out/test-results.jsonl"

logs=$(jq -R -r 'fromjson? | select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$bep")
copied=0
while IFS= read -r uri; do
  [ -n "$uri" ] || continue
  log=${uri#file://}
  dir=$(dirname -- "$log")
  if [ "$log" = "$uri" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run test.log $uri is no file:// path; not copied" >&2
    continue
  fi
  case "$dir" in
    */testlogs/*) ;;
    *)
      echo "leg-evidence.sh: $job leg $leg: $run test.log $uri is under no testlogs directory; not copied" >&2
      continue
      ;;
  esac
  if [ ! -d "$dir" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run test.log directory $dir is not on this runner; not copied" >&2
    continue
  fi
  relative=${dir#*/testlogs/}
  mkdir -p "$out/testlogs/$relative"
  cp -RL -- "$dir/." "$out/testlogs/$relative/"
  copied=$((copied + 1))
done <<< "$logs"

events=0
if [ ! -f "$gotests" ]; then
  echo "leg-evidence.sh: $job leg $leg: no $gotests (ci-leg.sh prepare writes it), so no $run Go test result is converted to test2json events" >&2
else
  # Each executed result of a listed Go test: label, run, shard, attempt, test.log URI, its BEP
  # id and its attempt's seconds, one tab-separated line each.
  results=$(jq -R -j --rawfile listed "$gotests" '
    ($listed | split("\n") | map(select(length > 0))) as $go |
    fromjson? | select(.id.testResult) |
    select(.id.testResult.label as $label | any($go[]; . == $label)) |
    select((.testResult.cachedLocally // false) == false and
           (.testResult.executionInfo.cachedRemotely // false) == false) |
    .id.testResult as $id |
    .testResult as $res |
    ($res.testActionOutput[]? | select(.name == "test.log")) as $log |
    (if $res.testAttemptDurationMillis != null then
       $res.testAttemptDurationMillis | tonumber / 1000
     elif ($res.testAttemptDuration // "" | test("^[0-9]+(\\.[0-9]+)?s$")) then
       $res.testAttemptDuration | rtrimstr("s") | tonumber
     else
       null
     end) as $elapsed |
    if $elapsed == null then
      "error", "\u0000",
      "leg-evidence.sh: executed result \($id.label) (\($id.run // 1)/\($id.shard // 0)/\($id.attempt // 1)) has no testAttemptDurationMillis or testAttemptDuration",
      "\u0000", ("" | halt_error(1))
    else
      "result", "\u0000",
      ([$id.label, ($id.run // 1), ($id.shard // 0), ($id.attempt // 1), $log.uri, ($id | tojson), $elapsed] | @tsv),
      "\u0000"
    end
  ' "$bep" |
    while IFS= read -r -d '' kind && IFS= read -r -d '' value; do
      if [ "$kind" = result ]; then
        printf '%s\n' "$value"
      else
        printf '%s' "$value" | ci_log_command error || exit "$?"
        exit 1
      fi
    done)
  root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
  while IFS=$'\t' read -r label bazel_run shard attempt uri id elapsed; do
    [ -n "$label" ] || continue
    target=${label#"${label%%//*}"}
    target=${target#//}
    package=${target%%:*}
    name=${target#*:}
    module=$package
    while [ -n "$module" ] && [ ! -f "$root/$module/go.mod" ]; do
      case "$module" in
        */*) module=${module%/*} ;;
        *) module= ;;
      esac
    done
    [ -n "$module" ] || continue
    log=${uri#file://}
    if [ "$log" = "$uri" ] || [ ! -f "$log" ]; then
      printf 'leg-evidence.sh: %s leg %s: executed result %s (%s/%s/%s) has no test.log on this runner at %s' "$job" "$leg" "$label" "$bazel_run" "$shard" "$attempt" "$uri" |
        ci_log_command error || exit "$?"
      exit 1
    fi
    test2json= held="is missing"
    if [ -f "$test2json_record" ]; then
      test2json=$(< "$test2json_record")
      held="holds \"$test2json\""
    fi
    if [ -z "$test2json" ] || [ ! -x "$test2json" ]; then
      printf "leg-evidence.sh: %s leg %s: converting %s's test.log needs the Go SDK's test2json, and %s names no executable (it %s; ci-leg.sh prepare builds //bazel/go:test2json and writes it, and its log says why it did not)" "$job" "$leg" "$label" "$test2json_record" "$held" |
        ci_log_command error || exit "$?"
      exit 1
    fi
    path=$(awk '$1 == "module" { print $2; exit }' "$root/$module/go.mod")
    file="bazel-$job-$leg-${package//\//-}-$name-$bazel_run-$shard-$attempt.jsonl"
    mkdir -p "$out/go-test-events/bazel/$job-$leg"
    if ! "$test2json" -t -p "$path${package#"$module"}" < "$log" |
      jq -c --argjson elapsed "$elapsed" '
        del(.Time) |
        if (.Test | not) and (.Action == "pass" or .Action == "fail" or .Action == "skip")
        then .Elapsed = $elapsed else . end
      ' > "$out/go-test-events/$file"; then
      printf "leg-evidence.sh: %s leg %s: converting %s's test.log %s to test2json events failed" "$job" "$leg" "$label" "$log" |
        ci_log_command error || exit "$?"
      exit 1
    fi
    jq -nc --argjson id "$id" --arg events "$file" '{id: $id, events: $events}' \
      >> "$out/go-test-events/bazel/$job-$leg/executed.jsonl"
    events=$((events + 1))
  done <<< "$results"
fi

echo "leg-evidence.sh: $job leg $leg: kept $(wc -l < "$out/test-results.jsonl") $run test result(s), $copied test.log director(ies) and $events Go test events file(s) in $out"
