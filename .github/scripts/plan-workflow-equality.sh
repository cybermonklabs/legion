#!/usr/bin/env bash
# The equality check of plan-workflow's deep run: TLC on the module compiled once, with a part's plans as data,
# against TLC on the compile of a module that holds the same plans, which must agree in their counts.
#
#   .github/scripts/plan-workflow-equality.sh run <module.qnt> <data.tla> <compiled.tla> <SHA-256> <trace prefix>
#   .github/scripts/plan-workflow-equality.sh compare <log of the compile's run> <log of the data route's run>
#
# Who runs it: the step check-plan-workflow-equal of the equality parts of .github/workflows/ci-job-models.yaml,
# from tests/models/plan-workflow (.github/ci-notes/ci.md#what-formal-models-deep-runs): for shard 0 of the
# family's 512, shards/approved_0.qnt beside shards/plans_data_0.tla, and for the corpus plan INFRA-1232 normal,
# family_1232_approved.qnt beside shards/plans_data_INFRA_1232_normal.tla, each as gen/families.ts writes it.
#
# run: holds every property that family_data.qnt declares, in its order, twice, through
# .github/scripts/quint-check.sh beside this script, each run's output also in a log beside its trace file:
#   quint-check.sh tlc hold <module.qnt> <trace prefix>-compile.json <property>...
#     the route of a part with its own module: the compile of the module that holds the plans, then TLC; its log is
#     <trace prefix>-compile.log;
#   quint-check.sh tlc-data hold <compiled.tla> <SHA-256> <data.tla> FAMILY_PLANS=PlansData \
#       <trace prefix>-data.json <property>...
#     the data route: TLC on the module compiled once, its constant FAMILY_PLANS bound to the same plans as data;
#     its log is <trace prefix>-data.log.
# The second runs even where the first fails, so that the part shows both. It fails unless both pass, and then
# compares the two logs as compare does.
#
# compare: passes only where each log holds the line of a TLC search that ended with no error found, `Model
# checking completed. No error has been found.`, its last count of states generated, distinct states found and
# states left on queue, with none left, and the depth of its complete state graph search, and where the two logs
# agree in the states generated, the distinct states and the depth. It prints the counts it read from each log.
#
# Exit status: 0 where the runs pass and agree; 1 where a run fails, a log lacks a count, or the counts differ; 2
# for arguments it does not take.
set -euo pipefail

say() { printf 'plan-workflow-equality.sh: %s\n' "$*"; }
refuse() {
  printf 'plan-workflow-equality.sh: %s\n' "$*" >&2
  exit 2
}
usage="usage: plan-workflow-equality.sh run <module.qnt> <data.tla> <compiled.tla> <SHA-256> <trace prefix> | compare <log> <log>"

final_re='^([0-9,]+) states generated, ([0-9,]+) distinct states found, ([0-9,]+) states left on queue\.$'
depth_re='^The depth of the complete state graph search is ([0-9,]+)\.$'
completed='Model checking completed. No error has been found.'

# counts <log> <label>: sets generated, distinct and depth from the log; returns 1, naming what the log lacks, where
# it holds no search that ended with no error, no count, a count with states left on queue, or no depth.
counts() {
  local log=$1 label=$2 final depth_line
  generated= distinct= depth=
  if [[ ! -f $log ]]; then
    say "$label: no log at $log"
    return 1
  fi
  if ! grep -qxF -- "$completed" "$log"; then
    say "$label: $log holds no TLC search that ended with no error found ('$completed')"
    return 1
  fi
  final=$(grep -E -- "$final_re" "$log" | tail -n 1) || final=
  if [[ ! $final =~ $final_re ]]; then
    say "$label: $log holds no count of states generated, distinct states and states left on queue"
    return 1
  fi
  generated=${BASH_REMATCH[1]//,/}
  distinct=${BASH_REMATCH[2]//,/}
  if [[ ${BASH_REMATCH[3]//,/} != 0 ]]; then
    say "$label: $log counts ${BASH_REMATCH[3]} states left on queue: the search did not end"
    return 1
  fi
  depth_line=$(grep -E -- "$depth_re" "$log" | tail -n 1) || depth_line=
  if [[ ! $depth_line =~ $depth_re ]]; then
    say "$label: $log holds no depth of a complete state graph search"
    return 1
  fi
  depth=${BASH_REMATCH[1]//,/}
  say "$label: $generated states generated, $distinct distinct states, depth $depth ($log)"
}

# compare <compile log> <data log>: exits 1 unless both logs hold their counts and agree in each.
compare() {
  local read=0 compile_generated compile_distinct compile_depth differ=()
  counts "$1" "the compile's run" || read=1
  compile_generated=$generated compile_distinct=$distinct compile_depth=$depth
  counts "$2" "the data route's run" || read=1
  if [[ $read != 0 ]]; then
    say "a run's log lacks its counts, so nothing shows the two routes agree: fail"
    exit 1
  fi
  [[ $compile_generated == "$generated" ]] || differ+=("states generated, $compile_generated and $generated")
  [[ $compile_distinct == "$distinct" ]] || differ+=("distinct states, $compile_distinct and $distinct")
  [[ $compile_depth == "$depth" ]] || differ+=("depth, $compile_depth and $depth")
  if [[ ${#differ[@]} -gt 0 ]]; then
    local joined
    printf -v joined '%s; ' "${differ[@]}"
    say "the routes differ in ${joined%; }: fail"
    exit 1
  fi
  say "the routes agree: $generated states generated, $distinct distinct states, depth $depth: pass"
}

[[ $# -ge 1 ]] || refuse "$usage"
case $1 in
  compare)
    [[ $# == 3 ]] || refuse "$usage"
    compare "$2" "$3"
    ;;
  run)
    [[ $# == 6 ]] || refuse "$usage"
    module=$2 data=$3 compiled=$4 sha256=$5 prefix=$6
    quint_check="$(dirname -- "${BASH_SOURCE[0]}")/quint-check.sh"
    [[ -f family_data.qnt ]] || refuse "no family_data.qnt here: run it from tests/models/plan-workflow"
    mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' family_data.qnt)
    [[ ${#properties[@]} -gt 0 ]] || refuse "family_data.qnt declares no property"
    mkdir -p -- "$(dirname -- "$prefix")"
    say "the compile's run of $module and the data route's run of $data on $compiled, each of the" \
      "${#properties[@]} properties of family_data.qnt"
    set +e
    "$quint_check" tlc hold "$module" "$prefix-compile.json" "${properties[@]}" 2>&1 | tee -- "$prefix-compile.log"
    compile_status=${PIPESTATUS[0]}
    "$quint_check" tlc-data hold "$compiled" "$sha256" "$data" FAMILY_PLANS=PlansData "$prefix-data.json" \
      "${properties[@]}" 2>&1 | tee -- "$prefix-data.log"
    data_status=${PIPESTATUS[0]}
    set -e
    say "the compile's run exited $compile_status, the data route's $data_status"
    if [[ $compile_status != 0 || $data_status != 0 ]]; then
      say "both runs must pass before their counts can agree: fail"
      exit 1
    fi
    compare "$prefix-compile.log" "$prefix-data.log"
    ;;
  *) refuse "$usage" ;;
esac
