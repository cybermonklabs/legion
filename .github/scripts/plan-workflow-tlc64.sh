#!/usr/bin/env bash
# One plan-workflow part of formal-models-deep on the scratch branch of INFRA-6542's shard sizing: TLC alone on one
# 64-plan shard of the 256-way split of ci_shape_1232, against the model compiled once,
# tests/models/plan-workflow/compiled/family_data.tla, with no Quint compile and no Apalache server.
#
#   .github/scripts/plan-workflow-tlc64.sh write <part> <dir>
#   .github/scripts/plan-workflow-tlc64.sh run <part> <dir>
#
# Who runs it: the steps "Write the shard's data module, Run.tla and Run.cfg" and "Run TLC on the shard" of the job
# formal-models-deep of .github/workflows/ci-job-models.yaml, from the repository root. <part> is the leg's part,
# plan-workflow-tlc64-<shard>, and <dir> the part's TLC directory.
#
# write: refuses unless compiled/family_data.tla has the SHA-256 that compiled/family_data.tla.sha256 holds. Writes
# the shard's plans with the generator, `bun tests/models/plan-workflow/gen/families.ts shards ci_shape_1232 256
# <shard> --out <dir>/gen`, and refuses unless its plans_data_<shard>.tla holds 64 plans. Puts in <dir>
# family_data.tla, plans_data_<shard>.tla, Run.tla (EXTENDS family_data, plans_data_<shard>) and Run.cfg: INIT q_init,
# NEXT q_step, one INVARIANT line for each of the 33 properties, and CONSTANT FAMILY_PLANS <- PlansData, the plans of
# the shard's data module.
#
# run: refuses unless <dir>/family_data.tla has that SHA-256, and unless the environment holds JAVA_HOME, QUINT_HOME
# and APALACHE_VERSION, which .github/actions/install-model-tools exports with java 'true'. Then runs TLC from <dir>,
# as .github/scripts/quint-check.sh runs it, under `timeout 20400`, so that it ends inside the job's 355 minutes:
#   timeout 20400 $JAVA_HOME/bin/java -Xmx12G -Xss515m -cp <apalache.jar> tlc2.TLC -deadlock -workers 4 \
#     -metadir <dir>/meta Run.tla
# with TLC's output in <dir>/tlc.log. It records TLC's wall seconds and exit status, and prints one line:
#   summary: part=<part> exit=<status> distinct=<n> generated=<n> depth=<n> queue=<n> tlc_seconds=<n> verdict="<line>"
# The counts come from TLC's last count of states and its depth line, or, where TLC printed none, from its last
# Progress line. A run that timeout ended (status 124) has no verdict, and the line ends with its last Progress line.
#
# Exit status: write, 0 once <dir> holds the four files; run, TLC's own (124 where timeout ended it). 2: the
# arguments or the environment, or a SHA-256 or a count of plans that differs.
set -euo pipefail

say() { printf 'plan-workflow-tlc64.sh: %s\n' "$*"; }
refuse() {
  printf 'plan-workflow-tlc64.sh: %s\n' "$*" >&2
  exit 2
}

[[ $# == 3 && ($1 == write || $1 == run) ]] || refuse "usage: plan-workflow-tlc64.sh <write|run> <part> <dir>"
action=$1 part=$2 dir=$(realpath -m -- "$3")
[[ $part =~ ^plan-workflow-tlc64-([0-9]+)$ ]] || refuse "the part is plan-workflow-tlc64-<shard>, got '$part'"
shard=${BASH_REMATCH[1]}

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
compiled=$root/tests/models/plan-workflow/compiled
pinned=$(cut -d ' ' -f 1 -- "$compiled/family_data.tla.sha256")

# Refuses a compiled module whose SHA-256 is not the pinned one.
check_sha() {
  local got
  got=$(sha256sum -- "$1" | cut -d ' ' -f 1)
  [[ $got == "$pinned" ]] || refuse "$1 has SHA-256 $got, not $pinned (compiled/family_data.tla.sha256): no TLC run"
  say "$1: SHA-256 $got, the pinned one"
}

# The summary line of a TLC run: summarize <log> <status> <seconds>. The counts are TLC's last count of states and
# its depth line, or, where TLC printed none, its last Progress line; none where it printed neither.
summarize() {
  local log=$1 status=$2 seconds=$3 final progress depth_line verdict line
  local generated=none distinct=none queue=none depth=none
  local final_re='^([0-9,]+) states generated, ([0-9,]+) distinct states found, ([0-9,]+) states left on queue\.$'
  local depth_re='^The depth of the complete state graph search is ([0-9,]+)\.$'
  local progress_re='^Progress\(([0-9,]+)\) at .*: ([0-9,]+) states generated \([^)]*\), ([0-9,]+) distinct states found \([^)]*\), ([0-9,]+) states left on queue\.$'
  final=$(grep -E -- "$final_re" "$log" | tail -n 1) || final=
  progress=$(grep -E -- '^Progress\(' "$log" | tail -n 1) || progress=
  if [[ $final =~ $final_re ]]; then
    generated=${BASH_REMATCH[1]} distinct=${BASH_REMATCH[2]} queue=${BASH_REMATCH[3]}
    depth_line=$(grep -E -- "$depth_re" "$log" | tail -n 1) || depth_line=
    if [[ $depth_line =~ $depth_re ]]; then depth=${BASH_REMATCH[1]}; fi
  elif [[ $progress =~ $progress_re ]]; then
    depth=${BASH_REMATCH[1]} generated=${BASH_REMATCH[2]} distinct=${BASH_REMATCH[3]} queue=${BASH_REMATCH[4]}
  fi
  if [[ $status == 124 ]]; then
    verdict="none: timeout 20400 ended TLC"
  else
    verdict=$(grep -m 1 -E -- '^(Model checking completed\.|Error: )' "$log") || verdict="none: TLC printed no verdict line"
  fi
  line="summary: part=$part exit=$status distinct=${distinct//,/} generated=${generated//,/} depth=${depth//,/}"
  line+=" queue=${queue//,/} tlc_seconds=$seconds verdict=\"$verdict\""
  if [[ $status == 124 ]]; then line+=" last_progress=\"${progress:-none}\""; fi
  printf '%s\n' "$line"
}

# The properties of the Job's Run.cfg, in its order: the 28 hold properties and the 5 that the approved text keeps.
invariants=(
  attestedDone noOwnPass oneStepPerAgent startOrder mergeOrder doneStays noLostWork oneFixPerHead fixAlone
  closeOnlyWhenDone restartable completionOnFixtures onlyAllowedStartsOnFixtures oneRetroPerMergeOnFixtures
  attestedMergeOnFixtures measureDecreases returnAccounting verificationLifecycle defectNotice versionEditable
  versionOwned versionReferences identity composedWaits handoverAndClaims childWaitsAndReadiness dispositionRetained
  externalInterruption attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck
)

if [[ $action == write ]]; then
  check_sha "$compiled/family_data.tla"
  mkdir -p -- "$dir"
  bun "$root/tests/models/plan-workflow/gen/families.ts" shards ci_shape_1232 256 "$shard" --out "$dir/gen"
  data=plans_data_$shard
  cp -- "$compiled/family_data.tla" "$dir/family_data.tla"
  cp -- "$dir/gen/$data.tla" "$dir/$data.tla"
  mapfile -t names < <(sed -n 's/^p[0-9]* == \[name |-> "\([^"]*\)",$/\1/p' -- "$dir/$data.tla")
  [[ ${#names[@]} == 64 ]] || refuse "$data.tla holds ${#names[@]} plans, not 64"
  say "$data.tla: ${#names[@]} plans: ${names[*]}"
  printf -- '---- MODULE Run ----\nEXTENDS family_data, %s\n====\n' "$data" >"$dir/Run.tla"
  {
    printf 'INIT q_init\nNEXT q_step\n'
    printf 'INVARIANT %s\n' "${invariants[@]}"
    printf 'CONSTANT FAMILY_PLANS <- PlansData\n'
  } >"$dir/Run.cfg"
  say "wrote $dir/Run.tla and $dir/Run.cfg (${#invariants[@]} invariants)"
  exit 0
fi

missing=()
for setting in JAVA_HOME QUINT_HOME APALACHE_VERSION; do [[ -n ${!setting-} ]] || missing+=("$setting"); done
[[ ${#missing[@]} == 0 ]] || refuse "the environment lacks ${missing[*]}: install the model tools with java 'true'"
java=$JAVA_HOME/bin/java
jar=$QUINT_HOME/apalache-dist-$APALACHE_VERSION/apalache/lib/apalache.jar
[[ -x $java ]] || refuse "no Java at $java"
[[ -f $jar ]] || refuse "no Apalache jar at $jar"
check_sha "$dir/family_data.tla"
for file in Run.tla Run.cfg "plans_data_$shard.tla"; do [[ -f $dir/$file ]] || refuse "no $dir/$file"; done

cd -- "$dir"
rm -rf -- meta
mkdir -- meta
tlc=(timeout 20400 "$java" -Xmx12G -Xss515m -cp "$jar" tlc2.TLC -deadlock -workers 4 -metadir "$dir/meta" Run.tla)
printf -v shown '%q ' "${tlc[@]}"
say "run: ${shown% }"
started=$SECONDS
set +e
"${tlc[@]}" 2>&1 | tee -- tlc.log
status=${PIPESTATUS[0]}
set -e
seconds=$((SECONDS - started))

summarize tlc.log "$status" "$seconds"
exit "$status"
