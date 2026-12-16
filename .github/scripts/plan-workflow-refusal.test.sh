#!/usr/bin/env bash
# Consumer-visible checks of the refusal helper, real data generator and real quint-check.sh.
# Only external TLC is a bounded fake: it reads the generated data and wrapper configuration,
# emits a chosen search result and writes a violation trace. No test runs Java, Quint or TLC.
# These synthetic results establish no verdict for the real model.
# Run from anywhere; CI runs it as //.github/scripts:plan_workflow_refusal_test.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir -p "$work/jdk/bin" "$work/quint/apalache-dist-fake/apalache/lib" "$work/quint/apalache-dist-fake/apalache/bin"
: > "$work/quint/apalache-dist-fake/apalache/lib/apalache.jar"
# The checker refuses a distribution with no server; tlc-data starts none, so this one only fails.
printf '#!/usr/bin/env bash\necho "the helper started an Apalache server"\nexit 1\n' \
  > "$work/quint/apalache-dist-fake/apalache/bin/apalache-mc"
chmod +x "$work/quint/apalache-dist-fake/apalache/bin/apalache-mc"
cat > "$work/jdk/bin/java" <<'TLC'
#!/usr/bin/env bash
set -euo pipefail
wrapper=${*: -1}
config=${wrapper%.tla}.cfg
# Interpret only the two constant bindings and the corresponding generated data definitions.
# Missing bindings or definitions are tool errors, not an empty model or an expected violation.
for binding in 'CONSTANT DROP <- ProbeDrop' 'CONSTANT FOCUS <- ProbeFocus'; do
  grep -qxF -- "$binding" "$config" || { echo 'Error: unbound probe constant'; exit 150; }
done
data=$(dirname -- "$wrapper")/probe_data.tla
grep -Eq '^ProbeDrop == "[a-z0-9-]*"$' "$data" || { echo 'Error: missing drop string'; exit 150; }
grep -Eq '^ProbeFocus == \{("[A-Za-z0-9-]+"(, "[A-Za-z0-9-]+")*)?\}$' "$data" ||
  { echo 'Error: missing focus set'; exit 150; }
drop=$(sed -n 's/^ProbeDrop == "\([a-z0-9-]*\)"$/\1/p' "$data")
focus=$(sed -n 's/^ProbeFocus == {\(.*\)}$/\1/p' "$data")
printf 'Consumed ProbeFocus == {%s}\n' "$focus"
focus=${focus//\"/}
route=probe
if [[ $drop == refuse-attester-keyed ]]; then route=control; fi
mode=$(cat "$CASE_ROOT/$route")
if [[ $mode == remove-compiled ]]; then rm -- "$RUNNER_TEMP/compiled/deep.tla"; mode=normal; fi
if [[ $mode == normal ]]; then
  if [[ -z $drop || $route == control ]]; then mode=hold; else mode=violation; fi
fi
case $mode in
  tool-error) echo 'Error: Parsing or semantic analysis failed.'; exit 150 ;;
  killed) echo 'Killed'; exit 137 ;;
  truncated) echo 'Computing initial states...'; exit 0 ;;
  violation | wrong-invariant | wrong-completion | initial-state)
    property=completion
    case $focus in
      both-author) property=completionOnFixtures ;;
      no-attester) property=attestedDone ;;
      steps-and-owner) property=lastStepPass ;;
    esac
    if [[ $mode == wrong-invariant ]]; then property=noOwnPass; fi
    if [[ $mode == wrong-completion ]]; then
      if [[ $property == completion ]]; then property=completionOnFixtures; else property=completion; fi
    fi
    if [[ $mode == initial-state ]]; then
      printf 'Error: Invariant %s is violated by the initial state:\n' "$property"
    else
      printf 'Error: Invariant %s is violated.\n' "$property"
    fi
    previous=
    for arg in "$@"; do
      if [[ $previous == json ]]; then printf '{"states":[{"value":1}]}\n' > "$arg"; break; fi
      previous=$arg
    done
    exit 12
    ;;
esac
if [[ $mode == mixed-error ]]; then echo 'Error: Invariant noOwnPass is violated.'; fi
if [[ $mode != no-completion ]]; then echo 'Model checking completed. No error has been found.'; fi
case $mode in
  empty) echo '0 states generated, 0 distinct states found, 0 states left on queue.' ;;
  queue) echo '44 states generated, 26 distinct states found, 1 states left on queue.' ;;
  no-count) ;;
  *) echo '1,044 states generated, 1,026 distinct states found, 0 states left on queue.' ;;
esac
echo 'The depth of the complete state graph search is 9.'
if [[ $mode == wrong-exit ]]; then exit 150; fi
TLC
chmod +x "$work/jdk/bin/java"

# fixture <name>: a tiny compiled-module stand-in and its real digest. The helper never compiles.
fixture() {
  dir=$work/$1
  mkdir -p "$dir/compiled"
  printf -- '---- MODULE deep ----\nCONSTANTS DROP, FOCUS\n====\n' > "$dir/compiled/deep.tla"
  sha256sum -- "$dir/compiled/deep.tla" > "$dir/compiled/deep.tla.sha256"
  printf 'normal\n' > "$dir/probe"
  printf 'normal\n' > "$dir/control"
}
# invoke <probe> [<env assignment>...]: the real helper/generator/checker with only TLC replaced.
invoke() {
  local probe=$1
  shift
  set +e
  out=$(cd "$repo" && env -u FOCUS_NAMES -u HOLD_NAME -u APALACHE_HOME PROBE="$probe" RUNNER_TEMP="$dir" CASE_ROOT="$dir" \
    JAVA_HOME="$work/jdk" QUINT_HOME="$work/quint" APALACHE_VERSION=fake "$@" \
    bash "$script_dir/plan-workflow-refusal.sh" 2>&1)
  status=$?
  set -e
}

for focus in both-author ineligible review-by-implementer needs-added-part owner-and-implementation \
  steps-and-owner no-attester merge-cycle early-merge-cycle plain-cycle refused-merge needs-part; do
  echo "case: $focus checks its measured expectation and retains its evidence"
  fixture "$focus"
  invoke "$focus"
  check 'the check accepts its expected verdict' "$(is "$status" 0)"
  check 'TLC consumes the singleton focus set' \
    "$(is "$([[ $out == *"Consumed ProbeFocus == {\"$focus\"}"* ]] && echo yes || echo no)" yes)"
  prefix=$dir/traces/refusal-$focus
  check 'the probe log is retained' "$(is "$([[ -s $prefix.log ]] && echo yes || echo no)" yes)"
  check 'the violation trace is retained' "$(is "$([[ -s $prefix.json ]] && echo yes || echo no)" yes)"
  case $focus in
    both-author | ineligible | review-by-implementer)
      check 'the separate substitution control log is retained' \
        "$(is "$([[ -s $prefix-substitution.log ]] && echo yes || echo no)" yes)"
      ;;
  esac
done

echo 'case: the existing setups hold binds the empty drop string and focus set'
fixture hold
invoke hold
check 'the nonempty hold passes' "$(is "$status" 0)"
check 'the normal hold log is retained' "$(is "$([[ -s $dir/traces/deep-hold-approved.log ]] && echo yes || echo no)" yes)"
check 'TLC consumes the empty focus set' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {}'* ]] && echo yes || echo no)" yes)"

echo 'case: empty hold inputs retain the whole-population binding and default trace name'
fixture hold-empty
invoke hold FOCUS_NAMES= HOLD_NAME=
check 'the hold passes' "$(is "$status" 0)"
check 'TLC consumes the empty focus set' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {}'* ]] && echo yes || echo no)" yes)"
check 'the default log is retained' \
  "$(is "$([[ -s $dir/traces/deep-hold-approved.log ]] && echo yes || echo no)" yes)"

echo 'case: a singleton hold uses its setup name without changing the default trace name'
fixture hold-singleton
invoke hold FOCUS_NAMES=nested
check 'the hold passes' "$(is "$status" 0)"
check 'TLC consumes the named setup alone' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {"nested"}'* ]] && echo yes || echo no)" yes)"
check 'the default log is retained' \
  "$(is "$([[ -s $dir/traces/deep-hold-approved.log ]] && echo yes || echo no)" yes)"

echo 'case: grouped and corpus-only holds keep independent data and logs'
fixture hold-group
invoke hold 'FOCUS_NAMES=nested INFRA-1232-normal' HOLD_NAME=deep-group-approved
check 'the grouped hold passes' "$(is "$status" 0)"
check 'TLC consumes the setup and plan names as one set' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {"nested", "INFRA-1232-normal"}'* ]] && echo yes || echo no)" yes)"
invoke hold FOCUS_NAMES=INFRA-1232-normal HOLD_NAME=deep-corpus-approved
check 'the corpus hold passes' "$(is "$status" 0)"
check 'TLC consumes the corpus plan name alone' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {"INFRA-1232-normal"}'* ]] && echo yes || echo no)" yes)"
check 'both logs and data modules are retained separately' \
  "$(is "$([[ -s $dir/traces/deep-group-approved.log && -s $dir/traces/deep-corpus-approved.log &&
    -s $dir/probes/deep-group-approved/probe_data.tla && -s $dir/probes/deep-corpus-approved/probe_data.tla ]] &&
    echo yes || echo no)" yes)"

echo 'case: a focus with no initial states cannot pass a hold'
fixture hold-unknown
printf 'empty\n' > "$dir/probe"
invoke hold FOCUS_NAMES=not-a-setup
check 'an empty hold fails' "$(is "$status" 1)"
check 'the unknown name was passed without an all-population fallback' \
  "$(is "$([[ $out == *'Consumed ProbeFocus == {"not-a-setup"}'* ]] && echo yes || echo no)" yes)"

for probe in both-author ineligible review-by-implementer needs-added-part owner-and-implementation \
  steps-and-owner no-attester merge-cycle early-merge-cycle plain-cycle refused-merge needs-part; do
  for input in FOCUS_NAMES=nested FOCUS_NAMES= HOLD_NAME=deep-group-approved HOLD_NAME=; do
    echo "case: $probe refuses the hold-only input $input"
    fixture "hold-input-$probe-${input%%=*}-${input#*=}"
    invoke "$probe" "$input"
    check 'the input refuses before checking' "$(is "$status" 2)"
    check 'no check evidence is fabricated' \
      "$(is "$([[ -d $dir/traces ]] && echo present || echo absent)" absent)"
  done
done

for input in 'FOCUS_NAMES=nested "bad"' 'FOCUS_NAMES=nested/plain' 'FOCUS_NAMES=nested_name' \
  $'FOCUS_NAMES=nested\nINFRA-1232-normal' HOLD_NAME=../escape HOLD_NAME=bad/name; do
  echo 'case: malformed hold input refuses before writing evidence'
  fixture hold-invalid
  invoke hold "$input"
  check 'the malformed input refuses' "$(is "$status" 2)"
  check 'no check evidence is fabricated' \
    "$(is "$([[ -d $dir/traces ]] && echo present || echo absent)" absent)"
done

for mode in tool-error killed truncated empty queue no-count no-completion mixed-error wrong-exit violation; do
  echo "case: substitution control rejects $mode rather than accepting any nonzero checker status"
  fixture "control-$mode"
  printf '%s\n' "$mode" > "$dir/control"
  invoke both-author
  check 'the check fails' "$(is "$status" 1)"
  check 'the failed control evidence is retained' \
    "$(is "$([[ -s $dir/traces/refusal-both-author-substitution.log ]] && echo yes || echo no)" yes)"
done

for mode in tool-error hold; do
  echo "case: a primary probe's $mode cannot be erased by a passing substitution control"
  fixture "probe-$mode"
  printf '%s\n' "$mode" > "$dir/probe"
  invoke ineligible
  check 'the check fails' "$(is "$status" 1)"
  check 'both probe and control evidence remain' \
    "$(is "$([[ -s $dir/traces/refusal-ineligible.log && -s $dir/traces/refusal-ineligible-substitution.log ]] && echo yes || echo no)" yes)"
done

for focus in both-author ineligible review-by-implementer; do
  for mode in wrong-invariant wrong-completion; do
    echo "case: $focus rejects $mode even with a good substitution control"
    fixture "$focus-$mode"
    printf '%s\n' "$mode" > "$dir/probe"
    invoke "$focus"
    check 'a different listed invariant fails the keyed check' "$(is "$status" 1)"
    check 'the named-result gate explains the failure' \
      "$(is "$([[ $out == *'TLC must name '* ]] && echo yes || echo no)" yes)"
    check 'the same-command substitution control still runs and passes' \
      "$(is "$([[ $out == *'substitution control completed a nonempty hold: pass'* ]] && echo yes || echo no)" yes)"
  done
done

echo "case: a keyed probe reads the checker's normalized break when TLC names the initial state"
fixture ineligible-initial-state
printf 'initial-state\n' > "$dir/probe"
invoke ineligible
check 'the prescribed initial-state break passes' "$(is "$status" 0)"
check "the checker names the prescribed invariant on its broken line" \
  "$(is "$([[ $out == *'quint-check.sh: broken: completion'* ]] && echo yes || echo no)" yes)"
check 'the substitution control still runs and passes' \
  "$(is "$([[ $out == *'substitution control completed a nonempty hold: pass'* ]] && echo yes || echo no)" yes)"

echo 'case: a missing compiled module at the control is not a successful negative control'
fixture missing-control-module
printf 'remove-compiled\n' > "$dir/probe"
invoke review-by-implementer
check 'the check fails' "$(is "$status" 1)"
check 'the control refusal log is retained' \
  "$(is "$([[ -s $dir/traces/refusal-review-by-implementer-substitution.log ]] && echo yes || echo no)" yes)"

echo 'case: steps-and-owner requires the independent declared-final-step break, not the historical hold'
fixture ignored-tester-holds
printf 'hold\n' > "$dir/probe"
invoke steps-and-owner
check 'a hold of the new canonical property list fails the check' "$(is "$status" 1)"
fixture ignored-tester-wrong-break
printf 'wrong-invariant\n' > "$dir/probe"
invoke steps-and-owner
check 'a different listed invariant cannot stand for lastStepPass' "$(is "$status" 1)"

echo 'case: a missing module or digest and an unknown focus refuse'
fixture missing-module
rm -- "$dir/compiled/deep.tla"
invoke needs-part
check 'a missing module refuses' "$(is "$status" 2)"
fixture missing-digest
rm -- "$dir/compiled/deep.tla.sha256"
invoke hold
check 'a missing digest refuses' "$(is "$status" 2)"
fixture unknown
invoke not-a-probe
check 'an unknown focus refuses' "$(is "$status" 2)"
check 'no check evidence is fabricated' "$(is "$([[ -d $dir/traces ]] && echo present || echo absent)" absent)"

summary 'plan-workflow-refusal.sh (synthetic TLC only)'
