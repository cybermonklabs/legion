#!/usr/bin/env bash
# leg-evidence.sh <job> <leg> <run>: keeps one Bazel run of a test leg's evidence beside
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
#   cases/, go-cases.jsonl
#                       the case stream of each Go test result converted below, executed or (in
#                       the ordinary run) reused: its test2json events as cases/<file>, the file
#                       named by a digest of the run and the result's BEP id, and one {id, events}
#                       line per file in go-cases.jsonl. With bep.json, test-results.jsonl,
#                       testlogs/ and ci-leg.sh's configs.json they are the run's invocation
#                       directory, which the leg's results step reports target by target
#                       (.github/actions/dispatch-results, bazel-results);
#                       Go tests outside a Go module still have named target cases; they have no
#                       module import path for the separate Go ledger and spec reports.
#   action-stderr/<name>
#                       the stderr file of each action the BEP's ActionExecuted events name (Bazel
#                       posts one for each failed action), by its own base name, copied before the
#                       next Bazel command of the output base empties bazel-out/_tmp/actions, where
#                       Bazel writes it: the verdict reads each failed build's log line from here
#                       (bazel-cache verdict --action-logs). A URI that is no file path, or a file
#                       that is gone, is named on stderr and not copied;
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
# It writes the leg's spec reports too, which the leg's last step (.github/actions/dispatch-results)
# hands packages/envoy's ci-report as the job's go test -json reports, one file for each label in
# $RUNNER_TEMP/spec-report/, outside leg/ so that a leg whose run left no BEP holds no leg/ordinary/,
# which a reader of the leg artifact would take for a run. A file is named for its label, its
# repository and its leading // or //: left out and each / and : as ., with .jsonl after it
# (packages.envoy.scripts.forced_order_daemon_test.jsonl), so that a test two targets run is held by
# two files, which ci-report names when it refuses that test a result. Each run keeps a label's
# events under $RUNNER_TEMP/spec-report-parts/<run>/:
#   - the test2json events of every result of a Go test (as above) in the BEP, executed, or in the
#     ordinary run reused (cachedLocally or executionInfo.cachedRemotely), since a reused pass is a
#     pass at this commit; each result's events whole, in BEP order, converted as above, so an
#     executed result's are its go-test-events file byte for byte. A reused result's package Elapsed
#     is its BEP attempt duration where the BEP gives one; where it gives none, the package's
#     terminal event has no Elapsed, since test2json's own would time the conversion, not the test.
#     A reused result whose test.log is not on the runner (a remote hit Bazel did not download) is
#     named on stderr and left out, and its check gets no result;
#   - each go test -json report the BEP names among a result's test outputs, every attempt's,
#     whole: formal-models.jsonl, which tests/models/matrix-leg.sh run writes (the models command's
#     report, a package models:<id> per model), and forced-order-*.jsonl, which
#     packages/envoy/scripts/forced-order.sh writes (the events of the go test it runs itself); one
#     that is not on the runner, or is not JSON lines of objects, is named on stderr and left out.
#   The reports are each label of the ordinary run, and each label of the fresh run alone. Where the
#   fresh run holds a label too, its file takes the fresh run's events, unless the ordinary run's
#   failed and the fresh run's did not, so a reused pass the run from nothing disproved is reported
#   as its failure and a failing run is never left out. The ordinary run writes them once its
#   evidence is kept, none where the run left no BEP or the leg has no leg/go-tests; the fresh run
#   removes them and writes them again once its own parts are kept, so a run whose evidence fails
#   part way leaves no report, and the leg's results step writes nothing.
# leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>: the run's Go ledger before Bazel
# starts, which tools/bazelci/cmd/ci-test-results reads from the run's
# go-test-events/: bazel/invocations.jsonl names the one invocation, `{"name": "<job>-<leg>"}`, and
# bazel/<job>-<leg>/ holds targets.txt, a copy of the labels file (the labels the run requests),
# and an empty executed.jsonl, so a missing or cut BEP never reads as a run with nothing in it.
# This is the evidence copy the bazel-test action made beside its BEP, for one BEP and one
# directory. A BEP line that is not JSON (a run cut off while writing its last event) is skipped,
# so the events before it are still kept; the leg's verdict reads the BEP itself and calls such a
# file incomplete. A run that left no BEP has nothing to keep: the script exits 0 (the ordinary
# run's spec reports none) and the leg's verdict names the missing file. With no leg/go-tests it
# says so and converts nothing. An executed Go result whose test.log is not on the runner, one with
# no attempt duration, no executable test2json named by leg/test2json for any Go result, or a
# conversion that fails exits 1, as the action's step did; it runs no go command. The rest of the
# Go ledger is kept on every exit after the usage is checked, and a failure to keep it exits 1. A
# usage it does not know exits 2.
# The docker-canary, smoke-image and held-port-image setup runs also keep their own result
# records and copied outputs. They do not write the leg's spec reports or Go test ledger.
set -euo pipefail

usage='usage: leg-evidence.sh <job> <leg> <ordinary|fresh|docker-canary|smoke-image|held-port-image>'
ledger_usage='usage: leg-evidence.sh ledger <job> <leg> <ordinary|fresh> <labels file>'
temp="${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
if [ "${1:-}" = ledger ]; then
  if [ "$#" -ne 5 ] || { [ "$4" != ordinary ] && [ "$4" != fresh ]; }; then
    echo "::error::$ledger_usage" >&2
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
  echo "::error::$usage" >&2
  exit 2
fi
job=$1 leg=$2 run=$3
setup=false
case "$run" in
  ordinary | fresh) ;;
  docker-canary | smoke-image | held-port-image) setup=true ;;
  *)
    echo "::error::$usage" >&2
    exit 2
    ;;
esac
out="$temp/leg/$run"
bep="$out/bep.json"
gotests=$temp/leg/go-tests
if [ "$setup" = true ]; then
  gotests=$out/go-tests
fi
reports=$temp/spec-report
# Each run's events of each label, one file a label (part_of), from which the reports are written
# (write_reports): spec-report-parts/<run>/labels names the labels in BEP order, and the events
# of the label on its line n are in spec-report-parts/<run>/<n>.jsonl.
parts=$temp/spec-report-parts/$run
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
scratch=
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
    echo "::error::leg-evidence.sh: $job leg $leg: copying the $run run's BEP into $ledger failed" >&2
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
    echo "::error::leg-evidence.sh: $job leg $leg: reading the $run run's BEP $bep for its Go targets failed" >&2
    return 1
  fi
  if ! { [ -z "$configured" ] || LC_ALL=C sort -u <<<"$configured"; } > "$ledger/go-targets.txt"; then
    echo "::error::leg-evidence.sh: $job leg $leg: writing $ledger/go-targets.txt failed" >&2
    return 1
  fi
  echo "leg-evidence.sh: $job leg $leg: the $run run's Go ledger names $(wc -l < "$ledger/go-targets.txt") Go target(s) in $ledger"
}
# Every exit from here keeps the rest of the Go ledger, a failed evidence step's too, and exits 1
# where the evidence passed and the ledger could not be kept.
finish() {
  local status=$?
  trap - EXIT
  [ -z "$scratch" ] || rm -f -- "$scratch"
  keep_ledger || [ "$status" -ne 0 ] || status=1
  exit "$status"
}
trap finish EXIT

# The ordinary run starts the leg's reports afresh; the fresh run, which follows it on a run that
# owes the daily pair, keeps the ordinary run's parts and starts its own. Until the fresh run's
# parts are kept, the leg has no report, so a fresh run whose evidence fails part way leaves none,
# rather than the ordinary run's reused passes that the fresh run was to judge.
if [ "$run" = ordinary ]; then
  rm -rf -- "$temp/spec-report-parts"
fi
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
if [ "$setup" = false ]; then
  rm -rf -- "$reports" "$parts"
  mkdir -p "$parts"
  : > "$parts/labels"
fi

# part_of <label>: the part file of label in this run, named on its own line of the run's labels,
# which it adds where the run has no part of label yet.
part_of() {
  local n
  n=$(grep -n -x -F -- "$1" "$parts/labels" | cut -d: -f1) || true
  if [ -z "$n" ]; then
    printf '%s\n' "$1" >> "$parts/labels"
    n=$(wc -l < "$parts/labels" | tr -d ' ')
  fi
  printf '%s/%s.jsonl\n' "$parts" "$n"
}

# fails <part>: 0 where the part's events hold a failed test or a failed package.
fails() {
  jq -e -n 'any(inputs; .Action == "fail")' "$1" > /dev/null 2>&1
}

# write_reports writes the reports from the parts of the ordinary run, and of the fresh run where
# it ran: one file for each label of either, named for the label (the header says how). A label
# both runs hold takes a run that failed where one did, the fresh run's first, so a failing run is
# never left out, and otherwise the fresh run's, which ran what the ordinary run may have reused
# from the cache.
write_reports() {
  local ordinary=$temp/spec-report-parts/ordinary fresh=$temp/spec-report-parts/fresh
  local labels=() label o f n pick name
  [ -f "$ordinary/labels" ] && mapfile -t labels < "$ordinary/labels"
  if [ -f "$fresh/labels" ]; then
    while IFS= read -r label; do
      grep -q -x -F -- "$label" "$ordinary/labels" 2> /dev/null || labels+=("$label")
    done < "$fresh/labels"
  fi
  rm -rf -- "$reports.next"
  mkdir -p "$reports.next"
  for label in "${labels[@]}"; do
    o='' f=''
    n=$(grep -n -x -F -- "$label" "$ordinary/labels" 2> /dev/null | cut -d: -f1) && o=$ordinary/$n.jsonl
    n=$(grep -n -x -F -- "$label" "$fresh/labels" 2> /dev/null | cut -d: -f1) && f=$fresh/$n.jsonl
    pick=${f:-$o}
    if [ -n "$f" ] && [ -n "$o" ] && ! fails "$f" && fails "$o"; then
      pick=$o
    fi
    name=${label#"${label%%//*}"}
    name=${name#//}
    name=${name#:}
    cp -- "$pick" "$reports.next/${name//[\/:]/.}.jsonl"
  done
  mv -- "$reports.next" "$reports"
}

if [ ! -f "$bep" ]; then
  if [ "$setup" = false ]; then
    write_reports
  fi
  echo "leg-evidence.sh: $job leg $leg: the $run run left no $bep, so there is no evidence to keep, and no spec report holds a result of it"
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

stderrs=$(jq -R -r 'fromjson? | select(.id.actionCompleted) | .action.stderr.uri? // empty' "$bep")
kept_stderr=0
while IFS= read -r uri; do
  [ -n "$uri" ] || continue
  file=${uri#file://}
  if [ "$file" = "$uri" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run action stderr $uri is no file:// path; not copied" >&2
    continue
  fi
  if [ ! -f "$file" ]; then
    echo "leg-evidence.sh: $job leg $leg: $run action stderr $file is not on this runner; not copied" >&2
    continue
  fi
  mkdir -p "$out/action-stderr"
  cp -L -- "$file" "$out/action-stderr/$(basename -- "$file")"
  kept_stderr=$((kept_stderr + 1))
done <<< "$stderrs"
echo "leg-evidence.sh: $job leg $leg: kept $kept_stderr $run action stderr file(s) in $out/action-stderr"

events=0
reported=0
# The Go case streams of this run's target reports (.github/actions/dispatch-results' bazel-results,
# read by packages/envoy's ci-report): each converted result's events, executed or reused, as
# cases/<file>, and go-cases.jsonl, one {id, events} line per file, its BEP id and its name.
rm -rf -- "$out/cases" "$out/go-cases.jsonl"
if [ ! -f "$gotests" ] && [ "$setup" = false ]; then
  echo "leg-evidence.sh: $job leg $leg: no $gotests (ci-leg.sh prepare writes it), so no $run Go test result is converted to test2json events" >&2
elif [ -f "$gotests" ]; then
  # Each result of a listed Go test: label, run, shard, attempt, test.log URI, BEP id,
  # execution kind and duration, tab-separated in BEP order. The fresh run excludes reused results.
  results=$(jq -R -r --rawfile listed "$gotests" --arg run "$run" '
    ($listed | split("\n") | map(select(length > 0))) as $go |
    fromjson? | select(.id.testResult) |
    select(.id.testResult.label as $label | any($go[]; . == $label)) |
    .id.testResult as $id |
    .testResult as $res |
    (if ($res.cachedLocally // false) or ($res.executionInfo.cachedRemotely // false)
     then "reused" else "executed" end) as $execution |
    select($execution == "executed" or $run != "fresh") |
    ($res.testActionOutput[]? | select(.name == "test.log")) as $log |
    (if $res.testAttemptDurationMillis != null then
       $res.testAttemptDurationMillis | tonumber / 1000
     elif ($res.testAttemptDuration // "" | test("^[0-9]+(\\.[0-9]+)?s$")) then
       $res.testAttemptDuration | rtrimstr("s") | tonumber
     elif $execution == "reused" then
       null
     else
       "::error::leg-evidence.sh: executed result \($id.label) (\($id.run // 1)/\($id.shard // 0)/\($id.attempt // 1)) has no testAttemptDurationMillis or testAttemptDuration\n" | halt_error(1)
     end) as $elapsed |
    [$id.label, ($id.run // 1), ($id.shard // 0), ($id.attempt // 1), $log.uri, ($id | tojson), $execution, ($elapsed | tojson)] | @tsv
  ' "$bep")
  while IFS=$'\t' read -r label bazel_run shard attempt uri id execution elapsed; do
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
    log=${uri#file://}
    if [ "$log" = "$uri" ] || [ ! -f "$log" ]; then
      if [ "$execution" = reused ]; then
        echo "leg-evidence.sh: $job leg $leg: reused result $label ($bazel_run/$shard/$attempt) has no test.log on this runner at $uri; no spec report holds it" >&2
        continue
      fi
      echo "::error::leg-evidence.sh: $job leg $leg: executed result $label ($bazel_run/$shard/$attempt) has no test.log on this runner at $uri" >&2
      exit 1
    fi
    test2json= held="is missing"
    if [ -f "$test2json_record" ]; then
      test2json=$(< "$test2json_record")
      held="holds \"$test2json\""
    fi
    if [ -z "$test2json" ] || [ ! -x "$test2json" ]; then
      echo "::error::leg-evidence.sh: $job leg $leg: converting $label's test.log needs the Go SDK's test2json, and $test2json_record names no executable (it $held; ci-leg.sh prepare builds //bazel/go:test2json and writes it, and its log says why it did not)" >&2
      exit 1
    fi
    package_args=()
    if [ -n "$module" ]; then
      path=$(awk '$1 == "module" { print $2; exit }' "$root/$module/go.mod")
      package_args=(-p "$path${package#"$module"}")
    fi
    if [ "$setup" = false ] && [ "$execution" = executed ] && [ -n "$module" ]; then
      file="bazel-$job-$leg-${package//\//-}-$name-$bazel_run-$shard-$attempt.jsonl"
      mkdir -p "$out/go-test-events/bazel/$job-$leg"
      converted=$out/go-test-events/$file
    else
      [ -n "$scratch" ] || scratch=$(mktemp "$temp/leg-evidence.XXXXXX")
      converted=$scratch
    fi
    if ! "$test2json" -t "${package_args[@]}" < "$log" |
      jq -c --argjson elapsed "$elapsed" '
        del(.Time) |
        if (.Test | not) and (.Action == "pass" or .Action == "fail" or .Action == "skip")
        then (if $elapsed == null then del(.Elapsed) else .Elapsed = $elapsed end) else . end
      ' > "$converted"; then
      echo "::error::leg-evidence.sh: $job leg $leg: converting $label's test.log $log to test2json events failed" >&2
      exit 1
    fi
    # The case stream of the result, named by a digest of the run and its whole BEP id, which no
    # two results of one run share.
    digest=$(printf '%s\0%s' "$run" "$id" | sha256sum)
    cases="bazel-${digest%% *}.jsonl"
    mkdir -p "$out/cases"
    cp -- "$converted" "$out/cases/$cases"
    jq -nc --argjson id "$id" --arg events "$cases" '{id: $id, events: $events}' >> "$out/go-cases.jsonl"
    [ "$setup" = false ] && [ -n "$module" ] || continue
    if [ "$execution" = executed ]; then
      jq -nc --argjson id "$id" --arg events "$file" '{id: $id, events: $events}' \
        >> "$out/go-test-events/bazel/$job-$leg/executed.jsonl"
      events=$((events + 1))
    fi
    cat -- "$converted" >> "$(part_of "$label")"
    reported=$((reported + 1))
  done <<< "$results"
fi

if [ "$setup" = true ]; then
  echo "leg-evidence.sh: $job leg $leg: kept $(wc -l < "$out/test-results.jsonl") $run test result(s) and $copied test.log director(ies) in $out"
  exit 0
fi

# Each go test -json report the BEP names among a result's test outputs, every attempt's, executed
# or reused, for the report, in BEP order, each whole, as its writer wrote it, in its label's part.
# Two writers leave one there: tests/models/matrix-leg.sh run, the formal model's report
# (test.outputs/formal-models.jsonl, a package models:<id> per model), and
# packages/envoy/scripts/forced-order.sh, the events of the go test it runs itself
# (test.outputs/forced-order-*.jsonl). The BEP names each attempt's outputs apart, a retried
# attempt's under test_attempts/attempt_<n>.outputs/, so a retried model's report is each attempt's.
outputs=0
named=$(jq -R -r 'fromjson? | select(.id.testResult) | .id.testResult.label as $label | .testResult.testActionOutput[]? |
  select(.name == "test.outputs/formal-models.jsonl" or (.name | test("^test\\.outputs/forced-order-[^/]*\\.jsonl$"))) |
  [$label, .uri] | @tsv' "$bep")
while IFS=$'\t' read -r label uri; do
  [ -n "$uri" ] || continue
  file=${uri#file://}
  if [ "$file" = "$uri" ] || [ ! -f "$file" ]; then
    echo "leg-evidence.sh: $job leg $leg: the test output $uri is not on this runner; no spec report holds it" >&2
    continue
  fi
  if ! jq -n -e '[inputs | type == "object"] | all' "$file" > /dev/null 2>&1; then
    echo "leg-evidence.sh: $job leg $leg: $file is no go test -json report; no spec report holds it" >&2
    continue
  fi
  cat -- "$file" >> "$(part_of "$label")"
  outputs=$((outputs + 1))
done <<< "$named"
write_reports

echo "leg-evidence.sh: $job leg $leg: kept $(wc -l < "$out/test-results.jsonl") $run test result(s), $copied test.log director(ies) and $events Go test events file(s) in $out; its report parts hold $reported Go test result(s) and $outputs report(s) from test outputs"
