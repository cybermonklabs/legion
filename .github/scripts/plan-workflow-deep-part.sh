#!/usr/bin/env bash
# The kind, text, shard and plan of one plan-workflow part of formal-models-deep, read off the part's leg, the files
# its steps read and write, and the properties its checker steps hold, written to the job's environment for the
# part's later steps (.github/ci-notes/ci.md#what-formal-models-deep-runs).
#
#   .github/scripts/plan-workflow-deep-part.sh
#
# Who runs it: the step "Read the plan-workflow part's kind, text, shard, plan and properties" of the jobs
# plan-workflow-tlc, plan-workflow-setups, plan-workflow-shards-0 and plan-workflow-shards-256 of
# .github/workflows/ci-job-models.yaml, whose env sets:
#   MATRIX   the leg's matrix, toJSON(matrix): {"part": "plan-workflow-<kind>-<rest>"} in plan-workflow-tlc, the
#            <kind>-<rest> family-approved, corpus-INFRA-<n>-normal-approved,
#            equal-shard-approved-<n> or simulator-approved; {"focus": "<focus>"} in plan-workflow-setups, a group
#            group<nn> or plan of tests/models/plan-workflow/setup_groups.qnt, or a refusal probe of
#            .github/scripts/plan-workflow-refusal.sh, whose part is plan-workflow-setups-<focus>-approved; or in a
#            shard job {"first": <f>, "x": <x>, "y": <y>}, the leg of shard <f> + <x> + <y> of the family's 512,
#            whose part is plan-workflow-shard-approved-<shard>;
#   TOOLS    the outcome of the part's install of the model tools;
#   HOLDS    the hold properties, the fast run's HOLDS anchor.
#
# The array keeps below holds the three keep lists, FAMILY_KEEPS, CORPUS_KEEPS and SIM_KEEPS,
# each a JSON object of the formerly violate properties a text keeps, by text. They are here, not in
# the step's env, so that ci-job-models.yaml stays within its 64,000 bytes. A group's names are read from its one
# line of setup_groups.qnt, where setup_groups_test.qnt holds the groups to the model's admitted setups, for the
# same reason.
#
# It appends to GITHUB_ENV:
#   PART, the part;
#   OUTCOMES_MODEL, OUTCOMES_JOB, OUTCOMES_LEG and OUTCOMES_SUFFIX, the model id, the check-run name of the part's
#     job, plan-workflow-shards-0 for shards 0..255, plan-workflow-shards-256 for shards 256..511,
#     plan-workflow-setups for a focus, and plan-workflow-tlc for every other part, and the leg and suffix that the
#     part's outcomes step passes model-outcomes.sh, before it reads the install's outcome: a group's hold takes
#     the leg plan-workflow-setups-deep-hold and the suffix -<group>-approved, and a probe the leg
#     plan-workflow-setups-refusal-<probe> and the suffix -approved, since one probe's name can end another's;
#   KIND, empty where the install failed, so that no checker step of the part runs; TEXT, SHARD, PLAN and HOLDS;
#   PROBE, for a focus whose install succeeded: hold for a group, else the probe, the variable
#     .github/scripts/plan-workflow-refusal.sh reads, and empty otherwise, so that no checker step of the part runs;
#     and for a group, GROUP, its names, refused where the group has no one line of nonempty names, since an empty
#     set selects every setup. The hold step alone hands GROUP to the helper as FOCUS_NAMES, beside its HOLD_NAME,
#     since the helper refuses a probe whose environment holds either, even empty;
#   for a part that checks the compiled module, COMPILED, where the part's download puts the module,
#     $RUNNER_TEMP/compiled/family_data.tla; GEN, the arguments of the `bun tests/models/plan-workflow/gen/families.ts`
#     that writes the part's data module; and DATA, that data module's path from tests/models/plan-workflow:
#     a shard's plans for a shard part and the equality part of a shard, and the corpus plan alone for a corpus
#     part and the family part's run of INFRA-1232 normal at the family's bounds;
#   for the equality part of a shard, MODULE, the shard's main module, whose own compile it compares with the data
#     route, from tests/models/plan-workflow, and EQUAL, the prefix of its traces and logs under $RUNNER_TEMP/traces;
#   for a part that is no shard, each of the three keep lists of its text, which jq -e refuses, and
#     so this script, where an object has no list of that text. A shard's checker step holds every
#     property family_data.qnt declares instead.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

declare -A keeps=(
  [FAMILY_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [CORPUS_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [SIM_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
)

focus=$(jq -r '.focus // empty' <<< "$MATRIX")
part=$(jq -r '.part // empty' <<< "$MATRIX")
if [[ -n $focus ]]; then
  part=plan-workflow-setups-$focus-approved
elif [[ -z $part ]]; then
  part=plan-workflow-shard-approved-$(jq -er '.first + .x + .y' <<< "$MATRIX")
fi
rest=${part#plan-workflow-} && kind=${rest%%-*} && rest=${rest#*-}
# A corpus plan's suffix: INFRA-4681-normal is infra4681-normal.
corpus_suffix() { sed 's/-\([0-9]\)/\1/g' <<< "${1,,}"; }
job=plan-workflow-tlc shard= plan= gen= module= leg= probe= names=
if [[ -n $focus ]]; then
  kind=setups job=plan-workflow-setups text=approved
  case $focus in
    group[0-9][0-9] | plan)
      probe=hold leg=plan-workflow-setups-deep-hold suffix=-$focus-approved
      groups=$(cd "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)/tests/models/plan-workflow/setup_groups.qnt
      group=$(sed -n "s/^  pure val $focus = //p" "$groups")
      literal='^Set\("[A-Za-z0-9-]+"(, "[A-Za-z0-9-]+")*\)$'
      [[ $group =~ $literal ]] || { echo "setup_groups.qnt has no one line of nonempty names for $focus" >&2; exit 2; }
      names=${group#Set(} && names=${names%)} && names=${names//\"/} && names=${names//,/}
      ;;
    *) probe=$focus leg=plan-workflow-setups-refusal-$focus suffix=-approved ;;
  esac
else
  case $kind in
    shard)
      text=${rest%-*} shard=${rest##*-} && suffix=-$text-shard$shard
      if (( shard < 256 )); then job=plan-workflow-shards-0; else job=plan-workflow-shards-256; fi
      ;;
    corpus) text=${rest##*-} plan=${rest%-*} && suffix=-$(corpus_suffix "$plan")-$text ;;
    family) text=$rest plan=INFRA-1232-normal suffix=-$rest leg=plan-workflow-setups-family-hold ;;
    equal)
      rest=${rest#*-} && shard=${rest##*-} text=${rest%-*}
      suffix=-shard-$text-shard$shard module=shards/${text}_$shard.qnt equal=equal-shard-$text-$shard
      ;;
    *) text=$rest suffix=-$rest ;;
  esac
fi
if [[ -n $shard ]]; then gen="shards ci_shape_1232 512 $shard" data=shards/plans_data_$shard.tla; fi
if [[ -n $plan ]]; then gen="corpus $plan" data=shards/plans_data_${plan//-/_}.tla; fi
printf 'PART=%s\nOUTCOMES_MODEL=plan-workflow\nOUTCOMES_JOB=%s\nOUTCOMES_LEG=%s\nOUTCOMES_SUFFIX=%s\n' \
  "$part" "$job" "${leg:-plan-workflow-$kind}" "$suffix" >> "$GITHUB_ENV"
[[ $TOOLS == success ]] || kind= probe=
printf 'KIND=%s\nTEXT=%s\nSHARD=%s\nPLAN=%s\nHOLDS=%s\n' "$kind" "$text" "$shard" "$plan" "$HOLDS" >> "$GITHUB_ENV"
if [[ -n $focus ]]; then printf 'PROBE=%s\n' "$probe" >> "$GITHUB_ENV"; fi
if [[ -n $names ]]; then printf 'GROUP=%s\n' "$names" >> "$GITHUB_ENV"; fi
if [[ -n $gen ]]; then
  printf 'COMPILED=%s\nGEN=%s\nDATA=%s\n' "$RUNNER_TEMP/compiled/family_data.tla" "$gen" "$data" >> "$GITHUB_ENV"
fi
if [[ -n $module ]]; then printf 'MODULE=%s\nEQUAL=%s\n' "$module" "$equal" >> "$GITHUB_ENV"; fi
if [[ $part != plan-workflow-shard-* ]]; then
  for name in FAMILY_KEEPS CORPUS_KEEPS SIM_KEEPS; do
    value=$(jq -er --arg text "$text" '.[$text]' <<< "${keeps[$name]}"); printf '%s=%s\n' "$name" "$value" >> "$GITHUB_ENV"
  done
fi
