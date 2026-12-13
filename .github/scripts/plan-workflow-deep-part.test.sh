#!/usr/bin/env bash
# Tests for plan-workflow-deep-part.sh's setups and family legs: what each leg binds for its checker steps and
# reports as its outcomes, read from the real script and the real setup_groups.qnt, and whether the legs of the
# real plan-workflow-setups matrix select every name of that data once.
#
# Run from anywhere: .github/scripts/plan-workflow-deep-part.test.sh
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

probes='both-author ineligible review-by-implementer needs-added-part owner-and-implementation steps-and-owner
no-attester merge-cycle early-merge-cycle plain-cycle refused-merge needs-part'

# read_part <matrix JSON> [<tools outcome>] [<script>]: runs the script, setting status, out and result, what it
# appended to GITHUB_ENV.
read_part() {
  : > "$work/part.env"
  set +e
  out=$(MATRIX="$1" TOOLS="${2:-success}" HOLDS=attestedDone RUNNER_TEMP="$work" GITHUB_ENV="$work/part.env" \
    bash "${3:-$script_dir/plan-workflow-deep-part.sh}" 2>&1)
  status=$?
  set -e
  result=$(cat "$work/part.env")
}
value() { sed -n "s/^$1=//p" <<< "$result"; }

for tools in success failure skipped; do
  echo "case: a group leg binds its names, and reports its own check, after an install that ended $tools"
  read_part '{"focus":"group02"}' "$tools"
  check 'exits 0' "$(is "$status" 0)"
  check "binds the group's names alone, in their order in the data" \
    "$(is "$(value GROUP)" 'composition-needs version-add-cycle done-target-restart returns-together early-ci-fail')"
  check "leaves the helper's hold variables to the hold step's own env" \
    "$(is "$(contains "$result" '^\(FOCUS_NAMES\|HOLD_NAME\)=')" false)"
  check "reports the group's hold under plan-workflow-setups" \
    "$(is "$(value OUTCOMES_JOB) $(value OUTCOMES_LEG) $(value OUTCOMES_SUFFIX)" 'plan-workflow-setups plan-workflow-setups-deep-hold -group02-approved')"
  want=; [[ $tools != success ]] || want=setups/hold
  check 'runs the hold only after a successful install' "$(is "$(value KIND)/$(value PROBE)" "${want:-/}")"
done

echo 'case: the plan leg holds the corpus plan alone at the deep bounds'
read_part '{"focus":"plan"}'
check 'binds INFRA-1232 normal alone' "$(is "$(value GROUP)" INFRA-1232-normal)"
check 'reports its own hold' "$(is "$(value OUTCOMES_LEG)$(value OUTCOMES_SUFFIX)" plan-workflow-setups-deep-hold-plan-approved)"
check 'reads no compiled family module' "$(is "$(value GEN)$(value COMPILED)" '')"

echo 'case: the seven variants with late-defect-twice-1 initial state stay in its group'
read_part '{"focus":"group62"}'
check 'binds all eight names' \
  "$(is "$(value GROUP)" 'late-defect-twice-1 late-defect-twice-2 late-defect-twice-3 late-defect-twice-4 late-defect-twice-5 late-defect-twice-6 late-defect-twice-7 late-defect-twice-8')"

for probe in $probes; do
  echo "case: the $probe leg runs its probe alone and reports its existing check"
  read_part "{\"focus\":\"$probe\"}"
  check 'runs that probe' "$(is "$(value KIND)/$(value PROBE)" "setups/$probe")"
  check 'takes its step and its declaration alone' \
    "$(is "$(value OUTCOMES_LEG) $(value OUTCOMES_SUFFIX)" "plan-workflow-setups-refusal-$probe -approved")"
  check "binds no group names and no hold variable, which the helper refuses for a probe even empty" \
    "$(is "$(contains "$result" '^\(GROUP\|FOCUS_NAMES\|HOLD_NAME\)=')" false)"
done
read_part '{"focus":"both-author"}' failure
check 'a probe whose install failed runs nothing and still reports its check' \
  "$(is "$(value KIND)/$(value PROBE)/$(value OUTCOMES_LEG)" //plan-workflow-setups-refusal-both-author)"

echo 'case: the family leg holds INFRA-1232 normal at the family bounds on the family module'
read_part '{"part":"plan-workflow-family-approved"}'
check 'writes the plan and its data module' \
  "$(is "$(value KIND)/$(value PLAN)/$(value GEN)/$(value DATA)" 'family/INFRA-1232-normal/corpus INFRA-1232-normal/shards/plans_data_INFRA_1232_normal.tla')"
check 'keeps its check at plan-workflow-tlc' \
  "$(is "$(value OUTCOMES_JOB) $(value OUTCOMES_LEG) $(value OUTCOMES_SUFFIX)" 'plan-workflow-tlc plan-workflow-setups-family-hold -approved')"
check 'binds no deep hold' "$(is "$(value PROBE)$(value GROUP)" '')"

echo 'case: a group the data lacks, or holds twice or empty, is refused rather than selecting every setup'
read_part '{"focus":"group99"}'
check 'refuses a group the data lacks' "$(is "$status" 2)"
mkdir -p "$work/tree/.github/scripts" "$work/tree/tests/models/plan-workflow"
cp "$script_dir/plan-workflow-deep-part.sh" "$work/tree/.github/scripts/"
data="$work/tree/tests/models/plan-workflow/setup_groups.qnt"
sed '/^  pure val group05 = /p' "$repo/tests/models/plan-workflow/setup_groups.qnt" > "$data"
read_part '{"focus":"group05"}' success "$work/tree/.github/scripts/plan-workflow-deep-part.sh"
check 'refuses a group on two lines' "$(is "$status" 2)"
sed 's/^  pure val group05 = .*/  pure val group05 = Set()/' "$repo/tests/models/plan-workflow/setup_groups.qnt" > "$data"
read_part '{"focus":"group05"}' success "$work/tree/.github/scripts/plan-workflow-deep-part.sh"
check 'refuses an empty group' "$(is "$status" 2)"
check 'binds nothing for it' "$(is "$result" '')"

# selected <workflow>: each name that a leg of the workflow's plan-workflow-setups matrix binds, one a line, and
# each probe that a leg runs; a leg the script refuses prints REFUSED.
selected() {
  local focus
  for focus in $(python3 -c 'import sys, yaml; print(" ".join(yaml.safe_load(open(sys.argv[1]))["jobs"]["plan-workflow-setups"]["strategy"]["matrix"]["focus"]))' "$1"); do
    read_part "{\"focus\":\"$focus\"}"
    if [[ $status != 0 ]]; then echo REFUSED; elif [[ $(value PROBE) == hold ]]; then tr ' ' '\n' <<< "$(value GROUP)"; else echo "probe:$(value PROBE)"; fi
  done | sort
}
# wanted: each quoted name of setup_groups.qnt, as often as the data writes it, and each probe of the helper.
wanted() {
  { grep -o '"[A-Za-z0-9-]*"' "$repo/tests/models/plan-workflow/setup_groups.qnt" | tr -d '"'; printf 'probe:%s\n' $probes; } | sort
}

echo 'case: the plan-workflow-setups matrix selects every grouped name once and runs each probe once'
workflow="$repo/.github/workflows/ci-job-models.yaml"
check 'its legs select exactly the data and the twelve probes' "$(is "$(selected "$workflow")" "$(wanted)")"
mkdir -p "$work/missing" "$work/twice"
sed 's/ group05,//' "$workflow" > "$work/missing/ci-job-models.yaml"
check 'control: a matrix without one group is caught' \
  "$(is "$(is "$(selected "$work/missing/ci-job-models.yaml")" "$(wanted)")" false)"
sed 's/ group05,/ group05, group05,/' "$workflow" > "$work/twice/ci-job-models.yaml"
check 'control: a matrix with a group twice is caught' \
  "$(is "$(is "$(selected "$work/twice/ci-job-models.yaml")" "$(wanted)")" false)"

summary 'plan-workflow-deep-part.sh binds each setups group, the corpus plan, each probe and the family leg, and the setups matrix selects every grouped name once'
