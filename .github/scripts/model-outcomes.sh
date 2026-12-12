#!/usr/bin/env bash
# The outcome of each check step of a formal model's CI job, as the `outcomes` lines that
# .github/actions/dispatch-results takes, held to the checks of .dispatch/spec that name the job
# (.github/ci-notes/ci.md#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).
#
# Usage: model-outcomes.sh <model id> '<caller id> / <job id>' [--leg <leg>] [--suffix <suffix>]
#        model-outcomes.sh require <result.json>...
#
# `require` runs `model-results.py aggregate` on the supplied result files, without collecting
# step outcomes or building spec-check. It requires at least one file, all with verdict=pass
# and MODEL_RUN, MODEL_COMMIT and MODEL_ROW equal to the environment (unset values are "").
# It emits verdict=pass/result_kind=aggregate and exits 0 when all pass. No files, a missing or
# unreadable file, invalid JSON, an identity mismatch or a non-pass verdict produces a diagnostic,
# verdict=none/result_kind=baseline and exit 1. Results are printed as JSON with a
# `model-results: ` prefix, written to MODEL_RESULT when set, and their verdict, result_kind
# and observation appended to GITHUB_OUTPUT when set.
#
# In ordinary mode, STEPS is the job's steps context as JSON, `${{ toJSON(steps) }}`, passed in the
# environment alone, never in the text of a `run:`. A nonempty STEPS_FILE naming a regular file
# takes precedence: its contents replace STEPS. Otherwise the script uses STEPS. A read failure
# for an existing regular file is refused, not a fallback.
#
# The steps taken are those whose id begins `check-`, and with --leg only those whose id is
# `check-<leg>` or begins `check-<leg>-`. Each one's check id is its id without `check-`, with
# <suffix> appended as given: the caller writes its own leading `-`, as `--suffix -approved-3`.
#
# MODEL_CHECKS_JSON, when nonempty, names a file of check declarations and bypasses the Go build.
# Otherwise the declarations are the checks that `spec-check checks --job` lists for the second
# argument from .dispatch/spec under the repository root this script is in. The script selects
# declarations with runner models and selector `<model id> <check id>` for the first argument.
# Those of the leg are the ones whose check id ends with <suffix> exactly and, without it, is
# <leg> or begins `<leg>-` (each condition only where its flag is given). A declaration's id is its
# check id, since the results step names a check by its id.
#
# Each taken step uses its GitHub outcome unless outputs.verdict is `none`, which makes the
# outcome `could_not_run`. In the order the job ran them, each taken step is one of these:
#   - the step of a declaration of the leg: the line `<check id>=<outcome>`; the results step
#     gives success a pass, failure a fail, and any other outcome, `skipped` and `cancelled`
#     among them, `could_not_run`;
#   - a step of no declaration of the leg whose outcome is `skipped`: no check of the leg, such as
#     the step of another leg, so it gets no line, and the script prints that it passed it over;
#   - a step of no declaration of the leg that ran: no line, and a failure that names it.
# Each declaration of the leg with no taken step adds `<check id>=could_not_run` after the
# observed steps and is a failure that names the missing step.
#
# The script writes the lines to GITHUB_OUTPUT as the multi-line output `outcomes`, and prints
# each, before it fails on any of those, so the results step that reads the output still reports
# what the job ran.
#
# Exit status in ordinary mode: 0 when the selected steps and declarations match, after passing
# over skipped undeclared steps, even if a declared step did not pass; 1 for a mismatch, after
# the output is written; 2 for arguments it does not take, a STEPS that is not exactly one JSON
# object of steps with an outcome string each, a GITHUB_OUTPUT that is not set, an unreadable
# STEPS_FILE or MODEL_CHECKS_JSON file, or a spec-check that does not build or does not list valid
# check declarations for the job, each before it writes anything.
#
# Run from anywhere. Ordinary mode builds packages/envoy/cmd/spec-check of this tree with Go on
# PATH unless MODEL_CHECKS_JSON is nonempty; require mode uses Python 3.
# CI runs ordinary mode in .github/workflows/ci-job-models.yaml, and its tests in ci.yaml's test job.
set -euo pipefail

if [[ ${1-} == require ]]; then
  shift
  exec python3 "$(dirname "${BASH_SOURCE[0]}")/model-results.py" aggregate "$@"
fi

usage="usage: model-outcomes.sh <model id> '<caller id> / <job id>' [--leg <leg>] [--suffix <suffix>]"

# refuse prints one error and exits 2, the status of a call this script cannot judge.
refuse() {
  echo "::error title=Model outcomes not listed::$*" >&2
  exit 2
}

positional=() leg='' suffix=''
while [ "$#" -gt 0 ]; do
  case $1 in
  --leg | --suffix)
    [ "$#" -ge 2 ] && [[ $2 =~ ^[A-Za-z0-9_-]+$ ]] || refuse "$1 takes a value of letters, digits, _ and -; $usage"
    if [ "$1" = --leg ]; then
      [ -z "$leg" ] || refuse "--leg is given twice; $usage"
      leg=$2
    else
      [ -z "$suffix" ] || refuse "--suffix is given twice; $usage"
      suffix=$2
    fi
    shift 2
    ;;
  -*) refuse "it takes no option $1; $usage" ;;
  *)
    positional+=("$1")
    shift
    ;;
  esac
done
[ "${#positional[@]}" -eq 2 ] || refuse "it takes a model id and a job, and was given ${#positional[@]} arguments besides its options; $usage"
model=${positional[0]} job=${positional[1]}
[[ $model =~ ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ ]] || refuse "'$model' is no model id: lower-case letters and digits, in words joined by -"
[ -n "$job" ] && [[ $job != *$'\n'* ]] || refuse "the job is empty or holds a line break; $usage"
if [[ -n ${STEPS_FILE-} && -f $STEPS_FILE ]]; then
  STEPS=$(cat -- "$STEPS_FILE") || refuse "cannot read native step outcomes"
fi
[ -n "${STEPS+set}" ] || refuse "STEPS is not set: the step passes the job's steps as env: STEPS: \${{ toJSON(steps) }}"
jq -es '
  length == 1 and
  (.[0] | type == "object" and all(.[]; type == "object" and (.outcome | type) == "string"))
' <<<"$STEPS" >/dev/null 2>&1 ||
  refuse "STEPS is no JSON object of steps with an outcome each"
[ -n "${GITHUB_OUTPUT:-}" ] || refuse "GITHUB_OUTPUT is not set"

# Each taken step as `<step id><TAB><outcome>`, in the order of STEPS, the order the steps ran.
mapfile -t taken < <(jq -r --arg leg "$leg" '
  to_entries[] | select(.key | startswith("check-")) | (.key | ltrimstr("check-")) as $base
  | select($leg == "" or $base == $leg or ($base | startswith($leg + "-")))
  | "\(.key)\t\(if .value.outputs.verdict? == "none" then "could_not_run" else .value.outcome end)"' <<<"$STEPS")

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bin=$work/spec-check
build() {
  go -C "$root/packages/envoy" build -o "$bin" ./cmd/spec-check
}
if [[ -n ${MODEL_CHECKS_JSON-} ]]; then
  # Build Jobs read declarations from their immutable checkout, without installing Go.
  checks=$(cat -- "$MODEL_CHECKS_JSON") || refuse "cannot read the native check declarations"
else
  build || refuse "packages/envoy/cmd/spec-check did not build"
  checks=$("$bin" checks --dir "$root/.dispatch/spec" --job "$job") || refuse "spec-check could not list the checks of .dispatch/spec whose job is $job"
fi
jq -e 'type == "array" and all(.[]; (.id | type) == "string" and (.runner | type) == "string" and (.selector | type) == "string")' \
  <<<"$checks" >/dev/null 2>&1 || refuse "spec-check listed no JSON array of checks for the job $job"

# Each declaration of the leg as `<check id><TAB><id>`, the check id being its selector's second
# word, in the order spec-check lists them.
mapfile -t listed < <(jq -r --arg model "$model" --arg leg "$leg" --arg suffix "$suffix" '
  .[] | select(.runner == "models" and (.selector | startswith($model + " ")))
  | (.selector | ltrimstr($model + " ")) as $check
  | select($check | endswith($suffix))
  | ($check | .[:length - ($suffix | length)]) as $base
  | select($leg == "" or $base == $leg or ($base | startswith($leg + "-")))
  | "\($check)\t\(.id)"' <<<"$checks")

declare -A declared=() paired=()
for entry in "${listed[@]}"; do
  declared[${entry%%$'\t'*}]=yes
done

where="the job $job, model $model${leg:+, leg $leg}${suffix:+, suffix $suffix}"
lines=() problems=() passed=0
for entry in "${taken[@]}"; do
  step=${entry%%$'\t'*} outcome=${entry#*$'\t'}
  check=${step#check-}$suffix
  if [ -n "${declared[$check]+set}" ]; then
    paired[$check]=yes
    lines+=("$check=$outcome")
  elif [ "$outcome" = skipped ]; then
    echo "model-outcomes: passed over step $step: it was skipped, and no check of $where is $check"
    passed=$((passed + 1))
  else
    problems+=("step $step ran ($outcome), and no check of .dispatch/spec for $where is $check: declare it with the runner models and the selector '$model $check'")
  fi
done
for entry in "${listed[@]}"; do
  check=${entry%%$'\t'*} id=${entry#*$'\t'}
  if [ "$id" != "$check" ]; then
    problems+=("check $id of .dispatch/spec has the selector '$model $check', which names another check id, so the results step would name no check: make its id $check or its selector '$model $id'")
  fi
  if [ -z "${paired[$check]+set}" ]; then
    problems+=("check $check of .dispatch/spec for $where has no step: the job has no step check-${check%"$suffix"}")
    lines+=("$check=could_not_run")
  fi
done

delimiter=outcomes_$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
{
  echo "outcomes<<$delimiter"
  if [ "${#lines[@]}" -gt 0 ]; then printf '%s\n' "${lines[@]}"; fi
  echo "$delimiter"
} >>"$GITHUB_OUTPUT"
echo "model-outcomes: ${#lines[@]} outcomes for $where:"
if [ "${#lines[@]}" -gt 0 ]; then printf '  %s\n' "${lines[@]}"; fi

if [ "${#problems[@]}" -gt 0 ]; then
  for problem in "${problems[@]}"; do
    echo "::error title=Model outcomes::$problem"
  done
  exit 1
fi
echo "model-outcomes: each of the ${#lines[@]} check steps is a check of .dispatch/spec for $where, and each of its checks a step; $passed skipped steps of no such check passed over"
