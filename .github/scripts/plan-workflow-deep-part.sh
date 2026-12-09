#!/usr/bin/env bash
# The kind, text, shard and plan of one plan-workflow part of formal-models-deep, read off the
# part's name, and the properties its checker steps hold, written to the job's environment for
# the part's later steps (.github/ci-notes/ci.md#what-formal-models-deep-runs).
#
#   .github/scripts/plan-workflow-deep-part.sh
#
# Who runs it: the step "Read the plan-workflow part's kind, text, shard, plan and properties" of
# the job formal-models-deep of .github/workflows/ci-job-models.yaml, whose env sets:
#   PART     the leg's part, plan-workflow-<kind>-<rest>: setups-approved, shard-approved-<n>,
#            corpus-INFRA-<n>-normal-approved or simulator-approved;
#   TOOLS    the outcome of the part's install of the model tools;
#   HOLDS    the hold properties, the fast run's HOLDS anchor.
#
# The array keeps below holds the four keep lists, DEEP_KEEPS, FAMILY_KEEPS, CORPUS_KEEPS and SIM_KEEPS,
# each a JSON object of the formerly violate properties a text keeps, by text. They are here, not in
# the step's env, so that ci-job-models.yaml stays within its 64,000 bytes.
#
# It appends to GITHUB_ENV:
#   OUTCOMES_MODEL, OUTCOMES_LEG and OUTCOMES_SUFFIX, the model id, leg and suffix the part's
#     outcomes step passes model-outcomes.sh, before it reads the install's outcome;
#   KIND, empty where the install failed, so that no checker step of the part runs; TEXT, SHARD,
#     PLAN and HOLDS;
#   for a part that is no shard, each of the four keep lists of its text, which jq -e refuses, and
#     so this script, where an object has no list of that text. A shard's checker step holds every
#     property its generated module declares instead.
#
# The options are those of the step's own bash, -e and pipefail, so the body runs as it ran inline.
set -eo pipefail

declare -A keeps=(
  [DEEP_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [FAMILY_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [CORPUS_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
  [SIM_KEEPS]='{"approved":"attestedMerge onlyAllowedStarts oneRetroPerMerge completion noSilentStuck"}'
)

part=${PART#plan-workflow-} && kind=${part%%-*} && part=${part#*-}
case $kind in
  shard) text=${part%-*} shard=${part##*-} && suffix=-$text-shard$shard ;;
  corpus) text=${part##*-} plan=${part%-*} && suffix=-$(sed 's/-\([0-9]\)/\1/g' <<< "${plan,,}")-$text ;;
  *) text=$part suffix=-$part ;;
esac
printf 'OUTCOMES_MODEL=plan-workflow\nOUTCOMES_LEG=plan-workflow-%s\nOUTCOMES_SUFFIX=%s\n' "$kind" "$suffix" >> "$GITHUB_ENV"
[[ $TOOLS == success ]] || kind=
printf 'KIND=%s\nTEXT=%s\nSHARD=%s\nPLAN=%s\nHOLDS=%s\n' "$kind" "$text" "${shard-}" "${plan-}" "$HOLDS" >> "$GITHUB_ENV"
if [[ $PART != plan-workflow-shard-* ]]; then
  for name in DEEP_KEEPS FAMILY_KEEPS CORPUS_KEEPS SIM_KEEPS; do
    value=$(jq -er --arg text "$text" '.[$text]' <<< "${keeps[$name]}"); printf '%s=%s\n' "$name" "$value" >> "$GITHUB_ENV"
  done
fi
