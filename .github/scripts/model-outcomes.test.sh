#!/usr/bin/env bash
# Tests for `model-outcomes.sh`: the outcome lines of a model job's check steps, held to the
# checks of .dispatch/spec that name the job.
#
# Each case builds a miniature repository under a temporary directory and symlinks the real
# script into it, so the script under test is the file CI runs. A `go` of the case's own, first on
# PATH, stands for Go: the build of spec-check writes a program that records its arguments and
# prints the case's checks.json as `spec-check checks` prints the job's checks, so no case builds
# Go.
#
# Run from anywhere: .github/scripts/model-outcomes.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/model-outcomes.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# fixture <name> <checks JSON>: a repository whose spec-check lists <checks JSON> for any job.
fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/.dispatch/spec" "$root/packages/envoy" "$root/bin"
  ln -s "$script" "$root/.github/scripts/model-outcomes.sh"
  printf '%s\n' "$2" > "$root/checks.json"
  # The go the script finds: its build of spec-check writes the stand-in, or fails where the case
  # holds a file go-fails.
  cat > "$root/bin/go" <<'GO'
#!/usr/bin/env bash
root=$(cd "$(dirname "$0")/.." && pwd)
printf '%s\n' "$*" >> "$root/go.args"
[ ! -e "$root/go-fails" ] || { echo "go: the case's build fails" >&2; exit 1; }
out=
while [ "$#" -gt 0 ]; do
  if [ "$1" = -o ]; then out=$2; shift; fi
  shift
done
printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$*" >> %q\ncat %q\nexit "$(cat %q 2>/dev/null || echo 0)"\n' \
  "$root/spec-check.args" "$root/checks.json" "$root/spec-check.status" > "$out"
chmod +x "$out"
GO
  chmod +x "$root/bin/go"
  echo "$root"
}

# models <model> <check id>...: the JSON of one models check of the job for each check id, its id
# its check id.
models() {
  local model=$1 check
  shift
  for check in "$@"; do
    printf '{"id":"%s","runner":"models","selector":"%s %s","job":"j","procedure_sha256":"0"}\n' "$check" "$model" "$check"
  done
}

# list <object>...: a JSON array of the objects.
list() { jq -cs . <<<"$*"; }

# run_script <root> <STEPS JSON> <argument>...: runs the script with STEPS and GITHUB_OUTPUT set,
# setting out, status and output (what it wrote to GITHUB_OUTPUT).
run_script() {
  local root=$1 steps=$2
  shift 2
  : > "$root/output"
  set +e
  out=$(STEPS=$steps GITHUB_OUTPUT="$root/output" PATH="$root/bin:$PATH" "$root/.github/scripts/model-outcomes.sh" "$@" 2>&1)
  status=$?
  set -e
  output=$(cat "$root/output")
}

# outcomes <line>...: the lines as the output `outcomes` holds them, between its delimiters.
outcomes() { sed -n '2,$p' <<<"$output" | sed '$d'; }

joined() { printf '%s\n' "$@"; }

fast_checks=$(list "$(models fixture fixture-typechecks fixture-mutex-holds fixture-agrees)" \
  '{"id":"a-go-check","runner":"go","selector":"example.com/p TestX","job":"j","procedure_sha256":"0"}' \
  "$(models airlock airlock-builds)")
deep_checks=$(list "$(models fixture fixture-simulate fixture-tlc)" "$(models airlock airlock-fuzz)")

echo "case: passing, with neither --leg nor --suffix: one line for each check step, in the job's order"
root=$(fixture plain "$fast_checks")
run_script "$root" '{"setup-go":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-typechecks":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-mutex-holds":{"outcome":"failure","conclusion":"failure","outputs":{}},
  "check-fixture-agrees":{"outcome":"cancelled","conclusion":"cancelled","outputs":{}}}' \
  fixture 'model-fixture / model-fixture'
check "exits 0" "$(is "$status" 0)"
check "writes each check step's outcome as its line, and no line for a step that is no check step" \
  "$(is "$(outcomes)" "$(joined fixture-typechecks=success fixture-mutex-holds=failure fixture-agrees=cancelled)")"
check "writes the output as outcomes<<delimiter" "$(contains "$output" '^outcomes<<outcomes_[0-9a-f]\{32\}$')"
check "prints each line" "$(contains "$out" '^  fixture-mutex-holds=failure$')"
check "builds spec-check from the tree it is in" \
  "$(contains "$(cat "$root/go.args")" "^-C $root/packages/envoy build -o [^ ]*/spec-check ./cmd/spec-check$")"
check "lists the job's checks of the tree's .dispatch/spec" \
  "$(is "$(cat "$root/spec-check.args")" "checks --dir $root/.dispatch/spec --job model-fixture / model-fixture")"

echo "case: an undecided checker is could_not_run, not a property failure or a pass"
root=$(fixture undecided "$(list "$(models fixture fixture-none fixture-timeout fixture-property)")")
run_script "$root" '{"check-fixture-none":{"outcome":"failure","outputs":{"verdict":"none","result_kind":"infrastructure"}},
  "check-fixture-timeout":{"outcome":"success","outputs":{"verdict":"none","result_kind":"timeout"}},
  "check-fixture-property":{"outcome":"failure","outputs":{"verdict":"fail","result_kind":"property"}}}' \
  fixture 'model-fixture / model-fixture'
check "keeps undecided results separate from a property failure" \
  "$(is "$(outcomes)" "$(joined fixture-none=could_not_run fixture-timeout=could_not_run fixture-property=failure)")"
check "keeps a complete census" "$(is "$status" 0)"

echo "case: passing, with --leg: only the leg's check steps and the leg's checks"
root=$(fixture leg "$deep_checks")
run_script "$root" '{"check-fixture-simulate":{"outcome":"success","conclusion":"success","outputs":{"seed":"1"}},
  "check-fixture-tlc":{"outcome":"skipped","conclusion":"skipped","outputs":{}},
  "check-airlock-fuzz":{"outcome":"skipped","conclusion":"skipped","outputs":{}}}' \
  fixture 'formal-models-deep / formal-models-deep' --leg fixture-simulate
check "exits 0" "$(is "$status" 0)"
check "writes the leg's one line" "$(is "$(outcomes)" fixture-simulate=success)"
check "takes no step of another leg, so passes none over" "$(is "$(contains "$out" '^model-outcomes: passed over step')" false)"

echo "case: passing, with --suffix: each check id gets the suffix as given"
root=$(fixture suffix "$(list "$(models m unit-approved-3 unit-race-approved-3 unit-approved-4)")")
run_script "$root" '{"check-unit":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-unit-race":{"outcome":"failure","conclusion":"success","outputs":{}}}' \
  m 'caller / job' --suffix -approved-3
check "exits 0, holding no check of another suffix to a step" "$(is "$status" 0)"
check "appends the suffix with no - of its own" "$(is "$(outcomes)" "$(joined unit-approved-3=success unit-race-approved-3=failure)")"

echo "case: passing, with --leg and --suffix"
root=$(fixture leg-suffix "$(list "$(models m unit-approved-3 unit-race-approved-3 lint-approved-3 unit-approved-4)")")
run_script "$root" '{"check-unit":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-unit-race":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-lint":{"outcome":"failure","conclusion":"failure","outputs":{}},
  "check-units":{"outcome":"failure","conclusion":"failure","outputs":{}}}' \
  m 'caller / job' --leg unit --suffix -approved-3
check "exits 0" "$(is "$status" 0)"
check "takes check-unit and check-unit-race, and neither check-lint nor check-units" \
  "$(is "$(outcomes)" "$(joined unit-approved-3=success unit-race-approved-3=success)")"

echo "case: a taken step that was skipped and is no check of the leg is passed over"
root=$(fixture skipped-other "$deep_checks")
run_script "$root" '{"check-fixture-simulate":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-tlc":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-airlock-fuzz":{"outcome":"skipped","conclusion":"skipped","outputs":{}}}' \
  fixture 'formal-models-deep / formal-models-deep'
check "exits 0 with no --leg, the skipped step being another model's" "$(is "$status" 0)"
check "writes no line for it" "$(is "$(outcomes)" "$(joined fixture-simulate=success fixture-tlc=success)")"
check "prints that it passed it over" "$(contains "$out" '^model-outcomes: passed over step check-airlock-fuzz: it was skipped')"
root=$(fixture skipped-leg "$deep_checks")
run_script "$root" '{"check-fixture-simulate":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-simulate-old":{"outcome":"skipped","conclusion":"skipped","outputs":{}}}' \
  fixture 'formal-models-deep / formal-models-deep' --leg fixture-simulate
check "exits 0" "$(is "$status" 0)"
check "writes no line for the skipped step of no check" "$(is "$(outcomes)" fixture-simulate=success)"
check "prints that it passed the step over, naming it" \
  "$(contains "$out" '^model-outcomes: passed over step check-fixture-simulate-old: it was skipped, and no check of the job formal-models-deep / formal-models-deep, model fixture, leg fixture-simulate is fixture-simulate-old$')"

echo "case: a taken step that ran and is no check fails, naming it, after the output is written"
root=$(fixture undeclared "$fast_checks")
run_script "$root" '{"check-fixture-typechecks":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-mutex-holds":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-agrees":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-extra":{"outcome":"failure","conclusion":"failure","outputs":{}}}' \
  fixture 'model-fixture / model-fixture'
check "exits 1" "$(is "$status" 1)"
check "names the step and the check id it lacks" \
  "$(contains "$out" "::error title=Model outcomes::step check-fixture-extra ran (failure), and no check of .dispatch/spec for the job model-fixture / model-fixture, model fixture is fixture-extra: declare it with the runner models and the selector 'fixture fixture-extra'")"
check "still writes the lines of the declared checks" \
  "$(is "$(outcomes)" "$(joined fixture-typechecks=success fixture-mutex-holds=success fixture-agrees=success)")"

echo "case: a check of the leg with no taken step fails, naming it"
root=$(fixture no-step "$fast_checks")
run_script "$root" '{"check-fixture-typechecks":{"outcome":"success","conclusion":"success","outputs":{}},
  "check-fixture-agrees":{"outcome":"success","conclusion":"success","outputs":{}}}' \
  fixture 'model-fixture / model-fixture'
check "exits 1" "$(is "$status" 1)"
check "names the check and the step it lacks" \
  "$(contains "$out" '::error title=Model outcomes::check fixture-mutex-holds of .dispatch/spec for the job model-fixture / model-fixture, model fixture has no step: the job has no step check-fixture-mutex-holds$')"
check "writes missing checks as could_not_run after the observed steps" \
  "$(is "$(outcomes)" "$(joined fixture-typechecks=success fixture-agrees=success fixture-mutex-holds=could_not_run)")"
root=$(fixture no-step-leg "$deep_checks")
run_script "$root" '{"check-fixture-simulate":{"outcome":"success","conclusion":"success","outputs":{}}}' \
  fixture 'formal-models-deep / formal-models-deep' --leg fixture
check "exits 1 for a check of the leg whose step the job does not hold" "$(is "$status" 1)"
check "names it" "$(contains "$out" 'check fixture-tlc of .dispatch/spec for the job formal-models-deep / formal-models-deep, model fixture, leg fixture has no step: the job has no step check-fixture-tlc$')"

echo "case: a check of the leg whose step was skipped keeps skipped as its outcome"
root=$(fixture skipped-declared "$fast_checks")
run_script "$root" '{"check-fixture-typechecks":{"outcome":"failure","conclusion":"failure","outputs":{}},
  "check-fixture-mutex-holds":{"outcome":"skipped","conclusion":"skipped","outputs":{}},
  "check-fixture-agrees":{"outcome":"skipped","conclusion":"skipped","outputs":{}}}' \
  fixture 'model-fixture / model-fixture'
check "exits 0" "$(is "$status" 0)"
check "writes skipped for each skipped check step" \
  "$(is "$(outcomes)" "$(joined fixture-typechecks=failure fixture-mutex-holds=skipped fixture-agrees=skipped)")"
check "passes none of them over" "$(is "$(contains "$out" '^model-outcomes: passed over step')" false)"

echo "case: a check whose selector names another check id fails, naming it"
root=$(fixture selector "$(list '{"id":"fixture-a","runner":"models","selector":"fixture fixture-b","job":"j","procedure_sha256":"0"}')")
run_script "$root" '{"check-fixture-b":{"outcome":"success","conclusion":"success","outputs":{}}}' fixture 'model-fixture / model-fixture'
check "exits 1" "$(is "$status" 1)"
check "names the check and both ids" \
  "$(contains "$out" "check fixture-a of .dispatch/spec has the selector 'fixture fixture-b', which names another check id")"

echo "case: a call the script cannot judge exits 2 and writes nothing"
root=$(fixture refusals "$fast_checks")
steps='{"check-fixture-typechecks":{"outcome":"success","conclusion":"success","outputs":{}}}'
for args in "" "fixture" "fixture j extra" "fixture j --leg" "fixture j --leg a --leg b" "fixture j --suffix -a --suffix -b" \
  "fixture j --leg a=b" "fixture j --other x" "Fixture j" "-x j"; do
  read -r -a argv <<<"$args"
  run_script "$root" "$steps" "${argv[@]}"
  check "exits 2 for the arguments '$args'" "$(is "$status" 2)"
  check "writes nothing for the arguments '$args'" "$(is "$output" "")"
done
run_script "$root" "$steps" fixture ''
check "exits 2 for an empty job" "$(is "$status" 2)"
for steps in '' '[]' 'not json' '{"check-fixture-typechecks":{"conclusion":"success"}}' '{"check-fixture-typechecks":"success"}'; do
  run_script "$root" "$steps" fixture 'model-fixture / model-fixture'
  check "exits 2 for STEPS '$steps'" "$(is "$status" 2)"
  check "writes nothing for STEPS '$steps'" "$(is "$output" "")"
done
set +e
out=$(env -u STEPS GITHUB_OUTPUT="$root/output" PATH="$root/bin:$PATH" "$root/.github/scripts/model-outcomes.sh" fixture j 2>&1)
status=$?
set -e
check "exits 2 with no STEPS" "$(is "$status" 2)"
check "says how to pass it" "$(contains "$out" 'STEPS is not set')"
steps='{"check-fixture-typechecks":{"outcome":"success","conclusion":"success","outputs":{}}}'
set +e
out=$(env -u GITHUB_OUTPUT STEPS="$steps" PATH="$root/bin:$PATH" "$root/.github/scripts/model-outcomes.sh" fixture j 2>&1)
status=$?
set -e
check "exits 2 with no GITHUB_OUTPUT" "$(is "$status" 2)"
check "says so" "$(contains "$out" 'GITHUB_OUTPUT is not set')"
touch "$root/go-fails"
run_script "$root" "$steps" fixture 'model-fixture / model-fixture'
check "exits 2 when spec-check does not build" "$(is "$status" 2)"
check "says so" "$(contains "$out" 'packages/envoy/cmd/spec-check did not build')"
rm "$root/go-fails"
echo 2 > "$root/spec-check.status"
run_script "$root" "$steps" fixture 'model-fixture / model-fixture'
check "exits 2 when spec-check cannot list the checks" "$(is "$status" 2)"
check "writes nothing then" "$(is "$output" "")"
rm "$root/spec-check.status"
printf '{}\n' > "$root/checks.json"
run_script "$root" "$steps" fixture 'model-fixture / model-fixture'
check "exits 2 when spec-check lists no array" "$(is "$status" 2)"

summary "model-outcomes.sh writes one outcome line for each check step of the job, and of the leg with --leg, with the suffix --suffix gives, passes over a skipped step of no check, fails after writing them where a step that ran is no check or a check has no step, and refuses a call it cannot judge"
