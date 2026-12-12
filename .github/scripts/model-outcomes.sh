#!/usr/bin/env bash
# The outcome of each check step of a formal model's CI job, as the `outcomes` lines that
# .github/actions/dispatch-results takes, held to the checks of .dispatch/spec that name the job
# (.github/ci-notes/ci.md#why-each-go-test-job-ends-by-reporting-the-results-of-its-spec-checks).
#
# Usage: model-outcomes.sh <model id> '<caller id> / <job id>' [--leg <leg>] [--suffix <suffix>]
#        model-outcomes.sh <model id> '<caller id> / <job id>' --checks '<check id> ...'
#
# STEPS is the job's steps context as JSON, `${{ toJSON(steps) }}`, which reaches the script in the
# environment alone, never in the text of a `run:`. The steps taken are those whose id begins
# `check-`, and with --leg only those whose id is `check-<leg>` or begins `check-<leg>-`. Each
# one's check id is its id without `check-`, with <suffix> appended as given: the caller writes its
# own leading `-`, as `--suffix -approved-3`.
#
# --checks is for the legs of a job whose check ids share one prefix, such as plan-workflow's
# witness groups, so that no --leg sets one leg's checks apart: its value is the leg's check ids,
# separated by spaces, each once. The steps taken are then those whose id is `check-<check id>` for
# a listed id. Each other check step of the job is the step of another leg: where it was skipped it
# is passed over, so that no leg writes another leg's result, and where it ran it is a failure that
# names it, after the lines are written, since the leg ran a step that its list does not hold. It
# takes no --leg and no --suffix: a listed id is already its step's check id.
#
# The declarations are the checks that `spec-check checks --job` lists for the second argument
# from .dispatch/spec under the repository root this script is in, with the runner models and the
# selector `<model id> <check id>` of the first argument. Those of the leg are the ones whose check
# id ends with <suffix> exactly and, without it, is <leg> or begins `<leg>-` (each condition only
# where its flag is given), or, with --checks, those whose check id is listed. A declaration's id is
# its check id, since the results step names a check by its id.
#
# Each taken step, in the order the job ran them, is one of these:
#   - the step of a declaration of the leg: the line `<check id>=<outcome>`, its outcome as GitHub
#     gives it; the results step gives success a pass, failure a fail, and any other outcome,
#     `skipped` and `cancelled` among them, `could_not_run`;
#   - a step of no declaration of the leg whose outcome is `skipped`: no check of the leg, such as
#     the step of another leg, so it gets no line, and the script prints that it passed it over;
#   - a step of no declaration of the leg that ran: no line, and a failure that names it.
# And each declaration of the leg that no taken step is the step of is a failure that names it.
#
# The script writes the lines to GITHUB_OUTPUT as the multi-line output `outcomes`, and prints
# each, before it fails on any of those, so the results step that reads the output still reports
# what the job ran.
#
# Exit status: 0 when each taken step and each declaration of the leg is one above and, with
# --checks, each check step outside the list was skipped; 1 when one fails, after the output is
# written; 2 for arguments it does not take, a STEPS that is no JSON object of steps with an
# outcome each, a GITHUB_OUTPUT that is not set, a spec-check that does not build or does not list
# the job's checks, or, with --checks, a listed id that is no step of the job or no check of the
# job, each before it writes anything.
#
# Run from anywhere, with Go on PATH: it builds packages/envoy/cmd/spec-check of the tree it is in.
# CI runs it in each job of .github/workflows/ci-job-models.yaml, and its tests in ci.yaml's test
# job.
set -euo pipefail

usage="usage: model-outcomes.sh <model id> '<caller id> / <job id>' [--leg <leg>] [--suffix <suffix>] | --checks '<check id> ...'"

# refuse prints one error and exits 2, the status of a call this script cannot judge.
refuse() {
  echo "::error title=Model outcomes not listed::$*" >&2
  exit 2
}

positional=() leg='' suffix='' only=() only_given=''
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
  --checks)
    [ -z "$only_given" ] || refuse "--checks is given twice; $usage"
    [ "$#" -ge 2 ] || refuse "--checks takes the leg's check ids; $usage"
    read -r -a only <<<"$2"
    [ "${#only[@]}" -gt 0 ] || refuse "--checks takes the leg's check ids, and was given none; $usage"
    declare -A seen=()
    for id in "${only[@]}"; do
      [[ $id =~ ^[A-Za-z0-9_-]+$ ]] || refuse "--checks takes check ids of letters, digits, _ and -, and was given '$id'; $usage"
      [ -z "${seen[$id]+set}" ] || refuse "--checks lists $id twice; $usage"
      seen[$id]=yes
    done
    only_given=yes
    shift 2
    ;;
  -*) refuse "it takes no option $1; $usage" ;;
  *)
    positional+=("$1")
    shift
    ;;
  esac
done
[ -z "$only_given" ] || [ -z "$leg$suffix" ] || refuse "--checks takes the leg's checks by their ids, so it is given with no --leg and no --suffix; $usage"
[ "${#positional[@]}" -eq 2 ] || refuse "it takes a model id and a job, and was given ${#positional[@]} arguments besides its options; $usage"
model=${positional[0]} job=${positional[1]}
[[ $model =~ ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ ]] || refuse "'$model' is no model id: lower-case letters and digits, in words joined by -"
[ -n "$job" ] && [[ $job != *$'\n'* ]] || refuse "the job is empty or holds a line break; $usage"
[ -n "${STEPS+set}" ] || refuse "STEPS is not set: the step passes the job's steps as env: STEPS: \${{ toJSON(steps) }}"
jq -e 'type == "object" and all(.[]; type == "object" and (.outcome | type) == "string")' <<<"$STEPS" >/dev/null 2>&1 ||
  refuse "STEPS is no JSON object of steps with an outcome each"
[ -n "${GITHUB_OUTPUT:-}" ] || refuse "GITHUB_OUTPUT is not set"
only_json=$(printf '%s\n' "${only[@]}" | jq -R . | jq -cs '[.[] | select(. != "")]')
if [ -n "$only_given" ]; then
  stepless=$(jq -r --argjson only "$only_json" '. as $steps | $only[] | . as $id | select($steps | has("check-" + $id) | not)' <<<"$STEPS")
  [ -z "$stepless" ] || refuse "--checks lists $(paste -sd ' ' <<<"$stepless"), which no step of the job is: each listed id is the id of a step check-<check id> of the job"
fi

# Each taken step as `<step id><TAB><outcome>`, in the order of STEPS, the order the steps ran, and
# with --checks each check step outside the list, which the script passes over.
mapfile -t taken < <(jq -r --arg leg "$leg" --argjson only "$only_json" '
  to_entries[] | select(.key | startswith("check-")) | (.key | ltrimstr("check-")) as $base
  | select($leg == "" or $base == $leg or ($base | startswith($leg + "-")))
  | select(($only | length) == 0 or ([$only[] | select(. == $base)] | length) > 0)
  | "\(.key)\t\(.value.outcome)"' <<<"$STEPS")
mapfile -t outside < <(jq -r --argjson only "$only_json" '
  to_entries[] | select(.key | startswith("check-")) | (.key | ltrimstr("check-")) as $base
  | select(($only | length) > 0 and ([$only[] | select(. == $base)] | length) == 0)
  | "\(.key)\t\(.value.outcome)"' <<<"$STEPS")

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
bin=$work/spec-check
build() {
  go -C "$root/packages/envoy" build -o "$bin" ./cmd/spec-check
}
build || refuse "packages/envoy/cmd/spec-check did not build"
checks=$("$bin" checks --dir "$root/.dispatch/spec" --job "$job") || refuse "spec-check could not list the checks of .dispatch/spec whose job is $job"
jq -e 'type == "array" and all(.[]; (.id | type) == "string" and (.runner | type) == "string" and (.selector | type) == "string")' \
  <<<"$checks" >/dev/null 2>&1 || refuse "spec-check listed no JSON array of checks for the job $job"

# Each declaration of the leg as `<check id><TAB><id>`, the check id being its selector's second
# word, in the order spec-check lists them.
mapfile -t listed < <(jq -r --arg model "$model" --arg leg "$leg" --arg suffix "$suffix" --argjson only "$only_json" '
  .[] | select(.runner == "models" and (.selector | startswith($model + " ")))
  | (.selector | ltrimstr($model + " ")) as $check
  | select($check | endswith($suffix))
  | ($check | .[:length - ($suffix | length)]) as $base
  | select($leg == "" or $base == $leg or ($base | startswith($leg + "-")))
  | select(($only | length) == 0 or ([$only[] | select(. == $check)] | length) > 0)
  | "\($check)\t\(.id)"' <<<"$checks")

declare -A declared=() paired=()
for entry in "${listed[@]}"; do
  declared[${entry%%$'\t'*}]=yes
done
if [ -n "$only_given" ]; then
  undeclared=()
  for id in "${only[@]}"; do
    [ -n "${declared[$id]+set}" ] || undeclared+=("$id")
  done
  [ "${#undeclared[@]}" -eq 0 ] || refuse "--checks lists ${undeclared[*]}, which no check of .dispatch/spec for the job $job, model $model is: declare each with the runner models and the selector '$model <check id>'"
fi

where="the job $job, model $model${leg:+, leg $leg}${suffix:+, suffix $suffix}${only_given:+, checks ${only[*]}}"
lines=() problems=() passed=0
for entry in "${outside[@]}"; do
  step=${entry%%$'\t'*} outcome=${entry#*$'\t'}
  if [ "$outcome" = skipped ]; then
    echo "model-outcomes: passed over step $step (skipped): its check id is not among the checks of $where"
    passed=$((passed + 1))
  else
    problems+=("step $step ran ($outcome), and the leg's list of checks, ${only[*]}, does not hold its check id ${step#check-}: list it in the --checks of the leg whose step runs it, or keep the step out of this leg")
  fi
done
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
echo "model-outcomes: each of the ${#lines[@]} check steps is a check of .dispatch/spec for $where, and each of its checks a step; $passed steps of no such check passed over"
