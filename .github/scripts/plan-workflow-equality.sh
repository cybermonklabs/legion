#!/usr/bin/env bash
# The equality check of plan-workflow's deep run: TLC on the module compiled once, with a part's plans as data,
# against TLC on the compile of a module that holds the same plans, which must agree in their counts.
#
#   .github/scripts/plan-workflow-equality.sh run <module.qnt> <data.tla> <compiled.tla> <SHA-256> <trace prefix>
#   .github/scripts/plan-workflow-equality.sh compile <module.qnt> <trace prefix>
#   .github/scripts/plan-workflow-equality.sh data <data.tla> <compiled.tla> <SHA-256> <trace prefix>
#   .github/scripts/plan-workflow-equality.sh compare <log of the compile route> <log of the data route>
#
# Who runs it, from tests/models/plan-workflow (.github/ci-notes/ci.md#what-formal-models-deep-runs), on the modules
# gen/families.ts writes, in .github/workflows/ci-job-models.yaml: run, in the step check-plan-workflow-equal of the
# equality part of shard 0 of the family's 512, a leg of plan-workflow-tlc, on shards/approved_0.qnt beside
# shards/plans_data_0.tla; and for the corpus plan INFRA-1232 normal, compile in the job
# plan-workflow-equal-1232-compile on family_1232_approved.qnt, data in the job plan-workflow-equal-1232-data on
# shards/plans_data_INFRA_1232_normal.tla, each at the same time as the other, and compare in the step
# check-plan-workflow-equal of the job plan-workflow-equal-1232, which needs both, on the two logs they keep.
#
# compile and data are the two routes. Each holds every property that family_data.qnt declares, in its order,
# through .github/scripts/quint-check.sh beside this script, and keeps quint-check.sh's output in a log beside its
# trace file, after a first line that names the route and the properties it holds and before a last line that gives
# quint-check.sh's exit status, so that a log of a route that did not end has no last line:
#   compile: quint-check.sh tlc hold <module.qnt> <trace prefix>-compile.json <property>...
#     the route of a part with its own module: the compile of the module that holds the plans, then TLC, through the
#     Apalache server a step before it starts; its log is <trace prefix>-compile.log;
#   data: quint-check.sh tlc-data hold <compiled.tla> <SHA-256> <data.tla> FAMILY_PLANS=PlansData \
#       <trace prefix>-data.json <property>...
#     TLC on the module compiled once, its constant FAMILY_PLANS bound to the same plans as data, with no transpile
#     and no Apalache server; its log is <trace prefix>-data.log.
# Each exits with quint-check.sh's status.
#
# run: the compile route, then the data route even where the first failed, so that the part shows both, then
# compare on their two logs.
#
# compare: passes only where each log is the whole log of its route, from the first line that names that route and
# its properties to the last line, which gives the exit status 0, and holds the line of a TLC search that ended with
# no error found, `Model checking completed. No error has been found.`, its last count of states generated, distinct
# states found and states left on queue, with at least one distinct state and none left, and the depth of its
# complete state graph search; and where the two logs name the same properties and agree in the states generated,
# the distinct states and the depth. It prints what it read from each log.
#
# Exit status: run and compare, 0 where both routes pass and agree, 1 where a route failed, a log lacks a line or the
# routes differ; compile and data, quint-check.sh's; each, 2 for arguments it does not take and for a route run
# where no family_data.qnt declares a property.
set -euo pipefail

say() { printf 'plan-workflow-equality.sh: %s\n' "$*"; }
refuse() {
  printf 'plan-workflow-equality.sh: %s\n' "$*" >&2
  exit 2
}
usage="usage: plan-workflow-equality.sh run <module.qnt> <data.tla> <compiled.tla> <SHA-256> <trace prefix>"
usage+=" | compile <module.qnt> <trace prefix> | data <data.tla> <compiled.tla> <SHA-256> <trace prefix>"
usage+=" | compare <log> <log>"

# A route's first and last lines, as route writes them.
first_re='^plan-workflow-equality\.sh: the (compile|data) route holds ([A-Za-z]+( [A-Za-z]+)*)$'
last_re='^plan-workflow-equality\.sh: the (compile|data) route exited ([0-9]+)$'
final_re='^([0-9,]+) states generated, ([0-9,]+) distinct states found, ([0-9,]+) states left on queue\.$'
depth_re='^The depth of the complete state graph search is ([0-9,]+)\.$'
completed='Model checking completed. No error has been found.'

# read_log <log> <route>: sets held, generated, distinct and depth from the log of that route; returns 1, naming
# what the log lacks, where it is not the whole log of that route, gives an exit status other than 0, or holds no
# search that ended with no error, no count, no distinct state, a count with states left on queue, or no depth.
read_log() {
  local log=$1 route=$2 label="the $2 route" line final depth_line
  held= generated= distinct= depth=
  if [[ ! -f $log ]]; then
    say "$label: no log at $log"
    return 1
  fi
  line=$(head -n 1 -- "$log")
  if [[ ! $line =~ $first_re || ${BASH_REMATCH[1]} != "$route" ]]; then
    say "$label: $log does not begin with the line that names the $route route and the properties it holds"
    return 1
  fi
  held=${BASH_REMATCH[2]}
  line=$(tail -n 1 -- "$log")
  if [[ ! $line =~ $last_re || ${BASH_REMATCH[1]} != "$route" ]]; then
    say "$label: $log does not end with the line that gives the $route route's exit status: the route did not end"
    return 1
  fi
  if [[ ${BASH_REMATCH[2]} != 0 ]]; then
    say "$label: $log gives the exit status ${BASH_REMATCH[2]}: the route failed"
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
  if [[ $generated =~ ^0+$ || $distinct =~ ^0+$ ]]; then
    say "$label: $log counts no generated or distinct state: the search checked nothing"
    return 1
  fi
  depth_line=$(grep -E -- "$depth_re" "$log" | tail -n 1) || depth_line=
  if [[ ! $depth_line =~ $depth_re ]]; then
    say "$label: $log holds no depth of a complete state graph search"
    return 1
  fi
  depth=${BASH_REMATCH[1]//,/}
  say "$label: $generated states generated, $distinct distinct states, depth $depth, holding $held ($log)"
}

# compare <compile log> <data log>: exits 1 unless both logs show their routes passed and agree in each.
compare() {
  local read=0 compile_held compile_generated compile_distinct compile_depth differ=()
  read_log "$1" compile || read=1
  compile_held=$held compile_generated=$generated compile_distinct=$distinct compile_depth=$depth
  read_log "$2" data || read=1
  if [[ $read != 0 ]]; then
    say "a route's log does not show a whole run that passed, so nothing shows the two routes agree: fail"
    exit 1
  fi
  [[ $compile_held == "$held" ]] || differ+=("properties held, '$compile_held' and '$held'")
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

# read_properties: every property family_data.qnt declares, in its order, in the array properties.
read_properties() {
  [[ -f family_data.qnt ]] || refuse "no family_data.qnt here: run it from tests/models/plan-workflow"
  mapfile -t properties < <(sed -n 's/^  val \([A-Za-z]*\) = wf::.*/\1/p' family_data.qnt)
  [[ ${#properties[@]} -gt 0 ]] || refuse "family_data.qnt declares no property"
}

# route <compile|data> <log> <quint-check.sh argument>...: quint-check.sh, its output also in the log, between the
# log's first line and its last; sets status to quint-check.sh's exit status.
route() {
  local name=$1 log=$2
  shift 2
  mkdir -p -- "$(dirname -- "$log")"
  say "the $name route holds ${properties[*]}" | tee -- "$log"
  set +e
  "$quint_check" "$@" 2>&1 | tee -a -- "$log"
  status=${PIPESTATUS[0]}
  set -e
  say "the $name route exited $status" | tee -a -- "$log"
}
# compile_route <module.qnt> <trace prefix> and data_route <data.tla> <compiled.tla> <SHA-256> <trace prefix>.
compile_route() { route compile "$2-compile.log" tlc hold "$1" "$2-compile.json" "${properties[@]}"; }
data_route() { route data "$4-data.log" tlc-data hold "$2" "$3" "$1" FAMILY_PLANS=PlansData "$4-data.json" "${properties[@]}"; }

quint_check="$(dirname -- "${BASH_SOURCE[0]}")/quint-check.sh"
[[ $# -ge 1 ]] || refuse "$usage"
mode=$1
shift
case $mode in
  compare)
    [[ $# == 2 ]] || refuse "$usage"
    compare "$1" "$2"
    ;;
  compile)
    [[ $# == 2 ]] || refuse "$usage"
    read_properties
    compile_route "$@"
    exit "$status"
    ;;
  data)
    [[ $# == 4 ]] || refuse "$usage"
    read_properties
    data_route "$@"
    exit "$status"
    ;;
  run)
    [[ $# == 5 ]] || refuse "$usage"
    read_properties
    compile_route "$1" "$5"
    data_route "$2" "$3" "$4" "$5"
    compare "$5-compile.log" "$5-data.log"
    ;;
  *) refuse "$usage" ;;
esac
