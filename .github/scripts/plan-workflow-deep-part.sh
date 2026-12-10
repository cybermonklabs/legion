#!/usr/bin/env bash
# The kind, text, shard and plan of one plan-workflow part of formal-models-deep, read off the part's leg, the files
# its steps read and write, and the properties its checker steps hold, written to the job's environment for the
# part's later steps (.github/ci-notes/ci.md#what-formal-models-deep-runs).
#
#   .github/scripts/plan-workflow-deep-part.sh
#
# Who runs it: the step "Read the plan-workflow part's kind, text, shard, plan and properties" of the jobs
# plan-workflow-tlc, plan-workflow-shards-0 and plan-workflow-shards-256 of .github/workflows/ci-job-models.yaml,
# whose env sets:
#   MATRIX   the leg's matrix, toJSON(matrix): {"part": "plan-workflow-<kind>-<rest>"} in plan-workflow-tlc, the
#            <kind>-<rest> setups-approved, corpus-INFRA-<n>-normal-approved, equal-shard-approved-<n>,
#            equal-corpus-INFRA-<n>-normal-approved or simulator-approved; or in a shard job {"first": <f>,
#            "x": <x>, "y": <y>}, the leg of shard <f> + <x> + <y> of the family's 512, whose part is
#            plan-workflow-shard-approved-<shard>;
#   TOOLS    the outcome of the part's install of the model tools;
#   HOLDS    the hold properties, the fast run's HOLDS anchor.
#
# The array keeps below holds the four keep lists, DEEP_KEEPS, FAMILY_KEEPS, CORPUS_KEEPS and SIM_KEEPS,
# each a JSON object of the formerly violate properties a text keeps, by text. They are here, not in
# the step's env, so that ci-job-models.yaml stays within its 64,000 bytes.
#
# It appends to GITHUB_ENV:
#   PART, the part;
#   OUTCOMES_MODEL, OUTCOMES_JOB, OUTCOMES_LEG and OUTCOMES_SUFFIX, the model id, the check-run name of the part's
#     job, plan-workflow-shards-0 for shards 0..255, plan-workflow-shards-256 for shards 256..511, and
#     plan-workflow-tlc for every other part, and the leg and suffix that the part's outcomes step passes
#     model-outcomes.sh, before it reads the install's outcome;
#   KIND, empty where the install failed, so that no checker step of the part runs; TEXT, SHARD, PLAN and HOLDS;
#   for a part that checks the compiled module, COMPILED, where the part's download puts the module,
#     $RUNNER_TEMP/compiled/family_data.tla; GEN, the arguments of the `bun tests/models/plan-workflow/gen/families.ts`
#     that writes the part's data module; and DATA, that data module's path from tests/models/plan-workflow:
#     a shard's plans for a shard part and the equality part of a shard, and the corpus plan alone for a corpus
#     part, its equality part and the setups part's run of INFRA-1232 normal at the family's bounds;
#   for an equality part, MODULE, the module whose own compile it compares with the data route, from
#     tests/models/plan-workflow, and EQUAL, the prefix of its traces and logs under $RUNNER_TEMP/traces;
#   for a part that is no shard, each of the four keep lists of its text, which jq -e refuses, and
#     so this script, where an object has no list of that text. A shard's checker step holds every
#     property family_data.qnt declares instead.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

declare -A keeps=(
  [DEEP_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [FAMILY_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [CORPUS_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [SIM_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
)

part=$(jq -r '.part // empty' <<< "$MATRIX")
[[ -n $part ]] || part=plan-workflow-shard-approved-$(jq -er '.first + .x + .y' <<< "$MATRIX")
rest=${part#plan-workflow-} && kind=${rest%%-*} && rest=${rest#*-}
# A corpus plan's suffix: INFRA-4681-normal is infra4681-normal.
corpus_suffix() { sed 's/-\([0-9]\)/\1/g' <<< "${1,,}"; }
job=plan-workflow-tlc shard= plan= gen= module=
case $kind in
  shard)
    text=${rest%-*} shard=${rest##*-} && suffix=-$text-shard$shard
    if (( shard < 256 )); then job=plan-workflow-shards-0; else job=plan-workflow-shards-256; fi
    ;;
  corpus) text=${rest##*-} plan=${rest%-*} && suffix=-$(corpus_suffix "$plan")-$text ;;
  setups) text=$rest plan=INFRA-1232-normal suffix=-$rest ;;
  equal)
    rest=${rest#*-}
    if [[ $part == plan-workflow-equal-shard-* ]]; then
      shard=${rest##*-} text=${rest%-*} && suffix=-shard-$text-shard$shard module=shards/${text}_$shard.qnt
      equal=equal-shard-$text-$shard
    else
      plan=${rest%-*} text=${rest##*-} && suffix=-corpus-$(corpus_suffix "$plan")-$text module=corpus_${plan//-/_}_$text.qnt
      # INFRA-1232 normal is a plan of the family, and its module at the family's bounds is the family's.
      [[ $plan != INFRA-1232-normal ]] || module=family_1232_$text.qnt
      equal=equal-corpus-$plan-$text
    fi
    ;;
  *) text=$rest suffix=-$rest ;;
esac
if [[ -n $shard ]]; then gen="shards ci_shape_1232 512 $shard" data=shards/plans_data_$shard.tla; fi
if [[ -n $plan ]]; then gen="corpus $plan" data=shards/plans_data_${plan//-/_}.tla; fi
printf 'PART=%s\nOUTCOMES_MODEL=plan-workflow\nOUTCOMES_JOB=%s\nOUTCOMES_LEG=plan-workflow-%s\nOUTCOMES_SUFFIX=%s\n' \
  "$part" "$job" "$kind" "$suffix" >> "$GITHUB_ENV"
[[ $TOOLS == success ]] || kind=
printf 'KIND=%s\nTEXT=%s\nSHARD=%s\nPLAN=%s\nHOLDS=%s\n' "$kind" "$text" "$shard" "$plan" "$HOLDS" >> "$GITHUB_ENV"
if [[ -n $gen ]]; then
  printf 'COMPILED=%s\nGEN=%s\nDATA=%s\n' "$RUNNER_TEMP/compiled/family_data.tla" "$gen" "$data" >> "$GITHUB_ENV"
fi
if [[ -n $module ]]; then printf 'MODULE=%s\nEQUAL=%s\n' "$module" "$equal" >> "$GITHUB_ENV"; fi
if [[ $part != plan-workflow-shard-* ]]; then
  for name in DEEP_KEEPS FAMILY_KEEPS CORPUS_KEEPS SIM_KEEPS; do
    value=$(jq -er --arg text "$text" '.[$text]' <<< "${keeps[$name]}"); printf '%s=%s\n' "$name" "$value" >> "$GITHUB_ENV"
  done
fi
